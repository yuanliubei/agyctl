package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	stateVersion         = 1
	maxSwitchHistoryEach = 30
	maxGlobalSwitchLog   = 500
)

var (
	ErrAccountNotFound = errors.New("account not found")
	ErrAliasExists     = errors.New("account alias already exists")
	ErrEmailExists     = errors.New("account email already exists")
)

// Store 管理本地 0600 原子状态文件与轻量 active.json 指针。
type Store struct {
	RootDir string
}

// DefaultRootDir 返回 agyctl 默认配置目录（支持 AGYCTL_HOME 覆盖）。
func DefaultRootDir() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("AGYCTL_HOME")); custom != "" {
		return filepath.Abs(custom)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".config", "agyctl"), nil
}

// Open 初始化并打开指定目录的 Store。
func Open(rootDir string) (*Store, error) {
	if rootDir == "" {
		var err error
		rootDir, err = DefaultRootDir()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(rootDir, 0o700); err != nil {
		return nil, fmt.Errorf("create config directory %s: %w", rootDir, err)
	}
	return &Store{RootDir: rootDir}, nil
}

func (s *Store) StatePath() string         { return filepath.Join(s.RootDir, "state.json") }
func (s *Store) ActivePath() string        { return filepath.Join(s.RootDir, "active.json") }
func (s *Store) ProxiesPath() string       { return filepath.Join(s.RootDir, "proxies.json") }
func (s *Store) RuntimeDir() string        { return filepath.Join(s.RootDir, "runtime") }
func (s *Store) ShimsDir() string          { return filepath.Join(s.RootDir, "shims") }
func (s *Store) ProfilesDir() string       { return filepath.Join(s.RootDir, "profiles") }
func (s *Store) SocketPath() string        { return filepath.Join(s.RootDir, "paseo-bridge.sock") }
func (s *Store) ProfileRoot(id string) string { return filepath.Join(s.ProfilesDir(), id) }
func (s *Store) ProfileHome(id string) string { return filepath.Join(s.ProfileRoot(id), "home") }
func (s *Store) ProfileCLIDir(id string) string {
	return filepath.Join(s.ProfileHome(id), ".gemini", "antigravity-cli")
}

// DefaultSettings 返回默认的克制风控参数。
func DefaultSettings() Settings {
	return Settings{
		QuotaCooldownMinutes:    5,
		SwitchWarnWindowMinutes: 10,
		SwitchWarnThreshold:     2,
		BestStrategy:            StrategyReset,
		ProxyPortStart:          DefaultProxyPortStart,
	}
}

// Load 读取 state.json；不存在时返回初始化空状态。
func (s *Store) Load() (*State, error) {
	raw, err := os.ReadFile(s.StatePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &State{
				Version:  stateVersion,
				Accounts: []Account{},
				Settings: DefaultSettings(),
			}, nil
		}
		return nil, fmt.Errorf("read state file: %w", err)
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("parse state file: %w", err)
	}
	if st.Version == 0 {
		st.Version = stateVersion
	}
	if st.Accounts == nil {
		st.Accounts = []Account{}
	}
	if st.Settings.QuotaCooldownMinutes <= 0 {
		st.Settings.QuotaCooldownMinutes = 5
	}
	if st.Settings.SwitchWarnWindowMinutes <= 0 {
		st.Settings.SwitchWarnWindowMinutes = 10
	}
	if st.Settings.SwitchWarnThreshold <= 0 {
		st.Settings.SwitchWarnThreshold = 2
	}
	if st.Settings.BestStrategy == "" {
		st.Settings.BestStrategy = StrategyReset
	}
	if st.Settings.ProxyPortStart <= 0 {
		st.Settings.ProxyPortStart = DefaultProxyPortStart
	}
	return &st, nil
}

// Save 以 0600 权限原子写入 state.json，并同步更新 active.json。
func (s *Store) Save(st *State) error {
	if st.Version == 0 {
		st.Version = stateVersion
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}
	data = append(data, '\n')
	if err := atomicWriteFile(s.StatePath(), data, 0o600); err != nil {
		return err
	}
	return s.SyncActivePointer(st)
}

