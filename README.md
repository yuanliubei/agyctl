# agyctl

轻量化、低风控的 **Antigravity (`agy`) 多账号命令行管理工具**，附带极简 **Paseo 热重载桥接插件 (`paseo-bridge`)**，实现终端切换账号后在 Paseo 中**免重启、不开新会话立即生效**。

## 低风控设计原则

1. **100% 走官方未修改 `agy` 二进制**：登录（`agy login --no-browser`）、查额（`agy usage --json`）、状态检查（`agy login --status`）、登出（`agy logout`）全部委托官方 CLI，工具自身**零外部 HTTP 请求**。
2. **Cockpit 安全清单模式导入**：`agyctl import cockpit` 仅只读读取 `~/.antigravity_cockpit/antigravity_accounts.sqlite` 中的邮箱/备注名单，引导逐个通过官方 `agy login --no-browser` 签发独立凭证——**绝不解密或搬运第三方 OAuth Token**。
3. **零后台常驻 / 零定时刷新 / 零自动保活**：无 daemon、无 cron、无 wakeup、无自动故障疯切。
4. **本地缓存优先 + 冷却护栏**：`ls` / `best` / `prompt` / 交互式 `use` 均只读本地缓存；`quota --refresh` 默认带 5 分钟单账号冷却，`quota --all --refresh` 强制串行 + 2~5s 随机间隔；10 分钟内高频切号触发温和二次确认。
5. **独立隔离 `HOME`**：每个账号拥有独立 `~/.config/agyctl/profiles/<id>/home`（权限 `0700`）+ `AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1`，仅共享 `conversations/`、`brain/`、`implicit/` 以便切号后无缝继续原对话。

## 快速安装

```bash
# 1. 编译并安装 agyctl 到 ~/.local/bin/agyctl
make install

# 2. 安装极简 Paseo 热重载桥接插件（独立方案 B）
make bridge-install

# 若之前安装了 antigravity-accounts 插件，建议停用以避免双插件争抢 HOME 注入：
# paseo plugin disable antigravity-accounts
```

## 常用命令

| 命令 | 说明 |
| :--- | :--- |
| `agyctl login [alias]` | 在独立隔离目录执行官方 `agy login --no-browser` 授权登录 |
| `agyctl import cockpit [--dry-run]` | 安全模式从 Cockpit 导入账号名单并逐个引导官方授权 |
| `agyctl ls [--full-email] [--json]` | 列出账号、缓存 5h/7d 余量及重置倒计时、**上次查额时间**、**最近 3 次切换时间** |
| `agyctl use` | 打开**交互式 TUI 选号与实时预览界面**（上方紧凑列表 + 下方高亮账号完整额度/重置时间/切换历史预览，按 `b` 跳推荐号，`Enter` 切换并热重载 Paseo） |
| `agyctl use <alias\|email> [--no-reload]` | 直接切换默认账号并热重载 Paseo 中空闲的 Antigravity 会话（不打断运行中回合） |
| `agyctl open [alias\|email]` | 在当前终端启动官方 `agy`。无参数时用 `use` 的界面选号，`--current` 直接使用当前账号。仅对本次启动生效，Paseo 继续使用默认账号。 |
| `agyctl usage [alias\|email] [--current] [--json]` | 默认交互选号，回车后调用官方 `agy usage` 实时查询一次。可指定账号或用 `--current` 直接查询当前账号。`--json` 默认查询当前账号，`-i --json` 先选号再输出官方 JSON。查询成功后自动更新该账号的额度缓存和上次查额时间，批量刷新可用 `refresh`。 |
| `agyctl best [-s reset\|reset-5h\|most\|weekly]` | 基于本地缓存推荐最优账号（默认 `reset` 优先最快**周重置**的可用账号；支持 `reset-5h`、`most`、`weekly`） |
| `agyctl use --best [-s reset\|reset-5h\|most\|weekly]` | 按指定策略推荐并确认切换（零网络请求） |
| `agyctl quota [alias\|--all]` | 纯读本地缓存查看 5h/每周额度与精确重置时间（零网络请求） |
| `agyctl refresh [alias...] [--all] [--dry-run]` | 独立安全刷新命令：默认只刷当前账号，`--all` 随机序串行 + 3~7s 退避 + 5 分钟单号冷却 + 连续异常自动熔断 |
| `agyctl exec <alias> -- <cmd...>` | 不改全局默认账号，仅本次命令临时借用指定账号运行 |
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

- `~/.config/agyctl/state.json` (`0600`)：账号清单、额度缓存、上次查额时间、最近切换历史
- `~/.config/agyctl/active.json` (`0600`)：轻量活跃账号指针，供 `agyctl-bridge` 与 `agyctl prompt` 毫秒级读取
- `~/.config/agyctl/profiles/<id>/home/` (`0700`)：各账号独立隔离 `HOME`
- `~/.config/agyctl/paseo-bridge.sock` (`0600`)：本地 Unix Domain Socket（仅本机当前用户可读写）
