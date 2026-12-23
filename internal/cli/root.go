package cli

import (
	"context"
	"fmt"
	"os"

	"agyctl/internal/agy"
	"agyctl/internal/bridge"
	"agyctl/internal/profile"
	"agyctl/internal/proxy"
	"agyctl/internal/store"

	"github.com/spf13/cobra"
)

const Version = "0.2.0"

// App 聚合各层依赖，供所有子命令复用。
type App struct {
	HomeDir    string
	JSONOutput bool

	Store        *store.Store
	Profile      *profile.Manager
	Bridge       *bridge.Client
	ProxyStore   *proxy.Store
	ProxyRuntime *proxy.RuntimeManager
	runner       *agy.Runner
}

// Init 初始化本地状态存储、隔离目录管理器、代理节点库与桥接客户端（不强制要求 agy 存在，确保纯本地命令立即可用）。
func (a *App) Init() error {
	if a.Store != nil {
		return nil
	}
	st, err := store.Open(a.HomeDir)
	if err != nil {
		return err
	}
	pm, err := profile.NewManager()
	if err != nil {
		return err
	}
	a.Store = st
	a.Profile = pm
	a.Bridge = bridge.NewClient(st.SocketPath())
	a.ProxyStore = proxy.NewStore(st.ProxiesPath())
	a.ProxyRuntime = proxy.NewRuntimeManager(st.RuntimeDir())
	return nil
}

// ResolveAccountProxy 校验并确保指定账号绑定的代理处于就绪状态（Fail-Closed）。
func (a *App) ResolveAccountProxy(ctx context.Context, st *store.State, acc *store.Account) (*store.ActiveProxy, error) {
	if acc == nil || acc.Proxy == nil || acc.Proxy.EffectiveMode() == store.ProxyModeInherit {
		return nil, nil
	}
	if acc.Proxy.EffectiveMode() == store.ProxyModeDirect {
		return &store.ActiveProxy{Mode: store.ProxyModeDirect}, nil
	}
	cat, err := a.ProxyStore.Load()
	if err != nil {
		return nil, fmt.Errorf("读取代理节点库失败: %w", err)
	}
	return a.ProxyRuntime.EnsureAccountProxyReady(ctx, st, cat, acc)
}

// Runner 延迟初始化官方 agy 调用器。
func (a *App) Runner() (*agy.Runner, error) {
	if a.runner != nil {
		return a.runner, nil
	}
	if err := a.Init(); err != nil {
		return nil, err
	}
	r, err := agy.NewRunner(a.Store.RootDir)
	if err != nil {
		return nil, err
	}
	a.runner = r
	return r, nil
}

// NewRootCmd 构建 agyctl 根命令及全部子命令。
func NewRootCmd() *cobra.Command {
	app := &App{}

	root := &cobra.Command{
		Use:     "agyctl",
		Short:   "轻量化、低风控的 Antigravity (agy) 多账号命令行管理工具",
		Version: Version,
		Long: `agyctl 是一个纯本地按需执行的 Antigravity (agy) 多账号管理工具：
- 100% 走官方未修改的 agy 二进制（登录、查额、登出），绝不逆向私有接口
- 零后台常驻进程、零定时轮询、零自动保活/自动疯切
- 每个账号独立隔离 HOME，并通过极简 Paseo 桥接插件实现空闲会话原地热重载`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			return app.Init()
		},
	}

	root.PersistentFlags().StringVar(&app.HomeDir, "home", "", "agyctl 配置根目录（默认 ~/.config/agyctl，也可用 AGYCTL_HOME）")
	root.PersistentFlags().BoolVar(&app.JSONOutput, "json", false, "以 JSON 格式输出结果")

	root.AddCommand(
		newLsCmd(app),
		newCurrentCmd(app),
		newLoginCmd(app),
		newImportCmd(app),
		newUseCmd(app),
		newOpenCmd(app),
		newUsageCmd(app),
		newBestCmd(app),
		newQuotaCmd(app),
		newRefreshCmd(app),
		newExecCmd(app),
		newProxyCmd(app),
		newShimCmd(app),
		newShimExecCmd(app),
		newRmCmd(app),
		newDoctorCmd(app),
		newPromptCmd(app),
		newStatsCmd(app),
	)

	return root
}

// Execute 运行 CLI 入口并返回进程退出码。
func Execute() int {
	cmd := NewRootCmd()
	if err := cmd.Execute(); err != nil {
		var exitErr *ExitCodeError
		if asExitErr(err, &exitErr) {
			if exitErr.Msg != "" {
				fmt.Fprintln(os.Stderr, exitErr.Msg)
			}
			return exitErr.Code
		}
		fmt.Fprintf(os.Stderr, "错误: %v\n", err)
		return 1
	}
	return 0
}

// ExitCodeError 用于透传 `agyctl exec` 子命令的退出码。
type ExitCodeError struct {
	Code int
	Msg  string
}

func (e *ExitCodeError) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

func asExitErr(err error, target **ExitCodeError) bool {
	if e, ok := err.(*ExitCodeError); ok {
		*target = e
		return true
	}
	return false
}
