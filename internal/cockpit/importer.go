package cockpit

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// Entry 表示从 Cockpit Tool 本地索引库安全提取的一条账号清单记录（不含任何 Token）。
type Entry struct {
	AccountID string
	Email     string
	Name      string
	PlanType  string
	LastUsed  int64
}

// DefaultDBPath 返回 Cockpit Tool 默认的 Antigravity 账号索引 SQLite 路径。
func DefaultDBPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".antigravity_cockpit", "antigravity_accounts.sqlite"), nil
}

// ReadAccountList 仅以只读方式读取 Cockpit Tool 的账号名单（邮箱、备注、套餐类型）。
// 严格遵循安全模式：绝不读取或解密 secure-account-storage.key 或 accounts/*.json 凭证文件。
func ReadAccountList(dbPath string) ([]Entry, error) {
	if strings.TrimSpace(dbPath) == "" {
		var err error
		dbPath, err = DefaultDBPath()
		if err != nil {
			return nil, err
		}
	}
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("未找到 Cockpit 账号索引文件: %s", dbPath)
		}
		return nil, err
	}

	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(3000)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open cockpit sqlite: %w", err)
	}
	defer db.Close()

	const query = `
		SELECT account_id, email, COALESCE(name, ''), COALESCE(plan_type, ''), COALESCE(last_used, 0)
		FROM summaries
		WHERE TRIM(email) <> ''
		ORDER BY position ASC, created_at ASC
	`
	rows, err := db.Query(query)
	if err != nil {
		return nil, fmt.Errorf("query cockpit summaries: %w", err)
	}
	defer rows.Close()

	seen := make(map[string]struct{})
	var entries []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.AccountID, &e.Email, &e.Name, &e.PlanType, &e.LastUsed); err != nil {
			return nil, fmt.Errorf("scan cockpit row: %w", err)
		}
		e.Email = strings.ToLower(strings.TrimSpace(e.Email))
		e.Name = strings.TrimSpace(e.Name)
		e.PlanType = strings.TrimSpace(e.PlanType)
		if e.Email == "" {
			continue
		}
		if _, dup := seen[e.Email]; dup {
			continue
		}
		seen[e.Email] = struct{}{}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}
