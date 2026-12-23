# agyctl

`agyctl` 管理官方 Antigravity CLI（`agy`）的多个登录账号，提供额度查询、终端选号、账号切换以及**按账号绑定固定代理节点**（自动扫描 Clash Verge / v2rayN，互不串 IP）。安装 Paseo 桥接插件后，切号会同步 Better Paseo Antigravity 的模型列表、固定代理配置并重载空闲会话。

## 低风控设计原则

1. **100% 走官方未修改 `agy` 二进制**：登录（`agy login --no-browser`）、查额（`agy usage --json`）、状态检查（`agy login --status`）、登出（`agy logout`）全部委托官方 CLI，工具自身**零外部 HTTP 请求**。
2. **Cockpit 安全清单模式导入**：`agyctl import cockpit` 仅只读读取 `~/.antigravity_cockpit/antigravity_accounts.sqlite` 中的邮箱/备注名单，引导逐个通过官方 `agy login --no-browser` 签发独立凭证——**绝不解密或搬运第三方 OAuth Token**。
3. **零后台常驻 / 零定时刷新 / 零自动保活**：无 daemon、无 cron、无 wakeup、无自动故障疯切。
4. **本地缓存优先 + 冷却护栏**：`ls` / `best` / `prompt` / 交互式 `use` 均只读本地缓存；`quota --refresh` 默认带 5 分钟单账号冷却，`quota --all --refresh` 强制串行 + 3~7 秒 随机间隔；10 分钟内高频切号触发温和二次确认。
5. **独立隔离 `HOME`**：每个账号拥有独立 `~/.config/agyctl/profiles/<id>/home`（权限 `0700`）+ `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`，仅共享 `conversations/`、`brain/`、`implicit/` 以便切号后无缝继续原对话。

## 安装

### 1. 安装命令行

准备 Git、Make、Go 1.26 或以上版本，以及可在终端运行的官方 `agy` CLI。

```bash
git clone https://github.com/yuanliubei/agyctl.git
cd agyctl
make install
agyctl --help
```

`make install` 会把程序安装到 `~/.local/bin/agyctl`。如果 shell 找不到该命令，请把 `$HOME/.local/bin` 加到 `PATH`。

### 2. 安装 Paseo 桥接插件

仅在要从 Paseo 使用账号切换和额度恢复时执行这一步。准备 Paseo 0.22.1 或以上版本、Node.js 20.19.4 或以上版本和 npm。安装到运行 Antigravity 会话的 Paseo 主机，先在该主机的 **Settings → Plugins** 启用插件，并确认 **Better Paseo Antigravity** 已启用。

在刚才克隆的仓库目录运行：

```bash
make bridge-install
paseo plugin ls agyctl-bridge
agyctl doctor
```

`make bridge-install` 会安装插件依赖、做 TypeScript 类型检查，再把 `paseo-bridge` 目录注册给 Paseo。插件是按本地路径加载的，请保留克隆的目录。看到 `agyctl-bridge` 状态为 `running` 后，即可选择 **Better Paseo Antigravity** 启动会话。桥接会在首次会话启动时建立与 Paseo 的连接。

如果旧的 `antigravity-accounts` 插件也处于启用状态，用 `paseo plugin disable antigravity-accounts` 停用它，由 `agyctl-bridge` 管理后续会话的账号环境。

### 更新已有安装

在同一个仓库目录运行：

```bash
git pull --ff-only
make install
make bridge-deps bridge-check
paseo plugin reload agyctl-bridge
paseo plugin ls agyctl-bridge
```

## 使用教程

### 1. 添加账号

```bash
agyctl login work
agyctl login backup
agyctl ls
```

`work` 和 `backup` 是示例别名。按官方 `agy` 提示完成每个账号的浏览器授权，之后可以用别名或邮箱选中账号。如果使用 Cockpit，可以先用 `agyctl import cockpit --dry-run` 预览，再用 `agyctl import cockpit --email you@example.com` 导入指定账号并完成官方授权。

### 2. 查额度和推荐账号

```bash
agyctl usage                  # 交互式选号，回车后查询并保存缓存
agyctl usage --current        # 实时查询当前默认账号
agyctl quota backup           # 读取 backup 的本地缓存
agyctl refresh --all --dry-run # 预览全量刷新
agyctl refresh --all          # 按冷却规则逐个刷新账号
agyctl best                   # 按本地缓存推荐账号
```

`usage` 成功后会更新所选账号的所有额度池和上次查询时间。`best` 默认优先推荐仍有余量且周额度最快重置的账号。

### 3. 切换 Paseo 账号或启动终端

```bash
agyctl use                    # 按 ↑/↓ 预览，按 b 跳到推荐账号，按 Enter 切换
agyctl use work               # 直接把 work 设为默认账号
agyctl current                # 查看默认账号
agyctl open backup            # 在当前终端以 backup 启动官方 agy
agyctl open --current         # 以默认账号启动官方 agy
```