// SyncActivePointer 将当前激活账号同步写入轻量 active.json（供 Paseo 插件与 shell prompt 快速读取）。
func (s *Store) SyncActivePointer(st *State) error {
	acc := FindByID(st, st.ActiveAccountID)
	if acc == nil {
		if err := os.Remove(s.ActivePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	ptr := ActivePointer{
		AccountID:     acc.ID,
		Alias:         acc.Alias,
		Email:         acc.Email,
		Plan:          acc.Plan,
		ProfileHome:   s.ProfileHome(acc.ID),
		ProfileCLIDir: s.ProfileCLIDir(acc.ID),
		LastQuotaAt:   acc.LastQuotaAt,
		Proxy:         ResolveActiveProxy(acc, st.Settings),
	}
	if last := acc.LastNSwitches(1); len(last) > 0 {
		ptr.SwitchedAt = last[0]
	} else {
		ptr.SwitchedAt = acc.UpdatedAt
	}
	fiveH, weekly, isShared := acc.PrimaryBuckets()
	ptr.IsShared = isShared
	if fiveH != nil {
		v := fractionToPct(fiveH.RemainingFraction)
		ptr.FiveHourPct = &v
		ptr.FiveHourReset = fiveH.ResetTime
	}
	if weekly != nil {
		v := fractionToPct(weekly.RemainingFraction)
		ptr.WeeklyPct = &v
		ptr.WeeklyReset = weekly.ResetTime
	}
	data, err := json.MarshalIndent(ptr, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicWriteFile(s.ActivePath(), data, 0o600)
}

// ResolveActiveProxy 将账号的代理绑定和全局放行列表解析为轻量 ActiveProxy。
// 未绑定或 inherit 模式返回 nil（表示继承宿主机环境变量）。
func ResolveActiveProxy(acc *Account, settings Settings) *ActiveProxy {
	if acc == nil || acc.Proxy == nil {
		return nil
	}
	mode := acc.Proxy.EffectiveMode()
	switch mode {
	case ProxyModeDirect:
		return &ActiveProxy{Mode: ProxyModeDirect}
	case ProxyModeNode:
		proxyURL := strings.TrimSpace(acc.Proxy.PassthroughURL)
		if proxyURL == "" && acc.Proxy.LocalPort > 0 {
			proxyURL = fmt.Sprintf("http://127.0.0.1:%d", acc.Proxy.LocalPort)
		}
		if proxyURL == "" {
			return nil
		}
		return &ActiveProxy{
			Mode:      ProxyModeNode,
			NodeID:    acc.Proxy.NodeID,
			NodeName:  acc.Proxy.NodeName,
			ProxyURL:  proxyURL,
			LocalPort: acc.Proxy.LocalPort,
			NoProxy:   MergeNoProxyList(settings.NoProxyExtra),
		}
	default:
		return nil
	}
}

// MergeNoProxyList 合并必须放行的本机回环地址与用户自定义排除列表。
func MergeNoProxyList(extra ...[]string) []string {
	defaults := []string{"127.0.0.1", "localhost", "::1"}
	seen := make(map[string]struct{}, len(defaults)+8)
	out := make([]string, 0, len(defaults)+8)
	add := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			item := strings.TrimSpace(part)
			if item == "" {
				continue
			}
			key := strings.ToLower(item)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, item)
		}
	}
	for _, d := range defaults {
		add(d)
	}
	for _, group := range extra {
		for _, item := range group {
			add(item)
		}
	}
	return out
}

