package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newPromptCmd(app *App) *cobra.Command {
	var format string

	cmd := &cobra.Command{
		Use:   "prompt",
		Short: "输出极简状态栏字符串，适配 zsh / Starship / tmux（纯读本地 active.json，零网络、毫秒级）",
		RunE: func(cmd *cobra.Command, args []string) error {
			ptr, err := app.Store.ReadActivePointer()
			if err != nil {
				return nil
			}
			if app.JSONOutput || format == "json" {
				return printJSON(ptr)
			}
			if ptr == nil || ptr.Alias == "" {
				return nil
			}

			quotaPart := ""
			switch {
			case ptr.IsShared:
				quotaPart = " shared"
			case ptr.FiveHourPct != nil && ptr.WeeklyPct != nil:
				quotaPart = fmt.Sprintf(" %d%%/%d%%", *ptr.FiveHourPct, *ptr.WeeklyPct)
			case ptr.FiveHourPct != nil:
				quotaPart = fmt.Sprintf(" %d%%", *ptr.FiveHourPct)
			case ptr.WeeklyPct != nil:
				quotaPart = fmt.Sprintf(" -/%d%%", *ptr.WeeklyPct)
			}

			switch format {
			case "compact":
				fmt.Printf("%s%s\n", ptr.Alias, quotaPart)
			default:
				fmt.Printf("agy:%s%s\n", ptr.Alias, quotaPart)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&format, "format", "default", "输出格式: default (agy:alias 88%/26%) | compact | json")
	return cmd
}
