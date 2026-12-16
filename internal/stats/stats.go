package stats

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agyctl/internal/store"

	_ "modernc.org/sqlite"
)

// AccountSummary 按账号归属汇总的本地只读活跃度统计（零外网请求）。
type AccountSummary struct {
	Account       string    `json:"account"`
	Conversations int       `json:"conversations"`
	Steps         int       `json:"steps"`
	LastActivity  time.Time `json:"last_activity"`
}

// DaySummary 按日期汇总的本地对话与步数统计。
type DaySummary struct {
	Date          string `json:"date"`
	Conversations int    `json:"conversations"`
	Steps         int    `json:"steps"`
}

// Report 是本地只读用量汇总报告。
type Report struct {
	DBPath             string           `json:"db_path"`
	Days               int              `json:"days"`
	TotalConversations int              `json:"total_conversations"`
	TotalSteps         int              `json:"total_steps"`
	ByAccount          []AccountSummary `json:"by_account"`
	ByDay              []DaySummary     `json:"by_day"`
}

// DefaultSummariesDB 返回 ~/.gemini/antigravity-cli/conversation_summaries.db 路径。
func DefaultSummariesDB() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "conversation_summaries.db"), nil
}

// Collect 只读扫描本地 conversation_summaries.db，并结合 agyctl 的切号时间线归属到对应账号。
func Collect(dbPath string, st *store.State, days int, filterAccount string, now time.Time) (*Report, error) {
	if strings.TrimSpace(dbPath) == "" {
		var err error
		dbPath, err = DefaultSummariesDB()
		if err != nil {
			return nil, err
		}
	}
	if days <= 0 {
		days = 7
	}
	if now.IsZero() {
		now = time.Now()
	}
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("未找到本地对话统计库: %s", dbPath)
		}
		return nil, err
	}

	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(3000)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open conversation summaries db: %w", err)
	}
	defer db.Close()

	cutoff := now.AddDate(0, 0, -days)
	const query = `
		SELECT conversation_id, step_count, last_modified_time, COALESCE(parent_conversation_id, '')
		FROM conversation_summaries
		ORDER BY last_modified_time DESC
	`
	rows, err := db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("query conversation_summaries: %w", err)
	}
	defer rows.Close()

	accountMap := make(map[string]*AccountSummary)
	dayMap := make(map[string]*DaySummary)
	report := &Report{
		DBPath: dbPath,
		Days:   days,
	}

	filterLower := strings.ToLower(strings.TrimSpace(filterAccount))

	for rows.Next() {
		var convID, rawTime, parentID string
		var stepCount int
		if err := rows.Scan(&convID, &stepCount, &rawTime, &parentID); err != nil {
			return nil, err
		}
		// 仅统计顶层主对话（子代理记录不重复计入主对话数）。
		if strings.TrimSpace(parentID) != "" {
			continue
		}
		ts, ok := parseSQLiteTime(rawTime)
		if !ok || ts.Before(cutoff) {
			continue
		}
		owner := attributeAccount(st, ts)
		if filterLower != "" && !strings.EqualFold(owner, filterLower) {
			continue
		}

		report.TotalConversations++
		report.TotalSteps += stepCount

		accEntry, exists := accountMap[owner]
		if !exists {
			accEntry = &AccountSummary{Account: owner}
			accountMap[owner] = accEntry
		}
		accEntry.Conversations++
		accEntry.Steps += stepCount
		if ts.After(accEntry.LastActivity) {
			accEntry.LastActivity = ts
		}

		dayKey := ts.Local().Format("2006-01-02")
		dayEntry, exists := dayMap[dayKey]
		if !exists {
			dayEntry = &DaySummary{Date: dayKey}
			dayMap[dayKey] = dayEntry
		}
		dayEntry.Conversations++
		dayEntry.Steps += stepCount
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for _, v := range accountMap {
		report.ByAccount = append(report.ByAccount, *v)
	}
	sort.Slice(report.ByAccount, func(i, j int) bool {
		if report.ByAccount[i].Steps != report.ByAccount[j].Steps {
			return report.ByAccount[i].Steps > report.ByAccount[j].Steps
		}
		return report.ByAccount[i].Account < report.ByAccount[j].Account
	})

	for _, v := range dayMap {
		report.ByDay = append(report.ByDay, *v)
	}
	sort.Slice(report.ByDay, func(i, j int) bool {
		return report.ByDay[i].Date > report.ByDay[j].Date
	})

	return report, nil
}

// attributeAccount 根据 agyctl 的切号时间线推断某时刻处于活跃状态的账号别名。
func attributeAccount(st *store.State, at time.Time) string {
	if st == nil || len(st.SwitchLog) == 0 {
		if st != nil && st.ActiveAccountID != "" {
			if acc := store.FindByID(st, st.ActiveAccountID); acc != nil {
				return acc.Alias
			}
		}
		return "(历史/未归属)"
	}
	// SwitchLog 按时间升序写入，寻找 <= at 的最近一次切换。
	var matched *store.SwitchEvent
	for i := range st.SwitchLog {
		ev := &st.SwitchLog[i]
		if !ev.At.After(at) {
			matched = ev
		} else {
			break
		}
	}
	if matched == nil {
		return "(切号记录前)"
	}
	if matched.ToAlias != "" {
		return matched.ToAlias
	}
	if matched.ToEmail != "" {
		return matched.ToEmail
	}
	return matched.ToID
}

func parseSQLiteTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
