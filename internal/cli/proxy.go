package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"agyctl/internal/proxy"
	"agyctl/internal/store"
	"agyctl/internal/tui"

	"github.com/spf13/cobra"
)

func newProxyCmd(app *App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "proxy",
		Short: "管理账号专属固定代理节点（自动扫描 Clash Verge / v2rayN，支持每号独立固定端口）",
		Long: `为不同 Antigravity 账号绑定固定代理节点，互不串 IP：
- agyctl proxy import       自动扫描本机 Clash Verge 与 v2rayN 节点（无需手填路径），也支持剪贴板/订阅链接
- agyctl proxy bind         交互式将节点绑定到指定账号（分配固定本地端口并自动就绪）
- agyctl proxy ls / status  查看节点库、账号绑定和固定端口监听状态
- agyctl proxy up / down    启停本地多端口代理转发内核（纯被动转发，零定时测速）`,
	}

	cmd.AddCommand(
		newProxyImportCmd(app),
		newProxyAddCmd(app),
		newProxyLsCmd(app),
		newProxyRmCmd(app),
		newProxyBindCmd(app),
		newProxyUnbindCmd(app),
		newProxyUpCmd(app),
		newProxyDownCmd(app),
		newProxyStatusCmd(app),
		newProxyTestCmd(app),
		newProxyNoProxyCmd(app),
	)
	return cmd
}

