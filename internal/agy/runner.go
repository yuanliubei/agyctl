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

	"agyctl/internal/store"
)

const fakeSSHConnection = "127.0.0.1 0 127.0.0.1 0"

// Runner 封装全部官方 agy 二进制子命令调用，绝不直接请求 Google 私有接口。
type Runner struct {
	BinPath      string
	NoBrowserDir string
}

// NewRunner 自动定位本机官方 agy 可执行文件。
func NewRunner(agyctlRoot string) (*Runner, error) {
	bin, err := ResolveBinary()
	if err != nil {
		return nil, err
	}
	noBrowserDir := filepath.Join(agyctlRoot, "no-browser-bin")
	return &Runner{
		BinPath:      bin,
		NoBrowserDir: noBrowserDir,
	}, nil
}

// ResolveBinary 按 AGYCTL_AGY_BIN -> PATH -> ~/.local/bin/agy 顺序查找官方 agy。
func ResolveBinary() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("AGYCTL_AGY_BIN")); custom != "" {
		if info, err := os.Stat(custom); err == nil && !info.IsDir() {
			return custom, nil
		}
		return "", fmt.Errorf("AGYCTL_AGY_BIN=%s 不存在或不可执行", custom)
	}
	if p, err := exec.LookPath("agy"); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, cand := range []string{
			filepath.Join(home, ".local", "bin", "agy"),
			filepath.Join(home, ".antigravity", "antigravity", "bin", "agy"),
			"/opt/homebrew/bin/agy",
			"/usr/local/bin/agy",
		} {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				return cand, nil
			}
		}
	}
	return "", errors.New("未找到官方 agy CLI，请先确认 agy 已安装并在 PATH 中")
}

// ProfileEnv 构造隔离账号的运行环境变量。
func ProfileEnv(profileHome string, blockBrowser bool, noBrowserDir string) []string {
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
	cmd := exec.CommandContext(ctx, r.BinPath, "login", "--no-browser")
	cmd.Env = ProfileEnv(profileHome, false, "")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// LoginStatus 调用官方 `agy login --status` 检查登录态是否有效。
func (r *Runner) LoginStatus(ctx context.Context, profileHome string) (bool, string, error) {
	nb, _ := r.ensureNoBrowserBin()
	cmd := exec.CommandContext(ctx, r.BinPath, "login", "--status")
	cmd.Env = ProfileEnv(profileHome, true, nb)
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
	nb, _ := r.ensureNoBrowserBin()
	cmd := exec.CommandContext(ctx, r.BinPath, "logout")
	cmd.Env = ProfileEnv(profileHome, true, nb)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("agy logout failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Usage 调用官方 `agy usage --json` 查询额度，并解析为结构化快照与推断套餐。
func (r *Runner) Usage(ctx context.Context, profileHome string) (*store.QuotaSnapshot, string, error) {
	snap, plan, _, err := r.UsageWithJSON(ctx, profileHome)
	return snap, plan, err
}

// UsageWithJSON 从同一次官方查询返回缓存快照和原始 JSON，供命令行直接输出。
func (r *Runner) UsageWithJSON(ctx context.Context, profileHome string) (*store.QuotaSnapshot, string, []byte, error) {
	nb, _ := r.ensureNoBrowserBin()
	cmd := exec.CommandContext(ctx, r.BinPath, "usage", "--json")
	cmd.Env = ProfileEnv(profileHome, true, nb)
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
	if len(command) == 0 {
		return 1, errors.New("command is empty")
	}
	bin := command[0]
	if bin == "agy" {
		bin = r.BinPath
	}
	cmd := exec.CommandContext(ctx, bin, command[1:]...)
	cmd.Env = ProfileEnv(profileHome, false, "")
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
