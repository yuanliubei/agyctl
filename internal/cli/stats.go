package cli

import (
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"agyctl/internal/stats"

	"github.com/spf13/cobra"
)

func newStatsCmd(app *App) *cobra.Command {
	var (
		days    int
		account string
		dbPath  string
	)

	cmd := &cobra.Command{
		Use:   "stats",
		Short: "只读汇总本地对话库用量统计（按账号与日期统计对话数与步数，零外网请求）",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			report, err := stats.Collect(dbPath, st, days, account, time.Now())
			if err != nil {
				return err
			}
			if app.JSONOutput {
				return printJSON(report)
			}

			fmt.Printf("本地只读用量汇总（近 %d 天 · 数据源: %s）\n", report.Days, report.DBPath)
			fmt.Printf("总计: %d 个主对话 · %d 步\n\n", report.TotalConversations, report.TotalSteps)

			if len(report.ByAccount) == 0 {
				fmt.Println("该时间窗口内无对话记录。")
				return nil
			}

			fmt.Println("按账号归属（基于 agyctl 切号时间线推断）：")
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "  ACCOUNT\tCONVERSATIONS\tSTEPS\tLAST ACTIVITY")
			for _, a := range report.ByAccount {
				fmt.Fprintf(tw, "  %s\t%d\t%d\t%s\n",
					a.Account,
					a.Conversations,
					a.Steps,
					a.LastActivity.Local().Format("2006-01-02 15:04"),
				)
			}
			_ = tw.Flush()

			fmt.Println("\n按日期分布：")
			tw2 := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw2, "  DATE\tCONVERSATIONS\tSTEPS")
			for _, d := range report.ByDay {
				fmt.Fprintf(tw2, "  %s\t%d\t%d\n", d.Date, d.Conversations, d.Steps)
			}
			return tw2.Flush()
		},
	}

	cmd.Flags().IntVar(&days, "days", 7, "统计最近 N 天（默认 7 天）")
	cmd.Flags().StringVar(&account, "account", "", "仅筛选指定账号别名")
	cmd.Flags().StringVar(&dbPath, "db", "", "指定 conversation_summaries.db 路径（默认 ~/.gemini/antigravity-cli/conversation_summaries.db）")
	return cmd
}