func newProxyImportCmd(app *App) *cobra.Command {
	var (
		clipboard bool
		fromURL   string
		fromFile  string
		filterKW  string
		importAll bool
		dryRun    bool
	)

	cmd := &cobra.Command{
		Use:   "import [clash|v2ray]",
		Short: "自动扫描本机 Clash Verge 与 v2rayN 导入节点（默认无需路径，交互勾选）",
		Example: `  agyctl proxy import                  # 自动扫描本机 Clash Verge + v2rayN，交互勾选节点
  agyctl proxy import clash            # 仅自动扫描本机 Clash 系列客户端
  agyctl proxy import v2ray            # 仅自动扫描本机 v2rayN
  agyctl proxy import --clipboard      # 直接导入剪贴板里复制的节点链接或 Clash YAML
  agyctl proxy import --url https://... # 单次拉取订阅链接并交互勾选`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sourceFilter := "all"
			if len(args) == 1 {
				switch strings.ToLower(strings.TrimSpace(args[0])) {
				case "clash", "clash-verge", "mihomo":
					sourceFilter = "clash"
				case "v2ray", "v2rayn", "xray":
					sourceFilter = "v2ray"
				default:
					return fmt.Errorf("不支持的来源 %q（可选 clash 或 v2ray，留空则同时自动扫描）", args[0])
				}
			}

			var candidates []proxy.Node
			var discoveredSources []proxy.DiscoveredSource
			var warnings []string

			switch {
			case clipboard:
				text, err := proxy.ReadClipboard()
				if err != nil {
					return err
				}
				nodes, err := proxy.ParseAnyContent([]byte(text), "clipboard", "剪贴板")
				if err != nil {
					return fmt.Errorf("剪贴板中未解析出有效节点: %w", err)
				}
				candidates = nodes
			case strings.TrimSpace(fromURL) != "":
				fmt.Fprintln(cmd.ErrOrStderr(), "正在拉取订阅链接...")
				nodes, err := proxy.FetchSubscriptionURL(cmd.Context(), fromURL)
				if err != nil {
					return err
				}
				candidates = nodes
			case strings.TrimSpace(fromFile) != "":
				raw, err := os.ReadFile(fromFile)
				if err != nil {
					return err
				}
				nodes, err := proxy.ParseAnyContent(raw, "file", fromFile)
				if err != nil {
					return err
				}
				candidates = nodes
			default:
				scanRes, err := proxy.AutoScan("", sourceFilter)
				if err != nil {
					return err
				}
				discoveredSources = scanRes.Sources
				candidates = scanRes.Nodes
				warnings = scanRes.Warnings
			}

			if kw := strings.ToLower(strings.TrimSpace(filterKW)); kw != "" {
				filtered := make([]proxy.Node, 0, len(candidates))
				for _, n := range candidates {
					if strings.Contains(strings.ToLower(n.Name), kw) ||
						strings.Contains(strings.ToLower(n.Protocol), kw) ||
						strings.Contains(strings.ToLower(n.SourceDetail), kw) {
						filtered = append(filtered, n)
					}
				}
				candidates = filtered
			}

			if len(candidates) == 0 {
				for _, w := range warnings {
					fmt.Fprintf(cmd.ErrOrStderr(), "提示：%s\n", w)
				}
				return errors.New("未扫描到可用节点。请确认 Clash Verge / v2rayN 已配置节点，或使用 `--clipboard` 从剪贴板导入")
			}

			if dryRun {
				if app.JSONOutput {
					return printJSON(map[string]any{
						"sources":  discoveredSources,
						"count":    len(candidates),
						"nodes":    sanitizeNodesForDisplay(candidates),
						"warnings": warnings,
					})
				}
				if len(discoveredSources) > 0 {
					fmt.Printf("自动发现 %d 个本地配置源：\n", len(discoveredSources))
					for _, s := range discoveredSources {
						mark := ""
						if s.Active {
							mark = " [当前活跃]"
						}
						fmt.Printf("  - %s%s\n", s.Label, mark)
					}
					fmt.Println()
				}
				tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "NODE\tPROTO\tSOURCE\tENDPOINT")
				for _, n := range candidates {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", n.Name, n.Protocol, n.SourceDetail, n.MaskEndpoint())
				}
				return tw.Flush()
			}

			var chosen []proxy.Node
			if importAll {
				chosen = candidates
			} else {
				title := fmt.Sprintf("导入代理节点（共扫描到 %d 个）", len(candidates))
				if len(discoveredSources) > 0 {
					labels := make([]string, 0, len(discoveredSources))
					for _, s := range discoveredSources {
						labels = append(labels, s.Label)
					}
					if len(labels) > 3 {
						labels = append(labels[:3], fmt.Sprintf("等 %d 个来源", len(discoveredSources)))
					}
					title = fmt.Sprintf("导入代理节点 — 来源: %s", strings.Join(labels, " / "))
				}
				var err error
				chosen, err = tui.SelectProxyNodesMulti(title, candidates)
				if err != nil {
					return err
				}
				if len(chosen) == 0 {
					fmt.Println("已取消导入。")
					return nil
				}
			}

			cat, err := app.ProxyStore.Load()
			if err != nil {
				return err
			}
			now := time.Now().UTC()
			added, updated := 0, 0
			savedNodes := make([]proxy.Node, 0, len(chosen))
			for _, n := range chosen {
				saved, isNew, err := proxy.UpsertNode(cat, n, now)
				if err != nil {
					return err
				}
				if isNew {
					added++
				} else {
					updated++
				}
				savedNodes = append(savedNodes, *saved)
			}
			if err := app.ProxyStore.Save(cat); err != nil {
				return err
			}

			if app.JSONOutput {
				return printJSON(map[string]any{
					"added":   added,
					"updated": updated,
					"nodes":   sanitizeNodesForDisplay(savedNodes),
				})
			}
			fmt.Printf("导入完成：新增 %d 个，更新 %d 个节点（节点库共 %d 个）。\n", added, updated, len(cat.Nodes))
			fmt.Println("下一步：运行 `agyctl proxy bind` 将节点绑定到指定账号。")
			return nil
		},
	}

	cmd.Flags().BoolVar(&clipboard, "clipboard", false, "直接从系统剪贴板导入节点链接或 Clash YAML")
	cmd.Flags().StringVar(&fromURL, "url", "", "显式单次拉取订阅链接（不后台自动更新）")
	cmd.Flags().StringVar(&fromFile, "file", "", "可选：从指定本地 YAML / JSON / 链接文件导入")
	cmd.Flags().StringVar(&filterKW, "filter", "", "按名称/协议/来源关键词过滤节点")
	cmd.Flags().BoolVar(&importAll, "all", false, "跳过交互勾选，直接导入全部匹配节点")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅预览自动扫描到的节点，不写入节点库")
	return cmd
}

