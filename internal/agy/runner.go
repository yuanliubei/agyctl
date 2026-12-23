package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agyctl/internal/proxy"
	"agyctl/internal/store"
)

const (
	fakeSSHConnection = "127.0.0.1 0 127.0.0.1 0"
	ShimMarker        = "agyctl-managed-agy-shim"
)

// Runner 封装全部官方 agy 二进制子命令调用，绝不直接请求 Google 私有接口。
type Runner struct {
	BinPath      string
	NoBrowserDir string
}

// NewRunner 自动定位本机官方 agy 可执行文件（自动跳过 agyctl shim 目录以防递归）。
func NewRunner(agyctlRoot string) (*Runner, error) {
	var exclude []string
	if agyctlRoot != "" {
		exclude = append(exclude, filepath.Join(agyctlRoot, "shims"))
	}
	bin, err := ResolveRealBinary(exclude...)
	if err != nil {
		return nil, err
	}
	noBrowserDir := filepath.Join(agyctlRoot, "no-browser-bin")
	return &Runner{
		BinPath:      bin,
		NoBrowserDir: noBrowserDir,
	}, nil
}

// ResolveBinary 按 AGYCTL_AGY_BIN -> PATH -> ~/.local/bin/agy 顺序查找官方 agy（自动跳过 agyctl shim）。
func ResolveBinary() (string, error) {
	return ResolveRealBinary()
}

// ResolveRealBinary 查找真实官方 agy 可执行文件，跳过 excludeDirs 以及带有 agyctl shim 标记的包装脚本。
func ResolveRealBinary(excludeDirs ...string) (string, error) {
	if custom := strings.TrimSpace(os.Getenv("AGYCTL_AGY_BIN")); custom != "" {
		if info, err := os.Stat(custom); err == nil && !info.IsDir() && !isAgyctlShim(custom) {
			return custom, nil
		}
		return "", fmt.Errorf("AGYCTL_AGY_BIN=%s 不存在、不可执行或指向 shim 本身", custom)
	}

	excluded := make(map[string]struct{}, len(excludeDirs))
	for _, d := range excludeDirs {
		if abs, err := filepath.Abs(d); err == nil {
			excluded[abs] = struct{}{}
		}
	}

	// 手动遍历 PATH，确保即使 shims 在 PATH 最前也能找到排在后面的真实 agy。
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		absDir, err := filepath.Abs(dir)
		if err == nil {
			if _, skip := excluded[absDir]; skip {
				continue
			}
		}
		cand := filepath.Join(dir, "agy")
		if runtime.GOOS == "windows" {
			cand += ".exe"
		}
		if isRealAgyBinary(cand) {
			return cand, nil
		}
	}

	if home, err := os.UserHomeDir(); err == nil {
		for _, cand := range []string{
			filepath.Join(home, ".local", "bin", "agy"),
			filepath.Join(home, ".antigravity", "antigravity", "bin", "agy"),
			"/opt/homebrew/bin/agy",
			"/usr/local/bin/agy",
		} {
			if isRealAgyBinary(cand) {
				return cand, nil
			}
		}
	}
	return "", errors.New("未找到官方 agy CLI，请先确认 agy 已安装并在 PATH 中")
}

func isRealAgyBinary(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return false
	}
	return !isAgyctlShim(path)
}

func isAgyctlShim(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	return strings.Contains(string(buf[:n]), ShimMarker)
}

// ProfileEnv 构造隔离账号的运行环境变量。
func ProfileEnv(profileHome string, blockBrowser bool, noBrowserDir string) []string {
	return ProfileEnvWithProxy(profileHome, blockBrowser, noBrowserDir, nil)
}

// ProfileEnvWithProxy 构造隔离账号的运行环境变量，并按账号配置统一覆盖或清理代理环境变量。
func ProfileEnvWithProxy(profileHome string, blockBrowser bool, noBrowserDir string, activeProxy *store.ActiveProxy) []string {
	envMap := make(map[string]string)
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}
	envMap["HOME"] = profileHome
	envMap["AGY_CLI_FORCE_FILE_TOKEN_STORAGE"] = "1"
	if strings.TrimSpace(envMap["SSH_CONNECTION"]) == "" {
		envMap["SSH_CONNECTION"] = fakeSSHConnection
	}
	envMap["ANTIGRAVITY_HOME"] = filepath.Join(profileHome, ".gemini", "antigravity-cli")
	if blockBrowser && noBrowserDir != "" {
		envMap["PATH"] = noBrowserDir + string(os.PathListSeparator) + envMap["PATH"]
	}
	proxy.ApplyEnv(envMap, activeProxy)

	out := make([]string, 0, len(envMap))
	for k, v := range envMap {
		out = append(out, k+"="+v)
	}
	return out
}

