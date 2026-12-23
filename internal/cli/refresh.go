package cli

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

const (
	refreshJitterMinMs      = 3000
	refreshJitterRangeMs    = 4000 // 3.0s ~ 7.0s 随机串行间隔
	circuitBreakerThreshold = 2    // 连续出现 2 次限流/权限/服务错误即自动熔断
)

type refreshItemResult struct {
	Alias       string               `json:"alias"`
	Email       string               `json:"email"`
	Plan        string               `json:"plan"`
	Active      bool                 `json:"active"`
	Status      string               `json:"status"` // "refreshed" | "cached" | "skipped" | "error" | "aborted"
	Note        string               `json:"note,omitempty"`
	LastQuotaAt *time.Time           `json:"last_quota_at,omitempty"`
	Quota       *store.QuotaSnapshot `json:"quota,omitempty"`
}

func newRefreshCmd(app *App) *cobra.Command {
	var (
		all    bool
		force  bool
		dryRun bool
	)

	cmd := &cobra.Command{
		Use:   "refresh [alias|email...]",
		Short: "安全刷新指定或全部账号的额度（严格串行、随机退避、单号冷却、异常自动熔断）",
		Example: `  agyctl refresh                  # 仅刷新当前默认账号（默认最小范围）
  agyctl refresh pro1             # 刷新指定单个账号
  agyctl refresh pro1 pro2        # 串行刷新多个指定账号
  agyctl refresh --all            # 串行安全刷新全部已登录账号
  agyctl refresh --all --dry-run  # 预览哪些账号会刷新、哪些命中冷却缓存`,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			if len(st.Accounts) == 0 {
				return errors.New("暂无账号，请先运行 `agyctl login` 或 `agyctl import cockpit`")
			}

			targets, err := resolveRefreshTargets(st, args, all)
			if err != nil {
				return err
			}

			// 全量刷新时随机打乱顺序，避免固定机械扫描特征。
			if all && len(targets) > 1 {
				rand.Shuffle(len(targets), func(i, j int) {
					targets[i], targets[j] = targets[j], targets[i]
				})
			}

			results, err := executeSafeRefresh(cmd.Context(), app, st, targets, refreshOptions{
				Force:  force,
				DryRun: dryRun,
				Quiet:  app.JSONOutput,
			})
			if err != nil {
				return err
			}

			if app.JSONOutput {
				return printJSON(results)
			}
			return renderRefreshSummary(results)
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, "安全串行刷新全部已登录账号")
	cmd.Flags().BoolVar(&force, "force", false, "忽略单账号冷却期（默认 5 分钟内查过的账号直接复用缓存）")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览本次将刷新与跳过哪些账号，不发任何请求")
	return cmd
}

func resolveRefreshTargets(st *store.State, args []string, all bool) ([]*store.Account, error) {
	if all && len(args) > 0 {
		return nil, errors.New("不能同时指定账号参数和 --all")
	}
	if all {
		out := make([]*store.Account, 0, len(st.Accounts))
		for i := range st.Accounts {
			out = append(out, &st.Accounts[i])
		}
		return out, nil
	}
	if len(args) > 0 {
		seen := make(map[string]struct{}, len(args))
		out := make([]*store.Account, 0, len(args))
		for _, q := range args {
			acc := store.Resolve(st, q)
			if acc == nil {
				return nil, fmt.Errorf("未找到账号 %q（运行 `agyctl ls` 查看全部账号）", q)
			}
			if _, dup := seen[acc.ID]; dup {
				continue
			}
			seen[acc.ID] = struct{}{}
			out = append(out, acc)
		}
		return out, nil
	}
	// 无参数且未指定 --all：安全默认仅刷新当前激活账号。
	active := store.FindByID(st, st.ActiveAccountID)
	if active == nil {
		return nil, errors.New("当前未激活默认账号；请指定账号别名，或显式使用 `agyctl refresh --all`")
	}
	return []*store.Account{active}, nil
}

