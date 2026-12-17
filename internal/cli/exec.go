package cli

import (
	"errors"
	"fmt"

	"agyctl/internal/agy"
	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

func newExecCmd(app *App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "exec <alias|email> -- <command...>",
		Short: "不改全局默认账号，仅用指定账号的隔离环境运行单次命令",
		Example: `  agyctl exec pro2 -- agy usage
  agyctl exec work -- agy -p "解释这个报错"`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			acc := store.Resolve(st, args[0])
			if acc == nil {
				return fmt.Errorf("未找到账号 %q", args[0])
			}
			subArgs := args[1:]
			if subArgs[0] == "--" {
				subArgs = subArgs[1:]
			}
			if len(subArgs) == 0 {
				return errors.New("请提供要执行的命令，例如: agyctl exec pro2 -- agy usage")
			}
			return runInProfile(cmd, app, acc, subArgs)
		},
	}
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func runInProfile(cmd *cobra.Command, app *App, acc *store.Account, subArgs []string) error {
	runner, profileHome, err := prepareProfile(app, acc)
	if err != nil {
		return err
	}
	code, err := runner.ExecInteractive(cmd.Context(), profileHome, subArgs)
	if err != nil && code == 0 {
		return err
	}
	if code != 0 {
		return &ExitCodeError{Code: code}
	}
	return nil
}

func prepareProfile(app *App, acc *store.Account) (*agy.Runner, string, error) {
	if !acc.SignedIn {
		return nil, "", fmt.Errorf("账号 %s 未登录，请先运行 `agyctl login %s`", acc.Alias, acc.Alias)
	}
	runner, err := app.Runner()
	if err != nil {
		return nil, "", err
	}
	profileHome := app.Store.ProfileHome(acc.ID)
	if err := app.Profile.Ensure(profileHome); err != nil {
		return nil, "", fmt.Errorf("同步隔离目录失败: %w", err)
	}

	return runner, profileHome, nil
}
