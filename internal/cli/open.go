package cli

import (
	"context"
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"agyctl/internal/store"
	"agyctl/internal/tui"

	"github.com/spf13/cobra"
)

func newOpenCmd(app *App) *cobra.Command {
	var current bool
	cmd := &cobra.Command{
		Use:     "open [alias|email]",
		Short:   "交互选号，在当前终端启动官方 agy（仅本次生效）",
		Example: "  agyctl open\n  agyctl open pro1\n  agyctl open --current",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if current && len(args) > 0 {
				return errors.New("--current 与指定账号只能选一种")
			}
			acc, err := selectAccount(app, args, !current, "启动 agy")
			if err != nil || acc == nil {
				return err
			}
			return runInProfile(cmd, app, nil, acc, []string{"agy"})
		},
	}
	cmd.Flags().BoolVar(&current, "current", false, "直接使用当前默认账号")
	return cmd
}

func newUsageCmd(app *App) *cobra.Command {
	var interactive, current bool
	cmd := &cobra.Command{
		Use:     "usage [alias|email]",
		Short:   "默认交互选号，回车后调用官方 agy usage 查询实时额度并更新缓存",
		Example: "  agyctl usage\n  agyctl usage --current\n  agyctl usage pro1 --json",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if current && len(args) > 0 {
				return errors.New("--current 与指定账号只能选一种")
			}
			if interactive && len(args) > 0 {
				return errors.New("--interactive 与指定账号只能选一种")
			}
			pick := interactive || (!current && !app.JSONOutput && !cmd.Flags().Changed("interactive"))
			acc, err := selectAccount(app, args, pick, "查询实时额度")
			if err != nil || acc == nil {
				return err
			}
			return queryUsage(cmd, app, acc)
		},
	}
	cmd.Flags().BoolVar(&current, "current", false, "直接查询当前默认账号")
	cmd.Flags().BoolVarP(&interactive, "interactive", "i", false, "显式选号，适用于 --json 默认查询当前账号的场景")
	cmd.MarkFlagsMutuallyExclusive("current", "interactive")
	return cmd
}

func selectAccount(app *App, args []string, interactive bool, action string) (*store.Account, error) {
	st, err := app.Store.Load()
	if err != nil {
		return nil, err
	}
	if len(st.Accounts) == 0 {
		return nil, errors.New("暂无账号，请先运行 `agyctl login`")
	}
	var acc *store.Account
	switch {
	case len(args) > 0:
		acc = store.Resolve(st, args[0])
		if acc == nil {
			return nil, fmt.Errorf("未找到账号 %q", args[0])
		}
	case interactive:
		strategy, err := store.ParseBestStrategy("", st.Settings.BestStrategy)
		if err != nil {
			return nil, err
		}
		ranked := store.RankBestAccountsWithStrategy(st, strategy, time.Now())
		return tui.SelectAccount(st.Accounts, st.ActiveAccountID, ranked, action)
	default:
		acc = store.FindByID(st, st.ActiveAccountID)
		if acc == nil {
			return nil, errors.New("尚未设置默认账号，请指定账号或运行 `agyctl use`")
		}
	}
	return acc, nil
}

func queryUsage(cmd *cobra.Command, app *App, acc *store.Account) error {
	runner, home, activeProxy, err := prepareProfile(cmd.Context(), app, nil, acc)
	if err != nil {
		return err
	}
	if !app.JSONOutput {
		fmt.Fprintf(cmd.ErrOrStderr(), "正在查询 %s 的实时额度...\n", acc.Alias)
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	snap, plan, raw, err := runner.UsageWithJSONAndProxy(ctx, home, activeProxy)
	if err != nil {
		return err
	}
	_, saveErr := saveQuota(app.Store, acc.ID, snap, plan)
	out := cmd.OutOrStdout()
	if app.JSONOutput {
		_, err = out.Write(raw)
	} else {
		table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(table, "Quota:")
		if snap.IsShared && snap.RawSummary != "" {
			fmt.Fprintln(table, snap.RawSummary)
		} else {
			if len(snap.Groups) == 0 {
				fmt.Fprintln(table, snap.Description)
			}
			for _, group := range snap.Groups {
				for _, bucket := range group.Buckets {
					reset := bucket.ResetTime
					if t, parseErr := time.Parse(time.RFC3339, reset); parseErr == nil {
						reset = t.Local().Format("2006-01-02 15:04 MST")
					}
					name := bucket.Name
					if name == "" {
						name = bucket.Window
					}
					fmt.Fprintf(table, "%s\t%s\t%.0f%%\t%s\n", group.Name, name, bucket.RemainingFraction*100, reset)
				}
			}
		}
		err = table.Flush()
	}
	if saveErr != nil {
		return fmt.Errorf("已获取额度，但保存缓存失败: %w", saveErr)
	}
	return err
}
