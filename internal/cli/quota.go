package cli

import (
	"errors"
	"fmt"
	"math"
	"os"
	"text/tabwriter"
	"time"

	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

type quotaOutputRow struct {
	Alias       string               `json:"alias"`
	Email       string               `json:"email"`
	Plan        string               `json:"plan"`
	Active      bool                 `json:"active"`
	LastQuotaAt *time.Time           `json:"last_quota_at,omitempty"`
	Quota       *store.QuotaSnapshot `json:"quota,omitempty"`
	Refreshed   bool                 `json:"refreshed"`
	Error       string               `json:"error,omitempty"`
}

func newQuotaCmd(app *App) *cobra.Command {
	var (
		all     bool
		refresh bool
		force   bool
	)

	cmd := &cobra.Command{
		Use:   "quota [alias|email]",
		Short: "查看指定或全部账号的 5 小时/每周额度缓存（实时刷新请用 `agyctl refresh`）",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			if len(st.Accounts) == 0 {
				return errors.New("暂无账号，请先运行 `agyctl login`")
			}

			var targets []*store.Account
			switch {
			case all:
				for i := range st.Accounts {
					targets = append(targets, &st.Accounts[i])
				}
			case len(args) == 1:
				acc := store.Resolve(st, args[0])
				if acc == nil {
					return fmt.Errorf("未找到账号 %q", args[0])
				}
				targets = []*store.Account{acc}
			default:
				acc := store.FindByID(st, st.ActiveAccountID)
				if acc == nil {
					for i := range st.Accounts {
						targets = append(targets, &st.Accounts[i])
					}
				} else {
					targets = []*store.Account{acc}
				}
			}

			results := make([]quotaOutputRow, 0, len(targets))
			if refresh {
				refreshed, rErr := executeSafeRefresh(cmd.Context(), app, st, targets, refreshOptions{
					Force: force,
					Quiet: app.JSONOutput,
				})
				if rErr != nil {
					return rErr
				}
				for _, item := range refreshed {
					row := quotaOutputRow{
						Alias:       item.Alias,
						Email:       item.Email,
						Plan:        item.Plan,
						Active:      item.Active,
						LastQuotaAt: item.LastQuotaAt,
						Quota:       item.Quota,
						Refreshed:   item.Status == "refreshed",
					}
					if item.Status == "error" || item.Status == "aborted" {
						row.Error = item.Note
					}
					results = append(results, row)
				}
			} else {
				for _, acc := range targets {
					results = append(results, quotaOutputRow{
						Alias:       acc.Alias,
						Email:       acc.Email,
						Plan:        acc.Plan,
						Active:      acc.ID == st.ActiveAccountID,
						LastQuotaAt: acc.LastQuotaAt,
						Quota:       acc.Quota,
					})
				}
			}

			if app.JSONOutput {
				return printJSON(results)
			}

			now := time.Now()
			for i, r := range results {
				if i > 0 {
					fmt.Println()
				}
				activeMark := ""
				if r.Active {
					activeMark = " [当前默认]"
				}
				plan := r.Plan
				if plan == "" {
					plan = "Unknown"
				}
				fmt.Printf("=== %s (%s) [%s]%s · 上次查额: %s ===\n",
					r.Alias, r.Email, plan, activeMark, formatRelativeAgo(r.LastQuotaAt, now))
				if r.Error != "" {
					fmt.Printf("  错误: %s\n", r.Error)
					continue
				}
				if r.Quota == nil {
					fmt.Println("  尚无额度缓存，运行 `agyctl refresh " + r.Alias + "` 刷新。")
					continue
				}
				if r.Quota.IsShared {
					fmt.Println("  额度类型: Workspace 共享 / PAYG（无消费者 5h/每周重置桶）")
					if r.Quota.RawSummary != "" {
						fmt.Printf("  摘要: %s\n", r.Quota.RawSummary)
					}
					continue
				}
				tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "  POOL\tWINDOW\tREMAINING\tRESET IN\tRESET AT (LOCAL)")
				for _, g := range r.Quota.Groups {
					for _, b := range g.Buckets {
						pct := int(math.Round(b.RemainingFraction * 100))
						localReset := "-"
						if b.ResetTime != "" {
							if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil {
								localReset = t.Local().Format("2006-01-02 15:04")
							} else {
								localReset = b.ResetTime
							}
						}
						win := b.Window
						if win == "" {
							win = b.Name
						}
						fmt.Fprintf(tw, "  %s\t%s\t%d%%\t%s\t%s\n",
							g.Name,
							win,
							pct,
							formatResetCountdown(b.ResetTime, now),
							localReset,
						)
					}
				}
				_ = tw.Flush()
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, "查看全部账号的额度缓存")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "兼容开关：调用与 `agyctl refresh` 相同的安全刷新逻辑")
	cmd.Flags().BoolVar(&force, "force", false, "配合 --refresh 忽略单账号 5 分钟冷却限制")
	return cmd
}