type refreshOptions struct {
	Force  bool
	DryRun bool
	Quiet  bool
}

// executeSafeRefresh 按低风控策略执行额度刷新：
// 1) 100% 调用官方 `agy usage --json`；
// 2) 单账号冷却期保护（默认 5 分钟）；
// 3) 多账号严格串行 + 3~7s 随机退避；
// 4) 连续出现 2 次疑似限流/权限错误自动熔断，立即停止后续查询；
// 5) 每成功刷新一个账号立即原子落盘，避免中途取消丢数据。
func executeSafeRefresh(ctx context.Context, app *App, st *store.State, targets []*store.Account, opts refreshOptions) ([]refreshItemResult, error) {
	cooldown := time.Duration(st.Settings.QuotaCooldownMinutes) * time.Minute
	results := make([]refreshItemResult, 0, len(targets))

	if opts.DryRun {
		now := time.Now()
		for _, acc := range targets {
			item := baseRefreshItem(acc, st.ActiveAccountID)
			if !acc.SignedIn {
				item.Status = "skipped"
				item.Note = "未登录"
			} else if !opts.Force && acc.LastQuotaAt != nil && now.Sub(*acc.LastQuotaAt) < cooldown {
				remain := cooldown - now.Sub(*acc.LastQuotaAt)
				item.Status = "cached"
				item.Note = fmt.Sprintf("冷却期内（剩余 %ds）", int(remain.Seconds()))
			} else {
				item.Status = "pending"
				item.Note = "将调用官方 agy usage --json"
			}
			results = append(results, item)
		}
		return results, nil
	}

	runner, err := app.Runner()
	if err != nil {
		return nil, err
	}

	queriedCount := 0
	consecutiveRiskErrors := 0
	circuitOpen := false

	for idx, acc := range targets {
		item := baseRefreshItem(acc, st.ActiveAccountID)

		if circuitOpen {
			item.Status = "aborted"
			item.Note = "触发风控/错误熔断，已自动中止剩余查询"
			results = append(results, item)
			continue
		}

		if !acc.SignedIn {
			item.Status = "skipped"
			item.Note = "账号未登录"
			results = append(results, item)
			continue
		}

		if !opts.Force && acc.LastQuotaAt != nil && time.Since(*acc.LastQuotaAt) < cooldown {
			remain := cooldown - time.Since(*acc.LastQuotaAt)
			item.Status = "cached"
			item.Note = fmt.Sprintf("冷却命中（剩余 %ds，加 --force 强制刷新）", int(remain.Seconds()))
			if !opts.Quiet {
				fmt.Fprintf(os.Stderr, "[%s] 命中 %d 分钟冷却缓存（跳过请求）\n", acc.Alias, st.Settings.QuotaCooldownMinutes)
			}
			results = append(results, item)
			continue
		}

		// 多账号严格串行 + 3~7s 随机退避间隔。
		if queriedCount > 0 {
			jitter := time.Duration(refreshJitterMinMs+rand.IntN(refreshJitterRangeMs)) * time.Millisecond
			if !opts.Quiet {
				fmt.Fprintf(os.Stderr, "安全串行退避 %.1fs 后查询下一个账号 (%d/%d)...\n", jitter.Seconds(), idx+1, len(targets))
			}
			select {
			case <-ctx.Done():
				return results, ctx.Err()
			case <-time.After(jitter):
			}
		}

		profileHome := app.Store.ProfileHome(acc.ID)
		if err := app.Profile.Ensure(profileHome); err != nil {
			item.Status = "error"
			item.Note = fmt.Sprintf("同步隔离目录失败: %v", err)
			results = append(results, item)
			continue
		}

		activeProxy, pErr := app.ResolveAccountProxy(ctx, st, acc)
		if pErr != nil {
			item.Status = "error"
			item.Note = pErr.Error()
			results = append(results, item)
			continue
		}

		if !opts.Quiet {
			fmt.Fprintf(os.Stderr, "[%d/%d] 正在通过官方 `agy usage --json` 刷新 %s...\n", idx+1, len(targets), acc.Alias)
		}

		qCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		snap, plan, _, qErr := runner.UsageWithJSONAndProxy(qCtx, profileHome, activeProxy)
		cancel()
		queriedCount++

		if qErr != nil {
			item.Status = "error"
			item.Note = qErr.Error()
			results = append(results, item)
			if isRiskOrRateLimitError(qErr.Error()) {
				circuitOpen = true
				if !opts.Quiet {
					fmt.Fprintf(os.Stderr, "风控保护：检测到限流或权限异常（%s），已立即熔断停止后续账号刷新。\n", acc.Alias)
				}
			} else {
				consecutiveRiskErrors++
				if consecutiveRiskErrors >= circuitBreakerThreshold {
					circuitOpen = true
					if !opts.Quiet {
						fmt.Fprintf(os.Stderr, "风控保护：连续 %d 次刷新失败，已自动熔断停止后续账号请求。\n", consecutiveRiskErrors)
					}
				}
			}
			continue
		}

		consecutiveRiskErrors = 0
		saved, saveErr := saveQuota(app.Store, acc.ID, snap, plan)
		if saveErr != nil {
			item.Status = "error"
			item.Note = fmt.Sprintf("已获取但保存状态失败: %v", saveErr)
			results = append(results, item)
			continue
		}

		item.Plan = saved.Plan
		item.LastQuotaAt = saved.LastQuotaAt
		item.Quota = saved.Quota
		item.Status = "refreshed"
		item.Note = "已更新"
		results = append(results, item)
	}

	return results, nil
}