func newProxyAddCmd(app *App) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "add <uri> [name]",
		Short:   "直接添加单条节点分享链接或 HTTP/SOCKS5 静态代理地址",
		Example: "  agyctl proxy add 'vless://...' us-stable\n  agyctl proxy add http://127.0.0.1:7897 local-clash",
		Args:    cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			node, ok := proxy.ParseShareURI(args[0], "manual", "手动添加")
			if !ok {
				return errors.New("无法解析该代理地址，请确认是有效的 vless/vmess/trojan/ss/hy2/tuic/http/socks5 链接")
			}
			if len(args) == 2 && strings.TrimSpace(args[1]) != "" {
				node.Name = strings.TrimSpace(args[1])
			}
			cat, err := app.ProxyStore.Load()
			if err != nil {
				return err
			}
			saved, isNew, err := proxy.UpsertNode(cat, node, time.Now().UTC())
			if err != nil {
				return err
			}
			if err := app.ProxyStore.Save(cat); err != nil {
				return err
			}
			if app.JSONOutput {
				return printJSON(sanitizeNodesForDisplay([]proxy.Node{*saved})[0])
			}
			verb := "已新增"
			if !isNew {
				verb = "已更新"
			}
			fmt.Printf("%s节点：%s [%s] (%s)\n", verb, saved.Name, saved.Protocol, saved.MaskEndpoint())
			return nil
		},
	}
	return cmd
}

func newProxyLsCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "列出节点库中的代理节点及其绑定的账号和本地固定端口",
		RunE: func(cmd *cobra.Command, args []string) error {
			cat, err := app.ProxyStore.Load()
			if err != nil {
				return err
			}
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			boundByNode := make(map[string][]string)
			for _, acc := range st.Accounts {
				if acc.Proxy != nil && acc.Proxy.EffectiveMode() == store.ProxyModeNode && acc.Proxy.NodeID != "" {
					label := acc.Alias
					if acc.Proxy.LocalPort > 0 {
						label = fmt.Sprintf("%s(:%d)", acc.Alias, acc.Proxy.LocalPort)
					}
					boundByNode[acc.Proxy.NodeID] = append(boundByNode[acc.Proxy.NodeID], label)
				}
			}

			if app.JSONOutput {
				rows := make([]map[string]any, 0, len(cat.Nodes))
				for _, n := range cat.Nodes {
					rows = append(rows, map[string]any{
						"id":             n.ID,
						"name":           n.Name,
						"protocol":       n.Protocol,
						"endpoint":       n.MaskEndpoint(),
						"source":         n.Source,
						"source_detail":  n.SourceDetail,
						"passthrough":    n.Passthrough != "",
						"bound_accounts": boundByNode[n.ID],
					})
				}
				return printJSON(rows)
			}

			if len(cat.Nodes) == 0 {
				fmt.Println("节点库为空。运行 `agyctl proxy import` 自动扫描本机 Clash Verge / v2rayN 节点。")
				return nil
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tPROTO\tENDPOINT\tSOURCE\tBOUND ACCOUNTS")
			for _, n := range cat.Nodes {
				bound := "-"
				if list := boundByNode[n.ID]; len(list) > 0 {
					bound = strings.Join(list, ", ")
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", n.Name, n.Protocol, n.MaskEndpoint(), n.SourceDetail, bound)
			}
			return tw.Flush()
		},
	}
}

func newProxyRmCmd(app *App) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:     "rm <node-name|id>",
		Aliases: []string{"remove", "delete"},
		Short:   "从节点库移除指定节点（若仍有账号绑定需加 --force）",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cat, err := app.ProxyStore.Load()
			if err != nil {
				return err
			}
			node := proxy.Resolve(cat, args[0])
			if node == nil {
				return fmt.Errorf("未找到节点 %q（运行 `agyctl proxy ls` 查看）", args[0])
			}
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			var bound []*store.Account
			for i := range st.Accounts {
				acc := &st.Accounts[i]
				if acc.Proxy != nil && acc.Proxy.NodeID == node.ID {
					bound = append(bound, acc)
				}
			}
			if len(bound) > 0 && !force {
				aliases := make([]string, 0, len(bound))
				for _, a := range bound {
					aliases = append(aliases, a.Alias)
				}
				return fmt.Errorf("节点 %s 仍被账号 [%s] 绑定；请先 `agyctl proxy unbind` 或加 --force 同时解绑并删除", node.Name, strings.Join(aliases, ", "))
			}

			removed, _ := proxy.RemoveNode(cat, node.ID)
			if err := app.ProxyStore.Save(cat); err != nil {
				return err
			}
			if len(bound) > 0 {
				for _, a := range bound {
					a.Proxy = nil
				}
				if err := app.Store.Save(st); err != nil {
					return err
				}
				_ = app.ProxyRuntime.EnsureRunning(cmd.Context(), st, cat)
			}
			fmt.Printf("已删除节点：%s\n", removed.Name)
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "强制解绑关联账号并删除节点")
	return cmd
}

