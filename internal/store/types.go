package store

import "time"

// QuotaBucket 表示单个额度窗口（如 5h 或 weekly）。
type QuotaBucket struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Description       string  `json:"description,omitempty"`
	Window            string  `json:"window"` // "5h", "weekly", or ""
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetTime         string  `json:"reset_time,omitempty"`
}

// QuotaGroup 表示一个模型额度池（如 Gemini Models、Claude and GPT models）。
type QuotaGroup struct {
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Buckets     []QuotaBucket `json:"buckets"`
}

// QuotaSnapshot 保存一次官方 `agy usage --json` 返回的额度快照。
type QuotaSnapshot struct {
	FetchedAt   time.Time    `json:"fetched_at"`
	Description string       `json:"description,omitempty"`
	Groups      []QuotaGroup `json:"groups"`
	IsShared    bool         `json:"is_shared,omitempty"`
	RawSummary  string       `json:"raw_summary,omitempty"`
}

// ProxyMode 定义账号级代理绑定模式。
const (
	ProxyModeInherit      = "inherit"
	ProxyModeDirect       = "direct"
	ProxyModeNode         = "node"
	DefaultProxyPortStart = 28101
)

// ProxyBinding 描述账号绑定的代理模式与固定本地端口（不含任何上游节点密钥）。
type ProxyBinding struct {
	Mode           string `json:"mode"`                      // "" | "inherit" | "direct" | "node"
	NodeID         string `json:"node_id,omitempty"`         // proxies.json 中的节点 ID
	NodeName       string `json:"node_name,omitempty"`       // 节点展示名缓存
	LocalPort      int    `json:"local_port,omitempty"`      // 托管内核分配的固定回环端口
	PassthroughURL string `json:"passthrough_url,omitempty"` // 仅用于本机无密 HTTP/SOCKS5 直透
}

// EffectiveMode 返回归一化后的代理模式。
func (b *ProxyBinding) EffectiveMode() string {
	if b == nil || b.Mode == "" {
		return ProxyModeInherit
	}
	return b.Mode
}

// ActiveProxy 是写入 active.json 的轻量脱敏代理指针（绝不存节点密码、UUID 或私钥）。
type ActiveProxy struct {
	Mode      string   `json:"mode"`
	NodeID    string   `json:"node_id,omitempty"`
	NodeName  string   `json:"node_name,omitempty"`
	ProxyURL  string   `json:"proxy_url,omitempty"`
	LocalPort int      `json:"local_port,omitempty"`
	NoProxy   []string `json:"no_proxy,omitempty"`
}

