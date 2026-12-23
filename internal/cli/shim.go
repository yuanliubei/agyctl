package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"agyctl/internal/agy"
	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

const (
	shimRCStart = "# >>> agyctl shim >>>"
	shimRCEnd   = "# <<< agyctl shim <<<"
)

type shimStatus struct {
	Installed   bool   `json:"installed"`
	ShimDir     string `json:"shim_dir"`
	ShimPath    string `json:"shim_path"`
	RealAgyPath string `json:"real_agy_path,omitempty"`
	InPathFirst bool   `json:"in_path_first"`
	RCFile      string `json:"rc_file,omitempty"`
	RCUpdated   bool   `json:"rc_updated"`
}

func newShimCmd(app *App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "shim",
		Short: "管理终端 `agy` 透明接管脚本（直接敲 `agy` 自动使用当前默认账号及其固定代理节点）",
	}
	cmd.AddCommand(
		newShimInstallCmd(app),
		newShimUninstallCmd(app),
		newShimStatusCmd(app),
	)
	return cmd
}

func newShimInstallCmd(app *App) *cobra.Command {
	var noRC bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "安装 `agy` 透明接管脚本并将 shim 目录加入 shell PATH 最前",
		RunE: func(cmd *cobra.Command, args []string) error {
			if runtime.GOOS == "windows" {
				return errors.New("当前 shim 脚本仅支持 macOS/Linux；Windows 请使用 `agyctl open` 或 `agyctl exec`")
			}
			realAgy, err := agy.ResolveRealBinary(app.Store.ShimsDir())
			if err != nil {
				return err
			}
			selfBin, err := os.Executable()
			if err != nil {
				return err
			}
			if resolved, err := filepath.EvalSymlinks(selfBin); err == nil {
				selfBin = resolved
			}

			shimDir := app.Store.ShimsDir()
			if err := os.MkdirAll(shimDir, 0o700); err != nil {
				return err
			}
			shimPath := filepath.Join(shimDir, "agy")
			script := renderAgyShimScript(selfBin, realAgy, app.Store.RootDir)
			if err := os.WriteFile(shimPath, []byte(script), 0o755); err != nil {
				return err
			}

			rcPath := ""
			rcChanged := false
			if !noRC {
				rcPath = detectShellRC()
				if rcPath != "" {
					var rErr error
					rcChanged, rErr = upsertShimRCBlock(rcPath, shimDir)
					if rErr != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "警告：自动写入 %s 失败: %v\n", rcPath, rErr)
					}
				}
			}

			stat := inspectShimStatus(app)
			if app.JSONOutput {
				return printJSON(stat)
			}
			fmt.Printf("已安装 `agy` 透明接管脚本：%s\n", shimPath)
			fmt.Printf("真实官方 agy：%s\n", realAgy)
			if rcPath != "" {
				if rcChanged {
					fmt.Printf("已将 shim 目录加入 %s（新开终端生效，或当前终端运行 `source %s`）。\n", rcPath, rcPath)
				} else {
					fmt.Printf("%s 中已包含 agyctl shim PATH 配置。\n", rcPath)
				}
			} else {
				fmt.Printf("请手动将以下行加入你的 shell 配置文件：\n  export PATH=%q\n", shimDir+":$PATH")
			}
			fmt.Println("以后直接运行 `agy`，将自动使用当前默认账号的隔离目录和固定代理节点（临时跳过可加 `AGYCTL_BYPASS_SHIM=1 agy`）。")
			return nil
		},
	}
	cmd.Flags().BoolVar(&noRC, "no-rc", false, "仅写入 shim 脚本，不修改 ~/.zshrc / ~/.bashrc")
	return cmd
}

func newShimUninstallCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "卸载终端 `agy` 透明接管脚本并清理 shell 配置",
		RunE: func(cmd *cobra.Command, args []string) error {
			shimPath := filepath.Join(app.Store.ShimsDir(), "agy")
			if err := os.Remove(shimPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if rcPath := detectShellRC(); rcPath != "" {
				_, _ = removeShimRCBlock(rcPath)
			}
			fmt.Println("已卸载 `agy` 透明接管脚本，终端将恢复直接调用原始 `agy`。")
			return nil
		},
	}
}

func newShimStatusCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "查看终端 `agy` 接管状态与 PATH 优先级",
		RunE: func(cmd *cobra.Command, args []string) error {
			stat := inspectShimStatus(app)
			if app.JSONOutput {
				return printJSON(stat)
			}
			fmt.Printf("接管状态: installed=%v, path_first=%v\n", stat.Installed, stat.InPathFirst)
			fmt.Printf("Shim路径: %s\n", stat.ShimPath)
			if stat.RealAgyPath != "" {
				fmt.Printf("真实 agy: %s\n", stat.RealAgyPath)
			}
			if stat.RCFile != "" {
				fmt.Printf("Shell RC: %s (已配置=%v)\n", stat.RCFile, stat.RCUpdated)
			}
			if stat.Installed && !stat.InPathFirst {
				fmt.Printf("提示：当前终端 PATH 中 shim 未排在前面，请运行 `export PATH=\"%s:$PATH\"` 或重开终端。\n", stat.ShimDir)
			}
			return nil
		},
	}
}

