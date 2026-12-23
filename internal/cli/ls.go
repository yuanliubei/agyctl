package cli

import (
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

type lsAccountJSON struct {
	ID            string              `json:"id"`
	Alias         string              `json:"alias"`
	Email         string              `json:"email"`
	Plan          string              `json:"plan"`
	Note          string              `json:"note,omitempty"`
	Active        bool                `json:"active"`
	SignedIn      bool                `json:"signed_in"`
	Proxy         *store.ProxyBinding `json:"proxy,omitempty"`
	FiveHour      string              `json:"five_hour"`
	Weekly        string              `json:"weekly"`
	LastQuotaAt   *time.Time          `json:"last_quota_at,omitempty"`
	Last3Switches []time.Time         `json:"last_3_switches"`
}

func newLsCmd(app *App) *cobra.Command {
	var fullEmail bool

	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "列出全部账号、缓存额度、上次查额时间及最近 3 次切换时间",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			now := time.Now()
			if app.JSONOutput {
				rows := make([]lsAccountJSON, 0, len(st.Accounts))
				for i := range st.Accounts {
					acc := &st.Accounts[i]
					fiveH, weekly, isShared := acc.PrimaryBuckets()
					f5, f7 := "-", "-"
					if isShared {
						f5, f7 = "Shared", "Shared"
					} else {
						f5 = formatBucketCompact(fiveH, now)
						f7 = formatBucketCompact(weekly, now)
					}
					rows = append(rows, lsAccountJSON{
						ID:            acc.ID,
						Alias:         acc.Alias,
						Email:         acc.Email,
						Plan:          acc.Plan,
						Note:          acc.Note,
						Active:        acc.ID == st.ActiveAccountID,
						SignedIn:      acc.SignedIn,
						Proxy:         acc.Proxy,
						FiveHour:      f5,
						Weekly:        f7,
						LastQuotaAt:   acc.LastQuotaAt,
						Last3Switches: acc.LastNSwitches(3),
					})
				}
				return printJSON(rows)
			}

			if len(st.Accounts) == 0 {
				fmt.Println("暂无已管理的账号。运行 `agyctl login <别名>` 或 `agyctl import cockpit` 添加账号。")
				return nil
			}

			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, " \tALIAS\tEMAIL\tPLAN\tPROXY\t5H (RESET)\t7D (RESET)\tLAST QUOTA\tLAST 3 SWITCHES")
			for i := range st.Accounts {
				acc := &st.Accounts[i]
				mark := " "
				if acc.ID == st.ActiveAccountID {
					mark = "*"
				}
				plan := acc.Plan
				if plan == "" {
					plan = "-"
				}
				fiveH, weekly, isShared := acc.PrimaryBuckets()
				f5, f7 := "-", "-"
				if !acc.SignedIn {
					f5, f7 = "未登录", "未登录"
				} else if isShared {
					f5, f7 = "Shared", "Shared"
				} else {
					f5 = formatBucketCompact(fiveH, now)
					f7 = formatBucketCompact(weekly, now)
				}
				lastQ := formatRelativeAgo(acc.LastQuotaAt, now)
				last3 := formatLastNSwitches(acc, 3)
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					mark,
					acc.Alias,
					maskEmail(acc.Email, fullEmail),
					plan,
					formatAccountProxyShort(acc),
					f5,
					f7,
					lastQ,
					last3,
				)
			}
			return tw.Flush()
		},
	}

	cmd.Flags().BoolVar(&fullEmail, "full-email", false, "显示完整邮箱地址（默认脱敏展示）")
	return cmd
}

func newCurrentCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "current",
		Short: "显示当前激活的默认账号",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			acc := store.FindByID(st, st.ActiveAccountID)
			if app.JSONOutput {
				return printJSON(acc)
			}
			if acc == nil {
				fmt.Println("当前未激活任何账号。运行 `agyctl use` 选择账号。")
				return nil
			}
			now := time.Now()
			fiveH, weekly, isShared := acc.PrimaryBuckets()
			fmt.Printf("当前账号: %s (%s)\n", acc.Alias, acc.Email)
			fmt.Printf("套餐类型: %s\n", acc.Plan)
			fmt.Printf("代理绑定: %s\n", formatAccountProxyFull(acc))
			if isShared {
				fmt.Println("额度信息: Workspace / Shared（无 5h 限额）")
			} else {
				fmt.Printf("额度缓存: 5h %s | 7d %s (上次查询: %s)\n",
					formatBucketCompact(fiveH, now),
					formatBucketCompact(weekly, now),
					formatRelativeAgo(acc.LastQuotaAt, now),
				)
			}
			fmt.Printf("最近切换: %s\n", formatLastNSwitches(acc, 3))
			return nil
		},
	}
}
