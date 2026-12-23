package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"agyctl/internal/bridge"
	"agyctl/internal/store"
	"agyctl/internal/tui"

	"github.com/spf13/cobra"
)

func newUseCmd(app *App) *cobra.Command {
	var (
		useBest      bool
		strategyFlag string
		reload       bool
		noReload     bool
		agentID      string
		force        bool
	)

	cmd := &cobra.Command{
		Use:   "use [alias|email]",
		Short: "切换默认账号并热重载 Paseo 空闲会话（无参数时打开交互式 TUI 选号）",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			if len(st.Accounts) == 0 {
				return errors.New("暂无可切换账号，请先运行 `agyctl login` 或 `agyctl import cockpit`")
			}

			var target *store.Account
			reason := "manual"

			switch {
			case useBest:
				strat, sErr := store.ParseBestStrategy(strategyFlag, st.Settings.BestStrategy)
				if sErr != nil {
					return sErr
				}
				ranked := store.RankBestAccountsWithStrategy(st, strat, time.Now())
				if len(ranked) == 0 {
					return errors.New("未找到已登录的候选账号")
				}
				top := ranked[0]
				fmt.Printf("智能推荐最优账号（策略: %s）: %s (%s) — %s\n", strat, top.Account.Alias, top.Account.Email, top.Reason)
				if !force {
					ok, err := confirmPrompt(fmt.Sprintf("确认切换到 %s？", top.Account.Alias), true)
					if err != nil || !ok {
						fmt.Println("已取消切换。")
						return nil
					}
				}
				target = store.FindByID(st, top.Account.ID)
				reason = "best:" + string(strat)

			case len(args) == 0:
				strat, sErr := store.ParseBestStrategy(strategyFlag, st.Settings.BestStrategy)
				if sErr != nil {
					return sErr
				}
				ranked := store.RankBestAccountsWithStrategy(st, strat, time.Now())
				chosen, err := tui.SelectAccount(st.Accounts, st.ActiveAccountID, ranked, "切换并热重载 Paseo")
				if err != nil {
					return err
				}
				if chosen == nil {
					fmt.Println("已取消切换。")
					return nil
				}
				target = store.FindByID(st, chosen.ID)
				reason = "tui"

			default:
				target = store.Resolve(st, args[0])
				if target == nil {
					return fmt.Errorf("未找到账号 %q（运行 `agyctl ls` 查看全部账号）", args[0])
				}
			}

			if !target.SignedIn {
				return fmt.Errorf("账号 %s 尚未完成登录，请先运行 `agyctl login %s`", target.Alias, target.Alias)
			}

			// 高频切换风控护栏：短时间内连续切号超过阈值时温和提醒，需人工确认。
			now := time.Now().UTC()
			if st.ActiveAccountID != "" && st.ActiveAccountID != target.ID && !force {
				window := time.Duration(st.Settings.SwitchWarnWindowMinutes) * time.Minute
				recent := store.RecentSwitchCount(st, window, now)
				if recent >= st.Settings.SwitchWarnThreshold {
					fmt.Printf("风控提示：过去 %d 分钟内已切换过 %d 次账号，频繁切号会增加异常会话风险。\n",
						st.Settings.SwitchWarnWindowMinutes, recent)
					ok, err := confirmPrompt(fmt.Sprintf("确认仍然切换到 %s？", target.Alias), false)
					if err != nil || !ok {
						fmt.Println("已取消切换。")
						return nil
					}
				}
			}

			profileHome := app.Store.ProfileHome(target.ID)
			if err := app.Profile.Ensure(profileHome); err != nil {
				return fmt.Errorf("同步隔离目录失败: %w", err)
			}

			// 若目标账号绑定了固定节点，切号时立刻确保对应本地代理端口就绪（Fail-Closed）。
			activeProxy, err := app.ResolveAccountProxy(cmd.Context(), st, target)
			if err != nil {
				return err
			}

			switched, err := store.RecordSwitch(st, target.ID, reason, now)
			if err != nil {
				return err
			}
			if err := app.Store.Save(st); err != nil {
				return err
			}

			fmt.Printf("已切换默认账号 -> %s (%s)\n", switched.Alias, switched.Email)
			if activeProxy != nil {
				switch activeProxy.Mode {
				case store.ProxyModeNode:
					fmt.Printf("固定代理节点 -> %s (%s)\n", activeProxy.NodeName, activeProxy.ProxyURL)
				case store.ProxyModeDirect:
					fmt.Println("代理策略 -> direct（强制直连，清空宿主机代理变量）")
				}
			}

			shouldReload := reload && !noReload
			if shouldReload {
				synced, err := syncPaseoCatalog(cmd.Context(), app.Store)
				if err != nil {
					fmt.Printf("警告：Paseo 全局模型列表同步失败: %v\n", err)
				} else if synced {
					fmt.Println("已同步 Paseo 全局模型列表。")
				}
				triggerPaseoReload(cmd.Context(), app, agentID, switched.Alias)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&useBest, "best", false, "按本地缓存额度智能推荐并切换最优账号（需确认）")
	cmd.Flags().StringVarP(&strategyFlag, "strategy", "s", "", "选号策略: reset（默认，最快周重置优先）| reset-5h（最快5h重置）| most（最充裕）| weekly（每周余量拉平）")
	cmd.Flags().BoolVar(&reload, "reload", true, "切换后同步 Paseo 全局模型列表并热重载空闲会话")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "仅切换 agyctl 默认账号，不通知 Paseo")
	cmd.Flags().StringVar(&agentID, "agent", "", "仅热重载指定的 Paseo agent ID")
	cmd.Flags().BoolVar(&force, "force", false, "跳过高频切换确认与推荐确认")
	return cmd
}

func triggerPaseoReload(ctx context.Context, app *App, agentID, alias string) {
	resp, err := app.Bridge.Reload(ctx, bridge.ReloadRequest{
		AgentID: agentID,
		Reason:  "agyctl use " + alias,
	})
	if err != nil {
		if errors.Is(err, bridge.ErrBridgeUnavailable) {
			fmt.Println("提示：未检测到运行中的 agyctl-bridge Paseo 桥接插件（运行 `agyctl doctor` 查看接入说明）。")
			return
		}
		fmt.Printf("警告：通知 Paseo 热重载失败: %v\n", err)
		return
	}
	if resp.Reloaded == 0 && resp.SkippedBusy == 0 && resp.Failed == 0 {
		fmt.Println("Paseo 未找到匹配的 Antigravity 会话，本次没有重载会话。")
		return
	}
	fmt.Printf("Paseo 热重载完成：已立即生效 %d 个空闲会话", resp.Reloaded)
	if resp.SkippedBusy > 0 {
		fmt.Printf("，安全跳过 %d 个运行中会话（回合结束后请再次运行 agyctl use %s）", resp.SkippedBusy, alias)
	}
	if resp.Failed > 0 {
		fmt.Printf("，失败 %d 个", resp.Failed)
	}
	fmt.Println("。")
}