func newProxyBindCmd(app *App) *cobra.Command {
	var (
		direct   bool
		noReload bool
	)

	cmd := &cobra.Command{
		Use:   "bind [account] [node]",
		Short: "为指定账号绑定固定代理节点（省略参数时打开交互式选择）",
		Example: `  agyctl proxy bind                    # 交互式选账号 + 选节点
  agyctl proxy bind work us-01         # 将 work 绑定到节点 us-01
  agyctl proxy bind work --direct      # 将 work 设为强制直连（清空宿主机代理变量）`,
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			if len(st.Accounts) == 0 {
				return errors.New("暂无账号，请先运行 `agyctl login`")
			}

			var acc *store.Account
			if len(args) >= 1 {
				acc = store.Resolve(st, args[0])
				if acc == nil {
					return fmt.Errorf("未找到账号 %q", args[0])
				}
			} else {
				strategy, sErr := store.ParseBestStrategy("", st.Settings.BestStrategy)
				if sErr != nil {
					return sErr
				}
				ranked := store.RankBestAccountsWithStrategy(st, strategy, time.Now())
				chosen, sErr := tui.SelectAccount(st.Accounts, st.ActiveAccountID, ranked, "选择要配置代理的账号")
				if sErr != nil {
					return sErr
				}
				if chosen == nil {
					fmt.Println("已取消。")
					return nil
				}
				acc = store.FindByID(st, chosen.ID)
			}

			cat, err := app.ProxyStore.Load()
			if err != nil {
				return err
			}

			prevProxy := cloneProxyBinding(acc.Proxy)
			var nextProxy *store.ProxyBinding

			switch {
			case direct:
				nextProxy = &store.ProxyBinding{Mode: store.ProxyModeDirect}
			case len(args) == 2:
				node := proxy.Resolve(cat, args[1])
				if node == nil {
					return fmt.Errorf("未找到节点 %q（运行 `agyctl proxy ls` 查看或 `agyctl proxy import` 导入）", args[1])
				}
				binding, bErr := buildNodeBinding(st, acc, node)
				if bErr != nil {
					return bErr
				}
				nextProxy = binding
			default:
				options := make([]tui.ProxyBindOption, 0, len(cat.Nodes)+2)
				for i := range cat.Nodes {
					n := cat.Nodes[i]
					options = append(options, tui.ProxyBindOption{
						Kind:   "node",
						Node:   &n,
						Label:  n.Name,
						Detail: fmt.Sprintf("[%s] %s · %s", n.Protocol, n.MaskEndpoint(), n.SourceDetail),
					})
				}
				options = append(options,
					tui.ProxyBindOption{
						Kind:   "direct",
						Label:  "direct（强制直连）",
						Detail: "清空系统代理变量，不使用代理",
					},
					tui.ProxyBindOption{
						Kind:   "inherit",
						Label:  "inherit（跟随当前系统环境）",
						Detail: "取消固定绑定，沿用终端/系统默认代理",
					},
				)
				if len(cat.Nodes) == 0 {
					fmt.Println("提示：节点库中暂无节点，可先运行 `agyctl proxy import` 导入 Clash / v2ray 节点。")
				}
				picked, pErr := tui.SelectProxyBindOption(fmt.Sprintf("为账号 %s 选择固定代理节点", acc.Alias), options)
				if pErr != nil {
					return pErr
				}
				if picked == nil {
					fmt.Println("已取消。")
					return nil
				}
				switch picked.Kind {
				case "node":
					binding, bErr := buildNodeBinding(st, acc, picked.Node)
					if bErr != nil {
						return bErr
					}
					nextProxy = binding
				case "direct":
					nextProxy = &store.ProxyBinding{Mode: store.ProxyModeDirect}
				case "inherit":
					nextProxy = nil
				}
			}

			acc.Proxy = nextProxy
			acc.UpdatedAt = time.Now().UTC()

			// 先用新状态验证并启动/重载本地多端口内核；失败则原样回滚，绝不破坏已有代理。
			if err := app.ProxyRuntime.EnsureRunning(cmd.Context(), st, cat); err != nil {
				acc.Proxy = prevProxy
				return fmt.Errorf("应用代理绑定失败（已回滚原配置）: %w", err)
			}
			if err := app.Store.Save(st); err != nil {
				return err
			}

			if nextProxy == nil {
				fmt.Printf("已解除账号 %s 的固定代理绑定（恢复跟随系统环境）。\n", acc.Alias)
			} else if nextProxy.Mode == store.ProxyModeDirect {
				fmt.Printf("已将账号 %s 设为 direct（强制直连）。\n", acc.Alias)
			} else {
				endpoint := nextProxy.PassthroughURL
				if endpoint == "" {
					endpoint = fmt.Sprintf("http://127.0.0.1:%d", nextProxy.LocalPort)
				}
				fmt.Printf("已绑定账号 %s -> %s（固定本地入口: %s）\n", acc.Alias, nextProxy.NodeName, endpoint)
			}

			if !noReload {
				syncPaseoAfterProxyChange(cmd.Context(), app, st, acc)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&direct, "direct", false, "将账号设为强制直连（忽略宿主机代理变量）")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "仅保存绑定，不重载 Paseo 会话")
	return cmd
}

