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

// RankBestAccounts 仅基于本地缓存额度排序推荐最优账号（绝不发起网络请求）。
// 排序原则：已登录 > 非零 5h 余量优先 > 5h 余量更高 > 7d 余量更高 > 下次重置更快。
func RankBestAccounts(st *State, now time.Time) []BestCandidate {
	candidates := make([]BestCandidate, 0, len(st.Accounts))
	for _, acc := range st.Accounts {
		if !acc.SignedIn {
			continue
		}
		fiveH, weekly, isShared := acc.PrimaryBuckets()
		c := BestCandidate{
			Account:     acc,
			FiveHourPct: -1,
			WeeklyPct:   -1,
			IsActive:    acc.ID == st.ActiveAccountID,
		}
		switch {
		case isShared:
			// Workspace Team / PAYG 无 5h 消费者限额，默认给高基础分。
			c.Score = 900
			c.Reason = "共享/企业额度（无 5h 限额）"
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
			// 5h 耗尽或 7d 耗尽显著降权；两者皆有余量时以 5h 为主、7d 为辅。
			if (fiveH != nil && f5 <= 0.001) || (weekly != nil && f7 <= 0.001) {
				c.Score = 10 + soonestResetBonus(fiveH, weekly, now)
				c.Reason = "缓存显示额度已耗尽"
			} else {
				c.Score = 100 + f5*600 + f7*300 + soonestResetBonus(fiveH, weekly, now)
				c.Reason = fmt.Sprintf("缓存 5h %d%% / 7d %d%%", maxInt(c.FiveHourPct, 0), maxInt(c.WeeklyPct, 0))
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