// newShimExecCmd 是供 ~/.config/agyctl/shims/agy 内部调用的隐藏入口，零提示直接原地 exec 真实 agy。
func newShimExecCmd(app *App) *cobra.Command {
	cmd := &cobra.Command{
		Use:                "_shim-exec",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 && args[0] == "--" {
				args = args[1:]
			}
			realAgy, err := agy.ResolveRealBinary(app.Store.ShimsDir())
			if err != nil {
				return err
			}

			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			acc := store.FindByID(st, st.ActiveAccountID)
			if acc == nil || !acc.SignedIn {
				// 未激活任何 agyctl 账号时，原样透传真实 agy，避免阻断首次使用。
				return execReplace(realAgy, args, os.Environ())
			}

			profileHome := app.Store.ProfileHome(acc.ID)
			if err := app.Profile.Ensure(profileHome); err != nil {
				return fmt.Errorf("同步账号 %s 隔离目录失败: %w", acc.Alias, err)
			}
			activeProxy, err := app.ResolveAccountProxy(cmd.Context(), st, acc)
			if err != nil {
				return err
			}
			env := agy.ProfileEnvWithProxy(profileHome, false, "", activeProxy)
			return execReplace(realAgy, args, env)
		},
	}
	return cmd
}

func renderAgyShimScript(agyctlBin, realAgy, agyctlHome string) string {
	return fmt.Sprintf(`#!/bin/sh
# %s
# Generated by agyctl shim install. Set AGYCTL_BYPASS_SHIM=1 to call real agy directly.
if [ "${AGYCTL_BYPASS_SHIM:-}" = "1" ]; then
  exec %s "$@"
fi
if [ -z "${AGYCTL_HOME:-}" ]; then
  export AGYCTL_HOME=%s
fi
exec %s _shim-exec -- "$@"
`, agy.ShimMarker, shellSingleQuote(realAgy), shellSingleQuote(agyctlHome), shellSingleQuote(agyctlBin))
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func detectShellRC() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	shell := filepath.Base(os.Getenv("SHELL"))
	switch shell {
	case "zsh":
		return filepath.Join(home, ".zshrc")
	case "bash":
		if runtime.GOOS == "darwin" {
			return filepath.Join(home, ".bash_profile")
		}
		return filepath.Join(home, ".bashrc")
	default:
		if _, err := os.Stat(filepath.Join(home, ".zshrc")); err == nil {
			return filepath.Join(home, ".zshrc")
		}
		return filepath.Join(home, ".profile")
	}
}

func upsertShimRCBlock(rcPath, shimDir string) (bool, error) {
	existing, err := os.ReadFile(rcPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	block := fmt.Sprintf("%s\nexport PATH=%s\n%s\n", shimRCStart, fmt.Sprintf("%q", shimDir+":$PATH"), shimRCEnd)
	content := string(existing)
	if strings.Contains(content, shimRCStart) && strings.Contains(content, shimRCEnd) {
		start := strings.Index(content, shimRCStart)
		end := strings.Index(content[start:], shimRCEnd)
		if end >= 0 {
			endIdx := start + end + len(shimRCEnd)
			if endIdx < len(content) && content[endIdx] == '\n' {
				endIdx++
			}
			replaced := content[:start] + block + content[endIdx:]
			if replaced == content {
				return false, nil
			}
			return true, os.WriteFile(rcPath, []byte(replaced), 0o644)
		}
	}
	if len(content) > 0 && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += "\n" + block
	return true, os.WriteFile(rcPath, []byte(content), 0o644)
}

func removeShimRCBlock(rcPath string) (bool, error) {
	existing, err := os.ReadFile(rcPath)
	if err != nil {
		return false, err
	}
	content := string(existing)
	start := strings.Index(content, shimRCStart)
	if start < 0 {
		return false, nil
	}
	end := strings.Index(content[start:], shimRCEnd)
	if end < 0 {
		return false, nil
	}
	endIdx := start + end + len(shimRCEnd)
	if endIdx < len(content) && content[endIdx] == '\n' {
		endIdx++
	}
	if start > 0 && content[start-1] == '\n' {
		start--
	}
	updated := content[:start] + content[endIdx:]
	return true, os.WriteFile(rcPath, []byte(updated), 0o644)
}

func inspectShimStatus(app *App) shimStatus {
	shimDir := app.Store.ShimsDir()
	shimPath := filepath.Join(shimDir, "agy")
	stat := shimStatus{
		ShimDir:  shimDir,
		ShimPath: shimPath,
		RCFile:   detectShellRC(),
	}
	if info, err := os.Stat(shimPath); err == nil && !info.IsDir() {
		stat.Installed = true
	}
	if realBin, err := agy.ResolveRealBinary(shimDir); err == nil {
		stat.RealAgyPath = realBin
	}
	absShim, _ := filepath.Abs(shimPath)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		cand := filepath.Join(dir, "agy")
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			absCand, _ := filepath.Abs(cand)
			stat.InPathFirst = absCand == absShim
			break
		}
	}
	if stat.RCFile != "" {
		if raw, err := os.ReadFile(stat.RCFile); err == nil {
			stat.RCUpdated = strings.Contains(string(raw), shimRCStart)
		}
	}
	return stat
}