`use` 会同步 Better Paseo Antigravity 的全局模型列表并尝试热重载空闲会话。切换后重新打开 Paseo 模型选择器即可查看对应模型。运行中的回合结束后，可以再次执行同一条 `use` 命令重载。`open` 选中的账号只应用于本次终端启动，Paseo 继续使用自己的会话账号。

可以用下面的命令核对模型列表和桥接状态：

```bash
paseo provider models better-paseo-antigravity
agyctl doctor
```

### 4. 为指定账号绑定固定代理节点（Clash / v2ray 自动扫描）

每个账号可绑定独立的固定代理节点。`agyctl` 复用本机 Clash Verge / v2rayN 内置的 Mihomo 内核（也可自行安装 `mihomo`），为每个绑定账号开一个仅监听 `127.0.0.1` 的专属本地端口，实现多账号并发且互不串 IP；你平时在 Clash Verge / v2rayN 里随便切节点不会影响已绑定的账号，未绑定账号保持零额外进程。

```bash
# 1. 自动扫描本机 Clash Verge 与 v2rayN（无需指定路径），直接输入关键词筛选、Space 勾选、Enter 导入
agyctl proxy import
# 也支持只扫某一个客户端、剪贴板、单次拉取订阅或手工添加单条链接
agyctl proxy import clash
agyctl proxy import v2ray
agyctl proxy import --clipboard
agyctl proxy import --url "https://..."
agyctl proxy add "vless://..." us-stable

# 2. 交互式把节点绑给指定账号（自动分配固定本地端口并启动纯转发内核）
agyctl proxy bind
agyctl proxy bind work us-01
agyctl proxy bind work --direct    # 强制直连（清空宿主机代理变量）
agyctl proxy unbind work           # 解除绑定，恢复跟随系统环境

# 3. 查看状态、手工按需测出口 IP、启停本地多端口内核
agyctl proxy ls
agyctl proxy status
agyctl proxy test work
agyctl proxy up / down
```

- **全入口一致生效**：无论通过 `agyctl open` / `agyctl exec` / `agyctl usage` / `agyctl refresh`、在 Paseo 会话里对话（含额度耗尽切备用号），还是安装了下方 `shim` 后在终端直接敲 `agy`，都自动使用目标账号绑定的固定节点。
- **Fail-Closed 断流保护**：账号绑定固定节点后，若其本地端口未监听或内核异常，启动 `agy` 和 Paseo 会话会直接报错拦截，绝不静默降级回本机真实 IP。
- **本机回环放行**：注入代理时自动把 `127.0.0.1,localhost,::1` 合并到 `NO_PROXY` / `no_proxy`，保证 Paseo 的本地 MCP 工具通信不受影响。如需放行内网域名，可用 `agyctl proxy no-proxy add .corp.local`（`ls` 查看、`rm` 删除）。

### 5. 终端直接敲 `agy` 自动生效（可选：`agyctl shim install`）

如果你希望以后在终端里**直接敲 `agy`**（而不用每次敲 `agyctl open`），执行一次安装即可：

```bash
agyctl shim install
```

- **作用**：在 `~/.config/agyctl/shims/agy` 放置一个转发脚本（不修改原始官方 `agy`），并在 shell 配置（如 `~/.zshrc`）里把该目录放到 `PATH` 最前。新开终端（或执行 `source ~/.zshrc`）后，直接运行 `agy`、`agy usage` 等命令都会自动使用当前默认账号的隔离目录和固定代理节点；执行 `agyctl use` 切号后立即生效。
- **适用范围**：只影响终端直接敲 `agy`；Paseo 会话由 `agyctl-bridge` 插件自动接管，不依赖该命令。
- **临时跳过与卸载**：单次跳过接管用 `AGYCTL_BYPASS_SHIM=1 agy`；查看状态用 `agyctl shim status`；彻底还原用 `agyctl shim uninstall`。

### 6. Paseo 额度耗尽后恢复原对话

1. 会话报出 `Individual quota reached` 后，打开对话中的「查看备用账号」。
2. 查看与当前模型额度池匹配的备用账号、缓存余量和查询时间，点击「切换到 … 并恢复」。
3. 恢复后在同一个对话继续输入。上一轮的命令和修改可能已经发生，请按当前工作区状态决定如何继续。

确认切换只作用于当前会话。`agyctl use` 更新全局选择时会结束会话的临时选择。备用账号仅显示有已知余量的额度池，实际可用模型和额度由 Antigravity 确定。

## 常用命令

