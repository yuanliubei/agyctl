package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"agyctl/internal/bridge"
	"agyctl/internal/profile"
	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

func newRmCmd(app *App) *cobra.Command {
	var (
		noLogout bool
		force    bool
	)

	cmd := &cobra.Command{
		Use:     "rm <alias|email>",
		Aliases: []string{"remove", "delete"},
		Short:   "安全删除指定账号（先检查 Paseo 占用，默认执行官方 agy logout 并清理隔离目录）",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			acc := store.Resolve(st, args[0])
			if acc == nil {
				return fmt.Errorf("未找到账号 %q", args[0])
			}

			// 预检：若 Paseo 桥接在线，检查是否有正在运行的 Antigravity 会话占用该账号。
			if !force {
				bCtx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
				agents, bErr := app.Bridge.ListAgents(bCtx)
				cancel()
				if bErr == nil {
					var busyAgents []string
					for _, ag := range agents {
						if ag.Busy && (ag.ActiveAccount == acc.ID || ag.ActiveAccount == acc.Alias || st.ActiveAccountID == acc.ID) {
							label := ag.Title
							if label == "" {
								label = ag.ID
							}
							busyAgents = append(busyAgents, label)
						}
					}
					if len(busyAgents) > 0 {
						return fmt.Errorf("当前有 %d 个运行中的 Paseo 会话正在使用该账号（%v），请等待其空闲、先切换其他账号，或加 --force 强制删除",
							len(busyAgents), busyAgents)
					}
				} else if !errors.Is(bErr, bridge.ErrBridgeUnavailable) {
					fmt.Printf("提示：无法检查 Paseo 会话状态: %v\n", bErr)
				}
			}

			if !force {
				msg := fmt.Sprintf("确认删除账号 %s (%s)？将清理其独立登录凭证与隔离目录", acc.Alias, acc.Email)
				if acc.ID == st.ActiveAccountID {
					msg += "（注意：该账号是当前默认账号）"
				}
				ok, err := confirmPrompt(msg, false)
				if err != nil || !ok {
					fmt.Println("已取消删除。")
					return nil
				}
			}

			profileHome := app.Store.ProfileHome(acc.ID)
			if !noLogout && acc.SignedIn {
				if runner, rErr := app.Runner(); rErr == nil {
					activeProxy, _ := app.ResolveAccountProxy(cmd.Context(), st, acc)
					lCtx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
					if err := runner.LogoutWithProxy(lCtx, profileHome, activeProxy); err != nil {
						fmt.Printf("警告：执行 agy logout 失败（将继续清理本地隔离目录）: %v\n", err)
					}
					cancel()
				}
			}

			hadManagedProxy := acc.Proxy != nil && acc.Proxy.EffectiveMode() == store.ProxyModeNode && acc.Proxy.LocalPort > 0
			if err := profile.SafeRemove(app.Store.ProfileRoot(acc.ID)); err != nil {
				return fmt.Errorf("清理隔离目录失败: %w", err)
			}

			removed, err := store.RemoveAccount(st, acc.ID)
			if err != nil {
				return err
			}
			if err := app.Store.Save(st); err != nil {
				return err
			}
			if hadManagedProxy {
				if cat, cErr := app.ProxyStore.Load(); cErr == nil {
					_ = app.ProxyRuntime.EnsureRunning(cmd.Context(), st, cat)
				}
			}

			fmt.Printf("已删除账号: %s (%s)\n", removed.Alias, removed.Email)
			if st.ActiveAccountID == "" && len(st.Accounts) > 0 {
				fmt.Println("提示：原默认账号已移除，请运行 `agyctl use` 指定新的默认账号。")
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&noLogout, "no-logout", false, "跳过 `agy logout`，仅删除本地隔离目录与记录")
	cmd.Flags().BoolVar(&force, "force", false, "跳过确认与 Paseo 占用预检")
	return cmd
}