// ReadActivePointer 直接读取轻量 active.json，适合 shell prompt 零开销调用。
func (s *Store) ReadActivePointer() (*ActivePointer, error) {
	raw, err := os.ReadFile(s.ActivePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var ptr ActivePointer
	if err := json.Unmarshal(raw, &ptr); err != nil {
		return nil, err
	}
	return &ptr, nil
}

// NewAccountID 生成安全随机的 12 位十六进制账号 ID。
func NewAccountID() (string, error) {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "acct_" + hex.EncodeToString(buf), nil
}

// NormalizeEmail 统一规范邮箱大小写与空白。
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// NormalizeAlias 清理别名首尾空格。
func NormalizeAlias(alias string) string {
	return strings.TrimSpace(alias)
}

// DeriveAlias 根据邮箱自动生成不冲突的默认别名。
func DeriveAlias(st *State, preferred, email string) string {
	base := NormalizeAlias(preferred)
	if base == "" && email != "" {
		if idx := strings.IndexByte(email, '@'); idx > 0 {
			base = email[:idx]
		} else {
			base = email
		}
	}
	if base == "" {
		base = "account"
	}
	// 仅保留安全字符，避免终端输入歧义。
	var b strings.Builder
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	clean := b.String()
	if clean == "" {
		clean = "account"
	}
	if FindByAlias(st, clean) == nil {
		return clean
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", clean, i)
		if FindByAlias(st, cand) == nil {
			return cand
		}
	}
	return fmt.Sprintf("%s-%d", clean, time.Now().Unix())
}

// FindByID 按账号 ID 查找。
func FindByID(st *State, id string) *Account {
	if id == "" {
		return nil
	}
	for i := range st.Accounts {
		if st.Accounts[i].ID == id {
			return &st.Accounts[i]
		}
	}
	return nil
}

// FindByAlias 按别名（不区分大小写）查找。
func FindByAlias(st *State, alias string) *Account {
	target := strings.ToLower(strings.TrimSpace(alias))
	if target == "" {
		return nil
	}
	for i := range st.Accounts {
		if strings.ToLower(st.Accounts[i].Alias) == target {
			return &st.Accounts[i]
		}
	}
	return nil
}

// FindByEmail 按邮箱（不区分大小写）查找。
func FindByEmail(st *State, email string) *Account {
	target := NormalizeEmail(email)
	if target == "" {
		return nil
	}
	for i := range st.Accounts {
		if NormalizeEmail(st.Accounts[i].Email) == target {
			return &st.Accounts[i]
		}
	}
	return nil
}

// Resolve 支持按 ID、Alias 或 Email 解析账号。
func Resolve(st *State, query string) *Account {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	if acc := FindByID(st, q); acc != nil {
		return acc
	}
	if acc := FindByAlias(st, q); acc != nil {
		return acc
	}
	return FindByEmail(st, q)
}

// UpsertAccount 新增或更新账号，校验别名与邮箱唯一性。
func UpsertAccount(st *State, acc Account) (*Account, error) {
	acc.Alias = NormalizeAlias(acc.Alias)
	acc.Email = NormalizeEmail(acc.Email)
	if acc.ID == "" {
		id, err := NewAccountID()
		if err != nil {
			return nil, err
		}
		acc.ID = id
	}
	now := time.Now().UTC()
	if acc.CreatedAt.IsZero() {
		acc.CreatedAt = now
	}
	acc.UpdatedAt = now

	for i := range st.Accounts {
		if st.Accounts[i].ID == acc.ID {
			continue
		}
		if strings.EqualFold(st.Accounts[i].Alias, acc.Alias) {
			return nil, fmt.Errorf("%w: %s", ErrAliasExists, acc.Alias)
		}
		if acc.Email != "" && NormalizeEmail(st.Accounts[i].Email) == acc.Email {
			return nil, fmt.Errorf("%w: %s", ErrEmailExists, acc.Email)
		}
	}

	for i := range st.Accounts {
		if st.Accounts[i].ID == acc.ID {
			st.Accounts[i] = acc
			return &st.Accounts[i], nil
		}
	}
	st.Accounts = append(st.Accounts, acc)
	return &st.Accounts[len(st.Accounts)-1], nil
}

// RecordSwitch 更新激活账号并记录该账号切换历史与全局切号时间线。
func RecordSwitch(st *State, targetID, reason string, at time.Time) (*Account, error) {
	acc := FindByID(st, targetID)
	if acc == nil {
		return nil, ErrAccountNotFound
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	prevID := st.ActiveAccountID
	st.ActiveAccountID = acc.ID
	acc.SwitchHistory = append(acc.SwitchHistory, at)
	if len(acc.SwitchHistory) > maxSwitchHistoryEach {
		acc.SwitchHistory = acc.SwitchHistory[len(acc.SwitchHistory)-maxSwitchHistoryEach:]
	}
	acc.UpdatedAt = at

	st.SwitchLog = append(st.SwitchLog, SwitchEvent{
		At:      at,
		FromID:  prevID,
		ToID:    acc.ID,
		ToAlias: acc.Alias,
		ToEmail: acc.Email,
		Reason:  reason,
	})
	if len(st.SwitchLog) > maxGlobalSwitchLog {
		st.SwitchLog = st.SwitchLog[len(st.SwitchLog)-maxGlobalSwitchLog:]
	}
	return acc, nil
}

// RecentSwitchCount 统计指定窗口内发生了多少次不同账号之间的切换（用于高频切换护栏）。
func RecentSwitchCount(st *State, window time.Duration, now time.Time) int {
	if window <= 0 {
		return 0
	}
	cutoff := now.Add(-window)
	count := 0
	for i := len(st.SwitchLog) - 1; i >= 0; i-- {
		ev := st.SwitchLog[i]
		if ev.At.Before(cutoff) {
			break
		}
		if ev.FromID != "" && ev.FromID != ev.ToID {
			count++
		}
	}
	return count
}

// RemoveAccount 从状态中移除指定账号。
func RemoveAccount(st *State, id string) (*Account, error) {
	idx := -1
	for i := range st.Accounts {
		if st.Accounts[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, ErrAccountNotFound
	}
	removed := st.Accounts[idx]
	st.Accounts = append(st.Accounts[:idx], st.Accounts[idx+1:]...)
	if st.ActiveAccountID == id {
		st.ActiveAccountID = ""
	}
	return &removed, nil
}

// ParseBestStrategy 解析并校验选号策略名称，空字符串回退默认策略（reset）。
func ParseBestStrategy(raw string, fallback BestStrategy) (BestStrategy, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		if fallback != "" {
			return fallback, nil
		}
		return StrategyReset, nil
	}
	switch BestStrategy(s) {
	case StrategyReset, StrategyReset5h, StrategyMost, StrategyWeekly:
		return BestStrategy(s), nil
	default:
		return "", fmt.Errorf("不支持的选号策略 %q，可选值: reset（默认，最快周重置优先）、reset-5h（最快5h重置）、most（最充裕）、weekly（每周余量拉平）", raw)
	}
}

// RankBestAccounts 使用状态默认策略（默认 reset）按本地缓存排序推荐账号。
func RankBestAccounts(st *State, now time.Time) []BestCandidate {
	strat := st.Settings.BestStrategy
	if strat == "" {
		strat = StrategyReset
	}
	return RankBestAccountsWithStrategy(st, strat, now)
}

// RankBestAccountsWithStrategy 仅基于本地缓存额度按指定策略排序推荐账号（绝不发起网络请求）。
func RankBestAccountsWithStrategy(st *State, strategy BestStrategy, now time.Time) []BestCandidate {
	if strategy == "" {
		strategy = StrategyReset
	}
	candidates := make([]BestCandidate, 0, len(st.Accounts))
	for _, acc := range st.Accounts {
		if !acc.SignedIn {
			continue
		}
		fiveH, weekly, isShared := acc.PrimaryBuckets()
		c := BestCandidate{
			Account:     acc,
			Strategy:    strategy,
			FiveHourPct: -1,
			WeeklyPct:   -1,
			IsActive:    acc.ID == st.ActiveAccountID,
		}
		switch {
		case isShared:
			if strategy == StrategyReset || strategy == StrategyReset5h {
				// reset 策略下，优先把正在倒计时的个人号用完，再考虑无重置窗口的共享号。
				c.Score = 300
				c.Reason = "共享/企业额度（无重置倒计时窗口）"
			} else {
				c.Score = 900
				c.Reason = "共享/企业额度（无 5h 限额）"
			}
		case fiveH != nil || weekly != nil:
			f5 := 1.0
			if fiveH != nil {
				f5 = clamp01(fiveH.RemainingFraction)
				c.FiveHourPct = fractionToPct(f5)
			}
			f7 := 1.0
			if weekly != nil {
				f7 = clamp01(weekly.RemainingFraction)
				c.WeeklyPct = fractionToPct(f7)
			}
			exhausted := (fiveH != nil && f5 <= 0.001) || (weekly != nil && f7 <= 0.001)
			if exhausted {
				c.Score = 10 + soonestResetBonus(fiveH, weekly, now)
				c.Reason = "缓存显示额度已耗尽"
				break
			}

			switch strategy {
			case StrategyReset:
				c.Score, c.Reason = scoreBySoonestWeeklyReset(fiveH, weekly, f5, f7, c.FiveHourPct, c.WeeklyPct, now)
			case StrategyReset5h:
				c.Score, c.Reason = scoreBySoonest5hReset(fiveH, weekly, f5, f7, c.FiveHourPct, c.WeeklyPct, now)
			case StrategyWeekly:
				c.Score = 100 + f7*700 + f5*200 + soonestResetBonus(fiveH, weekly, now)
				c.Reason = fmt.Sprintf("周余量优先: 7d %d%% / 5h %d%%", maxInt(c.WeeklyPct, 0), maxInt(c.FiveHourPct, 0))
			default: // StrategyMost
				c.Score = 100 + f5*600 + f7*300 + soonestResetBonus(fiveH, weekly, now)
				c.Reason = fmt.Sprintf("最充裕优先: 5h %d%% / 7d %d%%", maxInt(c.FiveHourPct, 0), maxInt(c.WeeklyPct, 0))
			}
		default:
			c.Score = 50
			c.Reason = "尚未查询过额度缓存"
		}
		candidates = append(candidates, c)
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if math.Abs(candidates[i].Score-candidates[j].Score) > 0.0001 {
			return candidates[i].Score > candidates[j].Score
		}
		return candidates[i].Account.Alias < candidates[j].Account.Alias
	})
	return candidates
}

// scoreBySoonestWeeklyReset 实现默认策略：“在可用前提下，优先使用最快周重置（7d）的账号”，
// 最大限度把即将过期的周额度用完；无 7d 未来倒计时时退回到 5h 倒计时，最后是未开倒计时的满血备用号。
func scoreBySoonestWeeklyReset(fiveH, weekly *QuotaBucket, f5, f7 float64, pct5, pct7 int, now time.Time) (float64, string) {
	if d, ok := futureResetDuration(weekly, now); ok {
		hrs := d.Hours()
		if hrs > 168 {
			hrs = 168
		}
		// 基础 600 + 周重置紧迫度 0~350（越早重置越高）+ 5h 倒计时/余量极小微调 0~3
		tieBreak := f5*1.5 + f7*0.5
		if d5, ok5 := futureResetDuration(fiveH, now); ok5 {
			h5 := d5.Hours()
			if h5 > 5 {
				h5 = 5
			}
			tieBreak += 1.0 * (1.0 - h5/5.0)
		}
		score := 600 + 350*(1.0-hrs/168.0) + tieBreak
		return score, fmt.Sprintf("7d 约 %s 后重置（5h %d%% / 7d %d%%）", shortDuration(d), maxInt(pct5, 0), maxInt(pct7, 0))
	}
	if d, ok := futureResetDuration(fiveH, now); ok {
		hrs := d.Hours()
		if hrs > 5 {
			hrs = 5
		}
		score := 400 + 150*(1.0-hrs/5.0) + f5*2 + f7*1
		return score, fmt.Sprintf("5h 约 %s 后重置（无 7d 倒计时，5h %d%% / 7d %d%%）", shortDuration(d), maxInt(pct5, 0), maxInt(pct7, 0))
	}
	score := 150 + f5*80 + f7*40
	if hasPastReset(weekly, now) || hasPastReset(fiveH, now) {
		return score, fmt.Sprintf("缓存重置点已过（建议刷新，5h %d%% / 7d %d%%）", maxInt(pct5, 0), maxInt(pct7, 0))
	}
	return score, fmt.Sprintf("尚未开始周重置倒计时（5h %d%% / 7d %d%%）", maxInt(pct5, 0), maxInt(pct7, 0))
}

// scoreBySoonest5hReset 实现 reset-5h 策略：在可用前提下，优先使用 5h 窗口最快重置的账号。
func scoreBySoonest5hReset(fiveH, weekly *QuotaBucket, f5, f7 float64, pct5, pct7 int, now time.Time) (float64, string) {
	if d, ok := futureResetDuration(fiveH, now); ok {
		hrs := d.Hours()
		if hrs > 5 {
			hrs = 5
		}
		score := 600 + 350*(1.0-hrs/5.0) + f5*2 + f7*1
		return score, fmt.Sprintf("5h 约 %s 后重置（余 %d%% / 7d %d%%）", shortDuration(d), maxInt(pct5, 0), maxInt(pct7, 0))
	}
	if d, ok := futureResetDuration(weekly, now); ok {
		hrs := d.Hours()
		if hrs > 168 {
			hrs = 168
		}
		score := 400 + 180*(1.0-hrs/168.0) + f5*2 + f7*1
		return score, fmt.Sprintf("7d 约 %s 后重置（5h %d%% / 7d %d%%）", shortDuration(d), maxInt(pct5, 0), maxInt(pct7, 0))
	}
	score := 150 + f5*80 + f7*40
	if hasPastReset(fiveH, now) || hasPastReset(weekly, now) {
		return score, fmt.Sprintf("缓存重置点已过（建议刷新，5h %d%% / 7d %d%%）", maxInt(pct5, 0), maxInt(pct7, 0))
	}
	return score, fmt.Sprintf("尚未开始重置倒计时（5h %d%% / 7d %d%%）", maxInt(pct5, 0), maxInt(pct7, 0))
}

func futureResetDuration(b *QuotaBucket, now time.Time) (time.Duration, bool) {
	if b == nil || strings.TrimSpace(b.ResetTime) == "" {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339, b.ResetTime)
	if err != nil {
		return 0, false
	}
	d := t.Sub(now)
	if d <= 0 {
		return 0, false
	}
	return d, true
}

func hasPastReset(b *QuotaBucket, now time.Time) bool {
	if b == nil || strings.TrimSpace(b.ResetTime) == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, b.ResetTime)
	if err != nil {
		return false
	}
	return !t.After(now)
}

