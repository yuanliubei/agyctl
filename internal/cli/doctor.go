package cli

import (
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

	"agyctl/internal/bridge"
	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok" | "warn" | "fail"
	Detail string `json:"detail"`
}

func newDoctorCmd(app *App) *cobra.Command {
	var checkLogin bool

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "全面体检 agy 环境、账号隔离凭证、Keychain 冲突与 Paseo 热重载桥接状态",
		RunE: func(cmd *cobra.Command, args []string) error {
			checks := make([]doctorCheck, 0, 12)

			// 1. 检查官方 agy 二进制与版本
			runner, rErr := app.Runner()
			if rErr != nil {
				checks = append(checks, doctorCheck{
					Name:   "agy-cli",
					Status: "fail",
					Detail: rErr.Error(),
				})
			} else {
				vCtx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
				ver, _ := runner.Version(vCtx)
				cancel()
				if ver == "" {
					ver = "available"
				}
				checks = append(checks, doctorCheck{
					Name:   "agy-cli",
					Status: "ok",
					Detail: fmt.Sprintf("%s (%s)", runner.BinPath, ver),
				})
			}

			// 2. 检查系统登录凭证（Keychain vs 文件），仅做只读存在性检查
			sysDetail := checkSystemCredentialPresence()
			checks = append(checks, doctorCheck{
				Name:   "system-credential",
				Status: "ok",
				Detail: sysDetail,
			})

			// 3. 检查每个托管账号的隔离目录健康度与（可选）登录态
			st, err := app.Store.Load()
			if err != nil {
				checks = append(checks, doctorCheck{
					Name:   "state-store",
					Status: "fail",
					Detail: err.Error(),
				})
			} else {
				checks = append(checks, doctorCheck{
					Name:   "state-store",
					Status: "ok",
					Detail: fmt.Sprintf("%s（共 %d 个账号，激活: %s）", app.Store.StatePath(), len(st.Accounts), activeAliasOrNone(st)),
				})
				for i := range st.Accounts {
					acc := &st.Accounts[i]
					pHome := app.Store.ProfileHome(acc.ID)
					hr := app.Profile.CheckHealth(pHome)
					status := "ok"
					var notes []string
					if len(hr.Issues) > 0 {
						status = "warn"
						notes = append(notes, strings.Join(hr.Issues, "; "))
					} else {
						notes = append(notes, "隔离目录与凭证文件正常")
					}
					if checkLogin && runner != nil && hr.TokenFilePresent {
						activeProxy, pErr := app.ResolveAccountProxy(cmd.Context(), st, acc)
						if pErr != nil {
							status = "fail"
							notes = append(notes, pErr.Error())
						} else {
							lCtx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
							ok, msg, lErr := runner.LoginStatusWithProxy(lCtx, pHome, activeProxy)
							cancel()
							if lErr != nil || !ok {
								status = "fail"
								if msg == "" && lErr != nil {
									msg = lErr.Error()
								}
								notes = append(notes, fmt.Sprintf("agy login --status 异常: %s", msg))
							} else {
								notes = append(notes, "agy login --status=OK")
							}
						}
					}
					if acc.Proxy != nil && acc.Proxy.EffectiveMode() != store.ProxyModeInherit {
						notes = append(notes, "代理="+formatAccountProxyShort(acc))
					}
					checks = append(checks, doctorCheck{
						Name:   "account:" + acc.Alias,
						Status: status,
						Detail: strings.Join(notes, " | "),
					})
				}
			}

			// 4. 检查 Paseo 桥接插件连通性与双插件冲突
			bCtx, cancel := context.WithTimeout(cmd.Context(), 4*time.Second)
			bStat, bErr := app.Bridge.Status(bCtx)
			cancel()
			if bErr != nil {
				detail := fmt.Sprintf("未连接 (%v) — 如需在 Paseo 中免重启立即热生效，请安装并启用 paseo-bridge 插件", bErr)
				if errors.Is(bErr, bridge.ErrBridgeUnavailable) {
					detail = "agyctl-bridge 未运行 — 在仓库目录运行 `make bridge-install`（或 `paseo plugin install <path>/paseo-bridge`）启用热重载"
				}
				checks = append(checks, doctorCheck{
					Name:   "paseo-bridge",
					Status: "warn",
					Detail: detail,
				})
			} else {
				checks = append(checks, doctorCheck{
					Name:   "paseo-bridge",
					Status: "ok",
					Detail: fmt.Sprintf("已连接 v%s（paseo_ready=%v，活跃账号=%s）", bStat.PluginVersion, bStat.PaseoReady, bStat.ActiveAlias),
				})
			}

			// 5. 检查是否同时启用了 antigravity-accounts 插件（方案 B 下建议停用以防 hook 抢占 HOME）
			if conflict := detectConflictingPaseoPlugin(); conflict != "" {
				checks = append(checks, doctorCheck{
					Name:   "paseo-plugin-conflict",
					Status: "warn",
					Detail: conflict,
				})
			} else {
				checks = append(checks, doctorCheck{
					Name:   "paseo-plugin-conflict",
					Status: "ok",
					Detail: "未检测到与 agyctl-bridge 冲突的多账号插件",
				})
			}

			// 6. 检查固定代理内核、绑定端口与 agy shim 接管状态
			if st != nil {
				cat, _ := app.ProxyStore.Load()
				pStat := app.ProxyRuntime.Status(st, cat)
				switch {
				case !pStat.NeedsManaged && len(pStat.Ports) == 0:
					detail := "未绑定账号固定节点（零额外代理进程）"
					if pStat.KernelFound {
						detail += fmt.Sprintf("；已探测内核 %s", pStat.KernelPath)
					}
					checks = append(checks, doctorCheck{
						Name:   "proxy-runtime",
						Status: "ok",
						Detail: detail,
					})
				default:
					down := 0
					for _, ps := range pStat.Ports {
						if !ps.Listening {
							down++
						}
					}
					if down > 0 {
						checks = append(checks, doctorCheck{
							Name:   "proxy-runtime",
							Status: "fail",
							Detail: fmt.Sprintf("%d/%d 个账号固定代理端口未监听（Fail-Closed 会拦截启动；请运行 `agyctl proxy up`）", down, len(pStat.Ports)),
						})
					} else {
						detail := fmt.Sprintf("运行正常（PID=%d，%d 个固定端口均监听中）", pStat.PID, len(pStat.Ports))
						if !pStat.NeedsManaged {
							detail = fmt.Sprintf("直透代理正常（%d 个端口均监听中）", len(pStat.Ports))
						} else if pStat.ConfigChanged {
							detail += "；配置有变更，建议运行 `agyctl proxy up`"
						}
						checks = append(checks, doctorCheck{
							Name:   "proxy-runtime",
							Status: "ok",
							Detail: detail,
						})
					}
				}
			}

			shimStat := inspectShimStatus(app)
			if shimStat.Installed && shimStat.InPathFirst {
				checks = append(checks, doctorCheck{
					Name:   "agy-shim",
					Status: "ok",
					Detail: fmt.Sprintf("已接管终端 `agy`（%s -> %s）", shimStat.ShimPath, shimStat.RealAgyPath),
				})
			} else if shimStat.Installed {
				checks = append(checks, doctorCheck{
					Name:   "agy-shim",
					Status: "warn",
					Detail: fmt.Sprintf("已安装 %s，但 PATH 中未排在真实 agy 之前（重新打开终端或运行 `agyctl shim status` 查看）", shimStat.ShimPath),
				})
			} else {
				checks = append(checks, doctorCheck{
					Name:   "agy-shim",
					Status: "ok",
					Detail: "未安装终端 `agy` 接管（如需直接敲 `agy` 自动带账号+代理，运行 `agyctl shim install`）",
				})
			}

			if app.JSONOutput {
				return printJSON(checks)
			}

			for _, c := range checks {
				badge := "[OK]  "
				switch c.Status {
				case "warn":
					badge = "[WARN]"
				case "fail":
					badge = "[FAIL]"
				}
				fmt.Printf("%s %-24s %s\n", badge, c.Name, c.Detail)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&checkLogin, "check-login", false, "逐个调用 `agy login --status` 校验登录态（串行，默认跳过以保持纯本地秒级完成）")
	return cmd
}

func activeAliasOrNone(st *store.State) string {
	if acc := store.FindByID(st, st.ActiveAccountID); acc != nil {
		return acc.Alias
	}
	return "none"
}

func checkSystemCredentialPresence() string {
	home, _ := os.UserHomeDir()
	filePath := filepath.Join(home, ".gemini", "jetski-standalone-oauth-token")
	_, fErr := os.Stat(filePath)
	hasFile := fErr == nil

	hasKeychain := false
	if runtime.GOOS == "darwin" {
		// 仅检查钥匙串项是否存在（不带 -w，绝不读取密钥内容）。
		cmd := exec.Command("/usr/bin/security", "find-generic-password", "-s", "gemini", "-a", "antigravity")
		if err := cmd.Run(); err == nil {
			hasKeychain = true
		}
	}
	return fmt.Sprintf("系统文件凭证=%v, macOS Keychain=%v（agyctl 托管账号走独立隔离目录，互不干扰）", hasFile, hasKeychain)
}

func detectConflictingPaseoPlugin() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	paseoHome := strings.TrimSpace(os.Getenv("PASEO_HOME"))
	if paseoHome == "" {
		paseoHome = filepath.Join(home, ".paseo")
	}
	cfgPath := filepath.Join(paseoHome, "config.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		// 退回到目录存在性检查
		if _, statErr := os.Stat(filepath.Join(paseoHome, "plugins", "antigravity-accounts")); statErr == nil {
			return "检测到 ~/.paseo/plugins/antigravity-accounts 已安装；若启用 agyctl-bridge，请停用或卸载 antigravity-accounts 以免双插件争抢 agent.open.before"
		}
		return ""
	}
	var cfg map[string]any
	if json.Unmarshal(raw, &cfg) == nil {
		if disabledList, ok := cfg["disabledPlugins"].([]any); ok {
			for _, item := range disabledList {
				if s, ok := item.(string); ok && s == "antigravity-accounts" {
					return ""
				}
			}
		}
	}
	if _, statErr := os.Stat(filepath.Join(paseoHome, "plugins", "antigravity-accounts")); statErr == nil {
		return "检测到 antigravity-accounts 插件处于已安装状态；使用 agyctl-bridge 时请运行 `paseo plugin disable antigravity-accounts` 避免两个插件同时注入 HOME"
	}
	return ""
}