func newProxyUnbindCmd(app *App) *cobra.Command {
	var noReload bool
	cmd := &cobra.Command{
		Use:   "unbind [account]",
		Short: "解除指定账号的固定代理绑定（恢复跟随系统环境）",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			var acc *store.Account
			if len(args) == 1 {
				acc = store.Resolve(st, args[0])
				if acc == nil {
					return fmt.Errorf("未找到账号 %q", args[0])
				}
			} else {
				acc = store.FindByID(st, st.ActiveAccountID)
				if acc == nil {
					return errors.New("请指定要解绑的账号别名")
				}
			}
			acc.Proxy = nil
			acc.UpdatedAt = time.Now().UTC()
			if err := app.Store.Save(st); err != nil {
				return err
			}
			if cat, cErr := app.ProxyStore.Load(); cErr == nil {
				_ = app.ProxyRuntime.EnsureRunning(cmd.Context(), st, cat)
			}
			fmt.Printf("已解除账号 %s 的固定代理绑定。\n", acc.Alias)
			if !noReload {
				syncPaseoAfterProxyChange(cmd.Context(), app, st, acc)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "仅保存，不重载 Paseo 会话")
	return cmd
}

func newProxyUpCmd(app *App) *cobra.Command {
	var restart bool
	cmd := &cobra.Command{
		Use:   "up",
		Short: "启动或重载本地多端口代理内核（按已绑定账号映射专属回环端口）",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			cat, err := app.ProxyStore.Load()
			if err != nil {
				return err
			}
			if restart {
				err = app.ProxyRuntime.Restart(cmd.Context(), st, cat)
			} else {
				err = app.ProxyRuntime.EnsureRunning(cmd.Context(), st, cat)
			}
			if err != nil {
				return err
			}
			stat := app.ProxyRuntime.Status(st, cat)
			if app.JSONOutput {
				return printJSON(stat)
			}
			if !stat.NeedsManaged {
				fmt.Println("当前没有账号绑定托管协议节点，保持零代理进程运行。")
				return nil
			}
			fmt.Printf("本地固定代理内核已就绪（PID=%d，内核=%s）：\n", stat.PID, stat.KernelPath)
			for _, ps := range stat.Ports {
				if ps.LocalPort > 0 {
					fmt.Printf("  - %-14s -> http://127.0.0.1:%-5d (%s)\n", ps.AccountAlias, ps.LocalPort, ps.NodeName)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&restart, "restart", false, "强制重新加载并重启代理内核")
	return cmd
}

func newProxyDownCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "down",
		Short: "停止由 agyctl 管理的本地多端口代理内核",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := app.ProxyRuntime.Stop(); err != nil {
				return err
			}
			fmt.Println("已停止本地固定代理内核。")
			return nil
		},
	}
}

func newProxyStatusCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "查看本地代理内核状态及各账号固定端口监听情况",
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			cat, err := app.ProxyStore.Load()
			if err != nil {
				return err
			}
			stat := app.ProxyRuntime.Status(st, cat)
			if app.JSONOutput {
				return printJSON(stat)
			}
			if stat.KernelFound {
				fmt.Printf("代理内核: %s\n", stat.KernelPath)
			} else {
				fmt.Println("代理内核: 未找到（请确认 Clash Verge / v2rayN 已安装，或运行 `brew install mihomo`）")
			}
			if stat.Running {
				fmt.Printf("运行状态: running (PID=%d)\n", stat.PID)
			} else if stat.NeedsManaged {
				fmt.Println("运行状态: stopped（有账号绑定了固定节点，运行 `agyctl proxy up` 启动）")
			} else {
				fmt.Println("运行状态: idle（当前无托管节点绑定，零常驻进程）")
			}
			if len(stat.Ports) == 0 {
				fmt.Println("账号绑定: 暂无账号绑定固定节点。")
				return nil
			}
			fmt.Println()
			tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ACCOUNT\tNODE\tLOCAL ENDPOINT\tSTATUS")
			for _, ps := range stat.Ports {
				ep := ps.Passthrough
				if ep == "" {
					ep = fmt.Sprintf("http://127.0.0.1:%d", ps.LocalPort)
				}
				state := "DOWN"
				if ps.Listening {
					state = "LISTENING"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", ps.AccountAlias, ps.NodeName, ep, state)
			}
			return tw.Flush()
		},
	}
}

func newProxyTestCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:     "test [account|node]",
		Short:   "按需手工测试指定账号或节点的代理连通性与出口 IP（零后台轮询）",
		Example: "  agyctl proxy test              # 测试当前默认账号绑定的代理\n  agyctl proxy test work         # 测试账号 work 或节点名称",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := app.Store.Load()
			if err != nil {
				return err
			}
			cat, err := app.ProxyStore.Load()
			if err != nil {
				return err
			}

			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()

			var targetLabel string
			var res proxy.ProbeResult

			if len(args) == 0 {
				acc := store.FindByID(st, st.ActiveAccountID)
				if acc == nil {
					return errors.New("当前未激活默认账号，请传入账号名或节点名")
				}
				activeProxy, err := app.ResolveAccountProxy(ctx, st, acc)
				if err != nil {
					return err
				}
				if activeProxy == nil || activeProxy.Mode != store.ProxyModeNode {
					return fmt.Errorf("账号 %s 未绑定固定节点", acc.Alias)
				}
				targetLabel = fmt.Sprintf("%s -> %s (%s)", acc.Alias, activeProxy.NodeName, activeProxy.ProxyURL)
				res = proxy.TestProxyURL(ctx, activeProxy.ProxyURL)
			} else {
				q := args[0]
				if acc := store.Resolve(st, q); acc != nil && acc.Proxy != nil && acc.Proxy.EffectiveMode() == store.ProxyModeNode {
					activeProxy, err := app.ResolveAccountProxy(ctx, st, acc)
					if err != nil {
						return err
					}
					targetLabel = fmt.Sprintf("%s -> %s (%s)", acc.Alias, activeProxy.NodeName, activeProxy.ProxyURL)
					res = proxy.TestProxyURL(ctx, activeProxy.ProxyURL)
				} else if node := proxy.Resolve(cat, q); node != nil {
					targetLabel = fmt.Sprintf("节点 %s [%s]", node.Name, node.Protocol)
					res = app.ProxyRuntime.TestSingleNode(ctx, *node)
				} else {
					return fmt.Errorf("未找到已绑定代理的账号或节点 %q", q)
				}
			}

			if app.JSONOutput {
				return printJSON(map[string]any{
					"target": targetLabel,
					"result": res,
				})
			}
			if !res.OK {
				return fmt.Errorf("测试失败（%s）: %s", targetLabel, res.Error)
			}
			fmt.Printf("[OK] %s\n出口 IP: %s | 延迟: %dms\n", targetLabel, res.ExitIP, res.LatencyMs)
			return nil
		},
	}
}

