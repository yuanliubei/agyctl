package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agyctl/internal/profile"
	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

func newLoginCmd(app *App) *cobra.Command {
	var (
		note     string
		activate bool
		noQuota  bool
	)

	cmd := &cobra.Command{
		Use:   "login [alias]",
		Short: "在独立隔离环境中通过官方 agy login --no-browser 完成终端授权登录",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias := ""
			if len(args) > 0 {
				alias = strings.TrimSpace(args[0])
			}
			return loginAccountFlow(cmd.Context(), app, loginOptions{
				Alias:    alias,
				Note:     note,
				Source:   "login",
				Activate: activate,
				NoQuota:  noQuota,
			})
		},
	}

	cmd.Flags().StringVar(&note, "note", "", "为账号添加备注说明")
	cmd.Flags().BoolVar(&activate, "activate", false, "登录完成后立即切换为默认账号")
	cmd.Flags().BoolVar(&noQuota, "no-quota", false, "登录后不自动执行首次额度查询")
	return cmd
}

type loginOptions struct {
	Alias         string
	ExpectedEmail string
	Note          string
	PlanHint      string
	Source        string
	Activate      bool
	NoQuota       bool
}

func loginAccountFlow(ctx context.Context, app *App, opts loginOptions) error {
	runner, err := app.Runner()
	if err != nil {
		return err
	}
	st, err := app.Store.Load()
	if err != nil {
		return err
	}

	// 若指定别名或邮箱已存在，则复用其独立 profile 做重新授权。
	var existing *store.Account
	if opts.Alias != "" {
		existing = store.FindByAlias(st, opts.Alias)
	}
	if existing == nil && opts.ExpectedEmail != "" {
		existing = store.FindByEmail(st, opts.ExpectedEmail)
	}

	var accountID string
	if existing != nil {
		accountID = existing.ID
	} else {
		accountID, err = store.NewAccountID()
		if err != nil {
			return err
		}
	}

	profileHome := app.Store.ProfileHome(accountID)
	if err := app.Profile.Ensure(profileHome); err != nil {
		return fmt.Errorf("初始化隔离 HOME 失败: %w", err)
	}

	fmt.Printf("正在独立隔离目录中启动官方 `agy login --no-browser`...\n")
	if opts.ExpectedEmail != "" {
		fmt.Printf("提示：请在浏览器中使用账号 %s 完成授权，并将授权码粘贴回终端。\n", opts.ExpectedEmail)
	} else {
		fmt.Println("提示：请打开下方链接在浏览器中登录，并将授权码粘贴回终端。")
	}
	fmt.Println()

	if err := runner.LoginInteractive(ctx, profileHome); err != nil {
		return fmt.Errorf("官方 agy login 执行失败: %w", err)
	}

	if _, ok := profile.FindTokenFile(profileHome); !ok {
		return fmt.Errorf("未在隔离目录检测到独立凭证文件，可能登录未完成或被写入系统钥匙串")
	}

	email, err := profile.ExtractEmail(profileHome)
	if err != nil {
		return fmt.Errorf("提取登录邮箱失败: %w", err)
	}
	if email == "" {
		email = store.NormalizeEmail(opts.ExpectedEmail)
	}

	// 检查提取出的邮箱是否已归属另一个账号，避免同邮箱重复建槽位。
	if existing == nil && email != "" {
		if dup := store.FindByEmail(st, email); dup != nil {
			_ = profile.SafeRemove(app.Store.ProfileRoot(accountID))
			return fmt.Errorf("邮箱 %s 已存在（别名: %s），如需重新授权请运行 `agyctl login %s`", email, dup.Alias, dup.Alias)
		}
	}

	finalAlias := opts.Alias
	if existing != nil && finalAlias == "" {
		finalAlias = existing.Alias
	}
	if finalAlias == "" {
		finalAlias = store.DeriveAlias(st, "", email)
	}

	acc := store.Account{
		ID:       accountID,
		Alias:    finalAlias,
		Email:    email,
		Plan:     opts.PlanHint,
		Note:     opts.Note,
		Source:   opts.Source,
		SignedIn: true,
	}
	if existing != nil {
		acc.CreatedAt = existing.CreatedAt
		acc.SwitchHistory = existing.SwitchHistory
		acc.LastQuotaAt = existing.LastQuotaAt
		acc.Quota = existing.Quota
		if acc.Note == "" {
			acc.Note = existing.Note
		}
		if acc.Plan == "" {
			acc.Plan = existing.Plan
		}
		if acc.Source == "" {
			acc.Source = existing.Source
		}
	}

	if !opts.NoQuota {
		fmt.Println("\n正在通过官方 `agy usage --json` 获取初始额度...")
		qCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		snap, plan, qErr := runner.Usage(qCtx, profileHome)
		cancel()
		if qErr != nil {
			fmt.Printf("警告：首次额度查询失败（可稍后运行 `agyctl quota %s --refresh`）：%v\n", acc.Alias, qErr)
		} else {
			now := snap.FetchedAt
			acc.Quota = snap
			acc.LastQuotaAt = &now
			if plan != "" && plan != "Unknown" {
				acc.Plan = plan
			}
		}
	}

	saved, err := store.UpsertAccount(st, acc)
	if err != nil {
		return err
	}

	shouldActivate := opts.Activate || st.ActiveAccountID == ""
	if shouldActivate {
		if _, err := store.RecordSwitch(st, saved.ID, "login", time.Now().UTC()); err != nil {
			return err
		}
	}

	if err := app.Store.Save(st); err != nil {
		return err
	}

	fmt.Printf("已保存账号: %s (%s)", saved.Alias, maskEmail(saved.Email, true))
	if saved.Plan != "" {
		fmt.Printf(" [%s]", saved.Plan)
	}
	if shouldActivate {
		fmt.Print(" — 已设为当前默认账号")
	}
	fmt.Println()
	return nil
}
