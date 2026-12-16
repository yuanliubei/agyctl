package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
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
		Short: "查看指定或全部账号的 5 小时/每周额度与下次重置时间（默认读缓存，--refresh 走官方 agy usage）",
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
					// 若未激活默认账号，则展示全部缓存（不自动刷新）。
					for i := range st.Accounts {
						targets = append(targets, &st.Accounts[i])
					}
				} else {
					targets = []*store.Account{acc}
				}
			}

			cooldown := time.Duration(st.Settings.QuotaCooldownMinutes) * time.Minute
			results := make([]quotaOutputRow, 0, len(targets))
			dirty := false

			if refresh {
				runner, err := app.Runner()
				if err != nil {
					return err
				}
				queriedCount := 0
				for idx, acc := range targets {
					row := quotaOutputRow{
						Alias:       acc.Alias,
						Email:       acc.Email,
						Plan:        acc.Plan,
						Active:      acc.ID == st.ActiveAccountID,
						LastQuotaAt: acc.LastQuotaAt,
						Quota:       acc.Quota,
					}
					if !acc.SignedIn {
						row.Error = "账号未登录"
						results = append(results, row)
						continue
					}
					// 单账号冷却护栏，防止短时间反复刷接口。
					if !force && acc.LastQuotaAt != nil && time.Since(*acc.LastQuotaAt) < cooldown {
						remain := cooldown - time.Since(*acc.LastQuotaAt)
						if !app.JSONOutput {
							fmt.Fprintf(os.Stderr, "[%s] 命中冷却缓存（距上次查询不足 %d 分钟，还需 %ds；加 --force 可强制刷新）\n",
								acc.Alias, st.Settings.QuotaCooldownMinutes, int(remain.Seconds()))
						}
						results = append(results, row)
						continue
					}
					// 多账号刷新严格串行 + 2~5s 随机间隔，杜绝并发齐射。
					if queriedCount > 0 {
						jitter := time.Duration(2000+rand.IntN(3000)) * time.Millisecond
						if !app.JSONOutput {
							fmt.Fprintf(os.Stderr, "串行退避 %.1fs 后查询下一个账号 (%d/%d)...\n", jitter.Seconds(), idx+1, len(targets))
						}
						select {
						case <-cmd.Context().Done():
							return cmd.Context().Err()
						case <-time.After(jitter):
						}
					}

					profileHome := app.Store.ProfileHome(acc.ID)
					if err := app.Profile.Ensure(profileHome); err != nil {
						row.Error = fmt.Sprintf("同步隔离目录失败: %v", err)
						results = append(results, row)
						continue
					}
					if !app.JSONOutput {
						fmt.Fprintf(os.Stderr, "正在通过官方 `agy usage --json` 查询 %s...\n", acc.Alias)
					}
					qCtx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
					snap, plan, qErr := runner.Usage(qCtx, profileHome)
					cancel()
					queriedCount++
					if qErr != nil {
						row.Error = qErr.Error()
						results = append(results, row)
						continue
					}
					now := snap.FetchedAt
					acc.Quota = snap
					acc.LastQuotaAt = &now
					acc.UpdatedAt = now
					if plan != "" && plan != "Unknown" {
						acc.Plan = plan
					}
					row.Plan = acc.Plan
					row.LastQuotaAt = acc.LastQuotaAt
					row.Quota = acc.Quota
					row.Refreshed = true
					dirty = true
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

			if dirty {
				if err := app.Store.Save(st); err != nil {
					return err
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
					fmt.Println("  尚无额度缓存，运行 `agyctl quota " + r.Alias + " --refresh` 查询。")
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

	cmd.Flags().BoolVar(&all, "all", false, "查询全部账号的额度")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "实时调用官方 agy usage --json 刷新（默认仅读本地缓存）")
	cmd.Flags().BoolVar(&force, "force", false, "忽略单账号 5 分钟查询冷却限制")
	return cmd
}