// ensureNoBrowserBin 创建 open/xdg-open 拦截桩，避免后台状态或额度检查意外拉起浏览器。
func (r *Runner) ensureNoBrowserBin() (string, error) {
	if runtime.GOOS == "windows" || r.NoBrowserDir == "" {
		return "", nil
	}
	if err := os.MkdirAll(r.NoBrowserDir, 0o700); err != nil {
		return "", err
	}
	stub := []byte("#!/bin/sh\nexit 1\n")
	for _, name := range []string{"open", "xdg-open"} {
		p := filepath.Join(r.NoBrowserDir, name)
		if err := os.WriteFile(p, stub, 0o700); err != nil {
			return "", err
		}
	}
	return r.NoBrowserDir, nil
}

// Version 获取当前 agy 版本字符串。
func (r *Runner) Version(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, r.BinPath, "--version")
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text != "" {
			return text, nil
		}
		return "", err
	}
	return text, nil
}

// LoginInteractive 在隔离 HOME 下运行官方 `agy login --no-browser`（直连用户终端交互）。
func (r *Runner) LoginInteractive(ctx context.Context, profileHome string) error {
	return r.LoginInteractiveWithProxy(ctx, profileHome, nil)
}

// LoginInteractiveWithProxy 在隔离 HOME + 指定账号代理环境下运行官方 `agy login --no-browser`。
func (r *Runner) LoginInteractiveWithProxy(ctx context.Context, profileHome string, activeProxy *store.ActiveProxy) error {
	cmd := exec.CommandContext(ctx, r.BinPath, "login", "--no-browser")
	cmd.Env = ProfileEnvWithProxy(profileHome, false, "", activeProxy)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// LoginStatus 调用官方 `agy login --status` 检查登录态是否有效。
func (r *Runner) LoginStatus(ctx context.Context, profileHome string) (bool, string, error) {
	return r.LoginStatusWithProxy(ctx, profileHome, nil)
}

// LoginStatusWithProxy 在指定账号代理环境下检查登录态。
func (r *Runner) LoginStatusWithProxy(ctx context.Context, profileHome string, activeProxy *store.ActiveProxy) (bool, string, error) {
	nb, _ := r.ensureNoBrowserBin()
	cmd := exec.CommandContext(ctx, r.BinPath, "login", "--status")
	cmd.Env = ProfileEnvWithProxy(profileHome, true, nb, activeProxy)
	out, err := cmd.CombinedOutput()
	msg := strings.TrimSpace(string(out))
	if err == nil {
		return true, msg, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, msg, nil
	}
	return false, msg, err
}

// Logout 调用官方 `agy logout` 清除指定隔离账号的登录凭证。
func (r *Runner) Logout(ctx context.Context, profileHome string) error {
	return r.LogoutWithProxy(ctx, profileHome, nil)
}

// LogoutWithProxy 在指定账号代理环境下执行 `agy logout`。
func (r *Runner) LogoutWithProxy(ctx context.Context, profileHome string, activeProxy *store.ActiveProxy) error {
	nb, _ := r.ensureNoBrowserBin()
	cmd := exec.CommandContext(ctx, r.BinPath, "logout")
	cmd.Env = ProfileEnvWithProxy(profileHome, true, nb, activeProxy)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("agy logout failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Usage 调用官方 `agy usage --json` 查询额度，并解析为结构化快照与推断套餐。
func (r *Runner) Usage(ctx context.Context, profileHome string) (*store.QuotaSnapshot, string, error) {
	snap, plan, _, err := r.UsageWithJSONAndProxy(ctx, profileHome, nil)
	return snap, plan, err
}

// UsageWithJSON 从同一次官方查询返回缓存快照和原始 JSON，供命令行直接输出。
func (r *Runner) UsageWithJSON(ctx context.Context, profileHome string) (*store.QuotaSnapshot, string, []byte, error) {
	return r.UsageWithJSONAndProxy(ctx, profileHome, nil)
}

// UsageWithJSONAndProxy 在指定账号代理环境下查询额度并返回缓存快照和原始 JSON。
func (r *Runner) UsageWithJSONAndProxy(ctx context.Context, profileHome string, activeProxy *store.ActiveProxy) (*store.QuotaSnapshot, string, []byte, error) {
	nb, _ := r.ensureNoBrowserBin()
	cmd := exec.CommandContext(ctx, r.BinPath, "usage", "--json")
	cmd.Env = ProfileEnvWithProxy(profileHome, true, nb, activeProxy)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = strings.TrimSpace(stdout.String())
		}
		return nil, "", nil, fmt.Errorf("agy usage failed: %w (%s)", err, errMsg)
	}
	raw := stdout.Bytes()
	snap, plan, err := ParseUsageJSON(raw, time.Now().UTC())
	if err != nil {
		return nil, "", nil, err
	}
	if start := bytes.IndexByte(raw, '{'); start > 0 {
		raw = raw[start:]
	}
	return snap, plan, raw, nil
}

// ExecInteractive 在隔离账号环境中执行任意命令（如 `agyctl exec pro2 -- agy ...`）。
func (r *Runner) ExecInteractive(ctx context.Context, profileHome string, command []string) (int, error) {
	return r.ExecInteractiveWithProxy(ctx, profileHome, command, nil)
}

// ExecInteractiveWithProxy 在隔离账号环境 + 账号固定代理下执行任意命令。
func (r *Runner) ExecInteractiveWithProxy(ctx context.Context, profileHome string, command []string, activeProxy *store.ActiveProxy) (int, error) {
	if len(command) == 0 {
		return 1, errors.New("command is empty")
	}
	bin := command[0]
	if bin == "agy" {
		bin = r.BinPath
	}
	cmd := exec.CommandContext(ctx, bin, command[1:]...)
	cmd.Env = ProfileEnvWithProxy(profileHome, false, "", activeProxy)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return 1, err
}

// usageEnvelope 对应 `agy usage --json` 的实际输出结构。
type usageEnvelope struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Command  *struct {
		Name string `json:"name"`
		Data *struct {
			Description string `json:"description"`
			Groups      []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					ID                string  `json:"id"`
					Name              string  `json:"name"`
					Description       string  `json:"description"`
					Window            string  `json:"window"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// ParseUsageJSON 解析 `agy usage --json` 输出并推断账号套餐类型。
func ParseUsageJSON(raw []byte, now time.Time) (*store.QuotaSnapshot, string, error) {
	// 兼容偶发前导非 JSON 日志行：截取首个 '{' 之后的 JSON 对象。
	trimmed := bytes.TrimSpace(raw)
	if idx := bytes.IndexByte(trimmed, '{'); idx > 0 {
		trimmed = trimmed[idx:]
	}
	var env usageEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, "", fmt.Errorf("parse agy usage json: %w", err)
	}
	if env.Status != "" && !strings.EqualFold(env.Status, "SUCCESS") {
		return nil, "", fmt.Errorf("agy usage returned status=%s: %s", env.Status, strings.TrimSpace(env.Response))
	}

	snap := &store.QuotaSnapshot{
		FetchedAt:  now,
		RawSummary: strings.TrimSpace(env.Response),
	}
	hasBuckets := false
	has5h := false
	hasWeekly := false
	has3P := false
	if env.Command != nil && env.Command.Data != nil {
		snap.Description = env.Command.Data.Description
		for _, g := range env.Command.Data.Groups {
			group := store.QuotaGroup{
				Name:        g.Name,
				Description: g.Description,
			}
			if strings.Contains(strings.ToLower(g.Name), "claude") || strings.Contains(strings.ToLower(g.Name), "gpt") {
				has3P = true
			}
			for _, b := range g.Buckets {
				hasBuckets = true
				if b.Window == "5h" {
					has5h = true
				}
				if b.Window == "weekly" {
					hasWeekly = true
				}
				group.Buckets = append(group.Buckets, store.QuotaBucket{
					ID:                b.ID,
					Name:              b.Name,
					Description:       b.Description,
					Window:            b.Window,
					RemainingFraction: b.RemainingFraction,
					ResetTime:         b.ResetTime,
				})
			}
			snap.Groups = append(snap.Groups, group)
		}
	}

	// 检测是否为 Google Workspace 共享/PAYG 额度（无消费者 5h/weekly 桶）。
	lowerResp := strings.ToLower(snap.RawSummary + " " + snap.Description)
	plan := "Unknown"
	switch {
	case strings.Contains(lowerResp, "workspace ai credits") || strings.Contains(lowerResp, "pay-as-you-go"):
		snap.IsShared = true
		plan = "PAYG"
	case strings.Contains(lowerResp, "teams quota") || strings.Contains(lowerResp, "team standard") || strings.Contains(lowerResp, "team premium"):
		snap.IsShared = true
		plan = "Team"
	case len(snap.Groups) == 0 && snap.RawSummary != "":
		snap.IsShared = true
		plan = "Team/Shared"
	case has5h && hasWeekly:
		if has3P {
			plan = "Pro/Ultra"
		} else {
			plan = "Pro"
		}
	case hasWeekly && !has5h:
		plan = "Free/Plus"
	}

	if !snap.IsShared && !hasBuckets {
		return nil, "", errors.New("官方查询未返回可用额度数据")
	}
	return snap, plan, nil
}