func baseRefreshItem(acc *store.Account, activeID string) refreshItemResult {
	return refreshItemResult{
		Alias:       acc.Alias,
		Email:       acc.Email,
		Plan:        acc.Plan,
		Active:      acc.ID == activeID,
		LastQuotaAt: acc.LastQuotaAt,
		Quota:       acc.Quota,
	}
}

// isRiskOrRateLimitError 识别疑似限流、封禁或鉴权拒绝错误关键词。
func isRiskOrRateLimitError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, kw := range []string{
		"429",
		"403",
		"permission_denied",
		"resource_exhausted",
		"rate limit",
		"too many requests",
		"suspended",
		"forbidden",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func renderRefreshSummary(results []refreshItemResult) error {
	now := time.Now()
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, " \tALIAS\tSTATUS\t5H (RESET)\t7D (RESET)\tLAST QUOTA\tNOTE")
	for _, r := range results {
		mark := " "
		if r.Active {
			mark = "*"
		}
		acc := &store.Account{Quota: r.Quota}
		fiveH, weekly, isShared := acc.PrimaryBuckets()
		f5, f7 := "-", "-"
		if isShared {
			f5, f7 = "Shared", "Shared"
		} else {
			f5 = formatBucketCompact(fiveH, now)
			f7 = formatBucketCompact(weekly, now)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			mark,
			r.Alias,
			r.Status,
			f5,
			f7,
			formatRelativeAgo(r.LastQuotaAt, now),
			r.Note,
		)
	}
	return tw.Flush()
}

// 查询期间可能发生切号，落盘前按原账号 ID 合并到最新状态。
func saveQuota(db *store.Store, id string, snap *store.QuotaSnapshot, plan string) (*store.Account, error) {
	st, err := db.Load()
	if err != nil {
		return nil, err
	}
	acc := store.FindByID(st, id)
	if acc == nil || !acc.SignedIn {
		return nil, errors.New("查询账号已删除或退出登录")
	}
	if acc.LastQuotaAt != nil && acc.LastQuotaAt.After(snap.FetchedAt) {
		return acc, nil
	}
	acc.Quota = snap
	acc.LastQuotaAt = &snap.FetchedAt
	acc.UpdatedAt = snap.FetchedAt
	if acc.Plan == "" && plan != "" && plan != "Unknown" {
		acc.Plan = plan
	}
	return acc, db.Save(st)
}
