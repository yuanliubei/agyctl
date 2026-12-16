package cli

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"agyctl/internal/cockpit"
	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

func newImportCmd(app *App) *cobra.Command {
	importCmd := &cobra.Command{
		Use:   "import",
		Short: "从外部工具安全导入账号清单",
	}

	var (
		dbPath      string
		filterEmail string
		customAlias string
		dryRun      bool
		noQuota     bool
	)

	cockpitCmd := &cobra.Command{
		Use:   "cockpit",
		Short: "安全模式导入 Cockpit Tool 账号（仅读名单，逐个或按 --email 走官方 agy login --no-browser）",
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Println("安全模式说明：仅只读提取 Cockpit 账号邮箱与备注，绝不解密或搬运任何 OAuth Token。")
			entries, err := cockpit.ReadAccountList(dbPath)
			if err != nil {
				return err
			}
			if len(entries) == 0 {
				fmt.Println("Cockpit 索引库中未发现 Antigravity 账号记录。")
				return nil
			}

			if target := store.NormalizeEmail(filterEmail); target != "" {
				var matched []cockpit.Entry
				for _, e := range entries {
					if store.NormalizeEmail(e.Email) == target {
						matched = append(matched, e)
					}
				}
				if len(matched) == 0 {
					return fmt.Errorf("Cockpit 索引库中未找到邮箱 %s", target)
				}
				entries = matched
			}

			st, err := app.Store.Load()
			if err != nil {
				return err
			}

			var pending []cockpit.Entry
			skipped := 0
			for _, e := range entries {
				if store.FindByEmail(st, e.Email) != nil {
					skipped++
					continue
				}
				pending = append(pending, e)
			}

			fmt.Printf("共发现 %d 个 Cockpit 账号（已存在 %d 个，待授权导入 %d 个）：\n", len(entries), skipped, len(pending))
			for i, e := range pending {
				plan := e.PlanType
				if plan == "" {
					plan = "-"
				}
				note := e.Name
				if note != "" {
					note = " · " + note
				}
				fmt.Printf("  %d. %s [%s]%s\n", i+1, e.Email, plan, note)
			}
			if len(pending) == 0 {
				fmt.Println("目标 Cockpit 账号均已在 agyctl 中，无需重复导入。")
				return nil
			}
			if dryRun {
				fmt.Println("\n--dry-run 模式结束，未执行登录。")
				return nil
			}

			// 指定了单个 --email 时，直接进入官方授权，省去二次交互回车。
			if store.NormalizeEmail(filterEmail) != "" && len(pending) == 1 {
				e := pending[0]
				alias := store.NormalizeAlias(customAlias)
				if alias == "" {
					alias = store.DeriveAlias(st, "", e.Email)
				}
				return loginAccountFlow(cmd.Context(), app, loginOptions{
					Alias:         alias,
					ExpectedEmail: e.Email,
					Note:          e.Name,
					PlanHint:      e.PlanType,
					Source:        "cockpit-import",
					Activate:      false,
					NoQuota:       noQuota,
				})
			}

			reader := bufio.NewReader(os.Stdin)
			imported := 0
			for i, e := range pending {
				// 每次循环重新加载状态，确保派生别名不冲突。
				st, err = app.Store.Load()
				if err != nil {
					return err
				}
				defaultAlias := store.DeriveAlias(st, "", e.Email)
				fmt.Printf("\n[%d/%d] 准备授权: %s（默认别名: %s）\n", i+1, len(pending), e.Email, defaultAlias)
				fmt.Printf("按 Enter 开始授权，输入 s 跳过，输入 q 退出（也可直接输入自定义别名）: ")
				line, _ := reader.ReadString('\n')
				choice := strings.TrimSpace(line)
				switch strings.ToLower(choice) {
				case "q", "quit":
					fmt.Printf("已中止导入，本次共成功导入 %d 个账号。随时可再次运行 `agyctl import cockpit` 断点继续。\n", imported)
					return nil
				case "s", "skip":
					fmt.Printf("已跳过 %s。\n", e.Email)
					continue
				}
				alias := defaultAlias
				if choice != "" {
					alias = choice
				}
				err = loginAccountFlow(cmd.Context(), app, loginOptions{
					Alias:         alias,
					ExpectedEmail: e.Email,
					Note:          e.Name,
					PlanHint:      e.PlanType,
					Source:        "cockpit-import",
					Activate:      false,
					NoQuota:       noQuota,
				})
				if err != nil {
					fmt.Printf("导入 %s 失败: %v\n", e.Email, err)
					cont, _ := confirmPrompt("是否继续导入下一个账号？", true)
					if !cont {
						break
					}
					continue
				}
				imported++
			}
			fmt.Printf("\n导入完成：本次成功授权 %d 个账号。\n", imported)
			return nil
		},
	}

	cockpitCmd.Flags().StringVar(&dbPath, "db", "", "指定 Cockpit antigravity_accounts.sqlite 路径（默认 ~/.antigravity_cockpit/antigravity_accounts.sqlite）")
	cockpitCmd.Flags().StringVar(&filterEmail, "email", "", "仅导入指定的 Cockpit 账号邮箱（直接进入官方 OAuth 授权）")
	cockpitCmd.Flags().StringVar(&customAlias, "alias", "", "配合 --email 指定自定义别名（默认取邮箱前缀）")
	cockpitCmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览可导入的账号清单，不执行登录")
	cockpitCmd.Flags().BoolVar(&noQuota, "no-quota", false, "导入授权后不立即查额度")

	importCmd.AddCommand(cockpitCmd)
	return importCmd
}