| 命令 | 说明 |
| :--- | :--- |
| `agyctl login [alias]` | 在独立隔离目录执行官方 `agy login --no-browser` 授权登录 |
| `agyctl import cockpit [--dry-run]` | 安全模式从 Cockpit 导入账号名单并逐个引导官方授权 |
| `agyctl ls [--full-email] [--json]` | 列出账号、缓存 5h/7d 余量及重置倒计时、**上次查额时间**、**最近 3 次切换时间** |
| `agyctl use` | 打开**交互式 TUI 选号与实时预览界面**（上方紧凑列表 + 下方高亮账号完整额度/重置时间/切换历史预览，按 `b` 跳推荐号，`Enter` 切换并热重载 Paseo） |
| `agyctl use <alias\|email> [--no-reload]` | 切换默认账号，同步 Better Paseo Antigravity 全局模型列表并热重载 Paseo 空闲会话（不打断运行中回合） |
| `agyctl open [alias\|email]` | 在当前终端启动官方 `agy`。无参数时用 `use` 的界面选号，`--current` 直接使用当前账号。仅对本次启动生效，Paseo 继续使用默认账号。 |
| `agyctl usage [alias\|email] [--current] [--json]` | 默认交互选号，回车后调用官方 `agy usage` 实时查询一次。可指定账号或用 `--current` 直接查询当前账号。`--json` 默认查询当前账号，`-i --json` 先选号再输出官方 JSON。查询成功后自动更新该账号的额度缓存和上次查额时间，批量刷新可用 `refresh`。 |
| `agyctl best [-s reset\|reset-5h\|most\|weekly]` | 基于本地缓存推荐最优账号（默认 `reset` 优先最快**周重置**的可用账号；支持 `reset-5h`、`most`、`weekly`） |
| `agyctl use --best [-s reset\|reset-5h\|most\|weekly]` | 按指定策略推荐并确认切换 |
| `agyctl quota [alias\|--all]` | 纯读本地缓存查看 5h/每周额度与精确重置时间（零网络请求） |
| `agyctl refresh [alias...] [--all] [--dry-run]` | 独立安全刷新命令：默认只刷当前账号，`--all` 随机序串行 + 3~7s 退避 + 5 分钟单号冷却 + 连续异常自动熔断 |
| `agyctl exec <alias> -- <cmd...>` | 不改全局默认账号，仅本次命令临时借用指定账号运行 |
| `agyctl proxy import [clash\|v2ray]` | 自动扫描本机 Clash Verge / v2rayN（也支持 `--clipboard`、`--url`）并交互勾选导入节点 |
| `agyctl proxy add <uri> [name]` | 手动添加单条 vless/vmess/trojan/ss/hy2/tuic/http/socks5 节点或静态代理 |
| `agyctl proxy bind [account] [node]` | 交互式或直接为账号绑定固定节点（分配稳定端口并自动就绪；`--direct` 强制直连） |
| `agyctl proxy unbind [account]` | 解除账号固定代理绑定，恢复跟随系统环境 |
| `agyctl proxy ls / status / test` | 查看节点库、固定端口监听状态，或按需手工测试节点延迟与出口 IP |
| `agyctl proxy up / down` | 启停本地单实例多端口代理内核（纯被动转发，零定时测速） |
| `agyctl proxy no-proxy [ls\|add\|rm]` | 管理不走账号代理的内网域名/网段例外（本机回环始终强制放行） |
| `agyctl shim install / uninstall / status` | 安装/卸载终端 `agy` 透明接管脚本，直接敲 `agy` 即自动带上当前账号和固定代理 |
| `agyctl rm <alias> [--no-logout]` | 删除账号（先检 Paseo 运行中会话占用，默认先执行官方 `agy logout`） |
| `agyctl doctor [--check-login]` | 体检 `agy` 环境、隔离凭证完整性、Keychain 状态与 Paseo 桥接连通性 |
| `agyctl prompt [--format compact]` | 输出极简状态栏字符串（如 `agy:pro1 88%/26%`），零网络、毫秒级 |
| `agyctl stats [--days 7]` | 纯只读汇总本地 `~/.gemini/antigravity-cli/conversation_summaries.db` 用量 |

### Shell 状态栏集成示例（zsh）

```zsh
# ~/.zshrc
RPROMPT='$(agyctl prompt 2>/dev/null)'
```

## 本地文件布局

- `~/.config/agyctl/state.json` (`0600`)：账号清单、额度缓存、账号固定代理绑定、上次查额时间、最近切换历史
- `~/.config/agyctl/proxies.json` (`0600`)：导入并归一化的代理节点库（仅本机代理内核读取）
- `~/.config/agyctl/active.json` (`0600`)：轻量活跃账号与脱敏代理指针（不含节点密钥），供 `agyctl-bridge`、`agy` shim 与 `agyctl prompt` 毫秒级读取
- `~/.config/agyctl/runtime/` (`0700`)：按需生成的单实例多端口 Mihomo 运行配置、PID 与日志
- `~/.config/agyctl/shims/agy` (`0755`)：可选终端 `agy` 透明接管包装脚本
- `~/.config/agyctl/profiles/<id>/home/` (`0700`)：各账号独立隔离 `HOME`
- `~/.config/agyctl/paseo-bridge.sock` (`0600`)：本地 Unix Domain Socket（仅本机当前用户可读写）
