package cli

import (
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

func newBestCmd(app *App) *cobra.Command {
	var strategyFlag string

	cmd := &cobra.Command{
		Use:   "best",
		Short: "基于本地缓存额度排序推荐最优账号（默认优先最快周重置的账号，零网络请求）",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			strat, err := store.ParseBestStrategy(strategyFlag, st.Settings.BestStrategy)
			if err != nil {
				return err
			}
			now := time.Now()
			ranked := store.RankBestAccountsWithStrategy(st, strat, now)
			if app.JSONOutput {
				return printJSON(ranked)
			}
			if len(ranked) == 0 {
				fmt.Println("暂无已登录账号可供推荐。")
				return nil
			}
			fmt.Printf("选号策略: %s（可用 --strategy reset|reset-5h|most|weekly 切换）\n\n", strat)
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "RANK\tALIAS\tEMAIL\t5H\t7D\tLAST QUOTA\tREASON")
			for i, c := range ranked {
				mark := fmt.Sprintf("#%d", i+1)
				if c.IsActive {
					mark += "*"
				}
				f5, f7 := "-", "-"
				fiveH, weekly, isShared := c.Account.PrimaryBuckets()
				if isShared {
					f5, f7 = "Shared", "Shared"
				} else {
					f5 = formatBucketCompact(fiveH, now)
					f7 = formatBucketCompact(weekly, now)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					mark,
					c.Account.Alias,
					maskEmail(c.Account.Email, false),
					f5,
					f7,
					formatRelativeAgo(c.Account.LastQuotaAt, now),
					c.Reason,
				)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			hint := "agyctl use --best"
			if strategyFlag != "" {
				hint += " --strategy " + string(strat)
			}
			fmt.Printf("\n推荐切换: %s（运行 `%s` 确认并切换）\n", ranked[0].Account.Alias, hint)
			return nil
		},
	}

	cmd.Flags().StringVarP(&strategyFlag, "strategy", "s", "", "选号策略: reset（默认，最快周重置优先）| reset-5h（最快5h重置）| most（最充裕）| weekly（每周余量拉平）")
	return cmd
}