func shortDuration(d time.Duration) string {
	if d.Hours() >= 24 {
		days := int(d.Hours()) / 24
		hrs := int(d.Hours()) % 24
		return fmt.Sprintf("%dd%dh", days, hrs)
	}
	hrs := int(d.Hours())
	mins := int(d.Minutes()) % 60
	if hrs > 0 {
		return fmt.Sprintf("%dh%dm", hrs, mins)
	}
	if mins < 1 {
		return "<1m"
	}
	return fmt.Sprintf("%dm", mins)
}

func soonestResetBonus(fiveH, weekly *QuotaBucket, now time.Time) float64 {
	var bestDur time.Duration
	found := false
	for _, b := range []*QuotaBucket{fiveH, weekly} {
		if b == nil || b.ResetTime == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, b.ResetTime)
		if err != nil {
			continue
		}
		d := t.Sub(now)
		if d < 0 {
			d = 0
		}
		if !found || d < bestDur {
			bestDur = d
			found = true
		}
	}
	if !found {
		return 0
	}
	// 越早重置加分越高（最高 5 分，避免压过余量本身）。
	hours := bestDur.Hours()
	if hours > 168 {
		hours = 168
	}
	return 5.0 * (1.0 - hours/168.0)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func fractionToPct(v float64) int {
	return int(math.Round(clamp01(v) * 100))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agyctl-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