// Account 表示一个受 agyctl 管理的独立隔离 Antigravity 账号。
type Account struct {
	ID            string         `json:"id"`
	Alias         string         `json:"alias"`
	Email         string         `json:"email,omitempty"`
	Plan          string         `json:"plan,omitempty"` // Pro, Ultra, Free, Team, PAYG, Unknown
	Note          string         `json:"note,omitempty"`
	Source        string         `json:"source,omitempty"` // "login" | "cockpit-import"
	SignedIn      bool           `json:"signed_in"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	LastQuotaAt   *time.Time     `json:"last_quota_at,omitempty"`
	Quota         *QuotaSnapshot `json:"quota,omitempty"`
	SwitchHistory []time.Time    `json:"switch_history,omitempty"` // 升序记录切换到该账号的时间
	Proxy         *ProxyBinding  `json:"proxy,omitempty"`          // 账号专属固定代理绑定
}

// LastNSwitches 返回最近 N 次切换到该账号的时间（按时间倒序，最新在前）。
func (a *Account) LastNSwitches(n int) []time.Time {
	if n <= 0 || len(a.SwitchHistory) == 0 {
		return nil
	}
	count := len(a.SwitchHistory)
	if count > n {
		count = n
	}
	res := make([]time.Time, 0, count)
	for i := len(a.SwitchHistory) - 1; i >= len(a.SwitchHistory)-count; i-- {
		res = append(res, a.SwitchHistory[i])
	}
	return res
}

// PrimaryBuckets 提取主额度池（优先 Gemini Models）的 5h 与 weekly 桶。
func (a *Account) PrimaryBuckets() (fiveH *QuotaBucket, weekly *QuotaBucket, isShared bool) {
	if a.Quota == nil {
		return nil, nil, false
	}
	if a.Quota.IsShared {
		return nil, nil, true
	}
	var target *QuotaGroup
	for i := range a.Quota.Groups {
		g := &a.Quota.Groups[i]
		if target == nil {
			target = g
		}
		if g.Name == "Gemini Models" {
			target = g
			break
		}
	}
	if target == nil {
		return nil, nil, false
	}
	for i := range target.Buckets {
		b := &target.Buckets[i]
		switch b.Window {
		case "5h":
			fiveH = b
		case "weekly":
			weekly = b
		}
	}
	return fiveH, weekly, false
}

// SwitchEvent 记录全局切号时间线，用于高频切换风控护栏与本地用量归属。
type SwitchEvent struct {
	At      time.Time `json:"at"`
	FromID  string    `json:"from_id,omitempty"`
	ToID    string    `json:"to_id"`
	ToAlias string    `json:"to_alias"`
	ToEmail string    `json:"to_email,omitempty"`
	Reason  string    `json:"reason,omitempty"`
}

// BestStrategy 定义 `agyctl best` / `agyctl use --best` 的选号策略。
type BestStrategy string

const (
	// StrategyReset 默认策略：在可用账号中优先选最快周重置（7d）的号，最大限度用完快过期的周额度。
	StrategyReset BestStrategy = "reset"
	// StrategyReset5h 最快 5h 重置优先：在可用账号中优先选 5h 窗口最快重置的号。
	StrategyReset5h BestStrategy = "reset-5h"
	// StrategyMost 最充裕优先：综合 5h 与 7d 余量（约 2:1）选最宽裕的号。
	StrategyMost BestStrategy = "most"
	// StrategyWeekly 每周余量优先：优先消耗 7d 剩余比例最高的号，拉平各账号周消耗。
	StrategyWeekly BestStrategy = "weekly"
)

// Settings 保存工具的风控克制参数与代理端口段设置。
type Settings struct {
	QuotaCooldownMinutes    int          `json:"quota_cooldown_minutes"`
	SwitchWarnWindowMinutes int          `json:"switch_warn_window_minutes"`
	SwitchWarnThreshold     int          `json:"switch_warn_threshold"`
	BestStrategy            BestStrategy `json:"best_strategy,omitempty"`
	ProxyPortStart          int          `json:"proxy_port_start,omitempty"`
	NoProxyExtra            []string     `json:"no_proxy_extra,omitempty"`
}

// State 是 ~/.config/agyctl/state.json 的完整持久化结构。
type State struct {
	Version         int           `json:"version"`
	ActiveAccountID string        `json:"active_account_id,omitempty"`
	Accounts        []Account     `json:"accounts"`
	SwitchLog       []SwitchEvent `json:"switch_log,omitempty"`
	Settings        Settings      `json:"settings"`
}

// ActivePointer 是 ~/.config/agyctl/active.json 的轻量镜像，供 Paseo 桥接插件、agy shim 与 shell prompt 毫秒级读取。
type ActivePointer struct {
	AccountID     string       `json:"account_id"`
	Alias         string       `json:"alias"`
	Email         string       `json:"email,omitempty"`
	Plan          string       `json:"plan,omitempty"`
	ProfileHome   string       `json:"profile_home"`
	ProfileCLIDir string       `json:"profile_cli_dir"`
	SwitchedAt    time.Time    `json:"switched_at"`
	FiveHourPct   *int         `json:"five_hour_pct,omitempty"`
	WeeklyPct     *int         `json:"weekly_pct,omitempty"`
	FiveHourReset string       `json:"five_hour_reset,omitempty"`
	WeeklyReset   string       `json:"weekly_reset,omitempty"`
	IsShared      bool         `json:"is_shared,omitempty"`
	LastQuotaAt   *time.Time   `json:"last_quota_at,omitempty"`
	Proxy         *ActiveProxy `json:"proxy,omitempty"`
}

// BestCandidate 表示智能推荐排序后的单个候选账号。
type BestCandidate struct {
	Account     Account      `json:"account"`
	Strategy    BestStrategy `json:"strategy"`
	Score       float64      `json:"score"`
	FiveHourPct int          `json:"five_hour_pct"`
	WeeklyPct   int          `json:"weekly_pct"`
	Reason      string       `json:"reason"`
	IsActive    bool         `json:"is_active"`
}