func newProxyNoProxyCmd(app *App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "no-proxy",
		Short: "管理不走账号代理的内网域名/IP 例外列表（127.0.0.1/localhost/::1 始终强制放行）",
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "ls",
			Short: "查看当前生效的 NO_PROXY 列表",
			RunE: func(cmd *cobra.Command, args []string) error {
				st, err := app.Store.Load()
				if err != nil {
					return err
				}
				list := store.MergeNoProxyList(st.Settings.NoProxyExtra)
				if app.JSONOutput {
					return printJSON(list)
				}
				fmt.Println(strings.Join(list, ","))
				return nil
			},
		},
		&cobra.Command{
			Use:   "add <pattern...>",
			Short: "添加不走代理的域名或网段（如 .corp.local 10.0.0.0/8）",
			Args:  cobra.MinimumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				st, err := app.Store.Load()
				if err != nil {
					return err
				}
				st.Settings.NoProxyExtra = append(st.Settings.NoProxyExtra, args...)
				if err := app.Store.Save(st); err != nil {
					return err
				}
				fmt.Printf("已更新 NO_PROXY: %s\n", strings.Join(store.MergeNoProxyList(st.Settings.NoProxyExtra), ","))
				return nil
			},
		},
		&cobra.Command{
			Use:   "rm <pattern>",
			Short: "移除自定义 NO_PROXY 例外",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				st, err := app.Store.Load()
				if err != nil {
					return err
				}
				target := strings.ToLower(strings.TrimSpace(args[0]))
				filtered := make([]string, 0, len(st.Settings.NoProxyExtra))
				for _, item := range st.Settings.NoProxyExtra {
					if strings.ToLower(strings.TrimSpace(item)) != target {
						filtered = append(filtered, item)
					}
				}
				st.Settings.NoProxyExtra = filtered
				if err := app.Store.Save(st); err != nil {
					return err
				}
				fmt.Printf("已更新 NO_PROXY: %s\n", strings.Join(store.MergeNoProxyList(st.Settings.NoProxyExtra), ","))
				return nil
			},
		},
	)
	return cmd
}

func buildNodeBinding(st *store.State, acc *store.Account, node *proxy.Node) (*store.ProxyBinding, error) {
	if node == nil {
		return nil, errors.New("节点不能为空")
	}
	if node.Passthrough != "" {
		return &store.ProxyBinding{
			Mode:           store.ProxyModeNode,
			NodeID:         node.ID,
			NodeName:       node.Name,
			PassthroughURL: node.Passthrough,
		}, nil
	}
	port := 0
	if acc.Proxy != nil && acc.Proxy.LocalPort > 0 {
		port = acc.Proxy.LocalPort
	} else {
		var err error
		port, err = proxy.AllocatePort(st)
		if err != nil {
			return nil, err
		}
	}
	return &store.ProxyBinding{
		Mode:      store.ProxyModeNode,
		NodeID:    node.ID,
		NodeName:  node.Name,
		LocalPort: port,
	}, nil
}

func cloneProxyBinding(b *store.ProxyBinding) *store.ProxyBinding {
	if b == nil {
		return nil
	}
	cp := *b
	return &cp
}

func syncPaseoAfterProxyChange(ctx context.Context, app *App, st *store.State, acc *store.Account) {
	if acc == nil {
		return
	}
	if st.ActiveAccountID == acc.ID {
		synced, err := syncPaseoCatalog(ctx, app.Store)
		if err != nil {
			fmt.Printf("警告：同步 Paseo 供应商代理配置失败: %v\n", err)
		} else if synced {
			fmt.Println("已同步 Paseo 全局配置。")
		}
	}
	triggerPaseoReload(ctx, app, "", acc.Alias)
}

func sanitizeNodesForDisplay(nodes []proxy.Node) []map[string]any {
	out := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, map[string]any{
			"id":            n.ID,
			"name":          n.Name,
			"protocol":      n.Protocol,
			"endpoint":      n.MaskEndpoint(),
			"source":        n.Source,
			"source_detail": n.SourceDetail,
		})
	}
	return out
}

func formatAccountProxyShort(acc *store.Account) string {
	if acc == nil || acc.Proxy == nil {
		return "-"
	}
	switch acc.Proxy.EffectiveMode() {
	case store.ProxyModeDirect:
		return "direct"
	case store.ProxyModeNode:
		name := acc.Proxy.NodeName
		if name == "" {
			name = acc.Proxy.NodeID
		}
		if acc.Proxy.LocalPort > 0 {
			return fmt.Sprintf("%s (:%d)", name, acc.Proxy.LocalPort)
		}
		return name
	default:
		return "-"
	}
}

func formatAccountProxyFull(acc *store.Account) string {
	if acc == nil || acc.Proxy == nil {
		return "inherit（跟随当前终端/系统环境）"
	}
	switch acc.Proxy.EffectiveMode() {
	case store.ProxyModeDirect:
		return "direct（强制直连，清空宿主机代理变量）"
	case store.ProxyModeNode:
		ep := acc.Proxy.PassthroughURL
		if ep == "" && acc.Proxy.LocalPort > 0 {
			ep = fmt.Sprintf("http://127.0.0.1:%d", acc.Proxy.LocalPort)
		}
		return fmt.Sprintf("%s (%s)", acc.Proxy.NodeName, ep)
	default:
		return "inherit（跟随当前终端/系统环境）"
	}
}
