package cockpit

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestReadAccountListSafeMode(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "antigravity_accounts.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE summaries (
			source INTEGER NOT NULL, position INTEGER NOT NULL,
			account_id TEXT NOT NULL, email TEXT NOT NULL, name TEXT,
			created_at INTEGER NOT NULL, last_used INTEGER NOT NULL,
			plan_type TEXT, PRIMARY KEY(source,position)
		);
		INSERT INTO summaries VALUES (1, 0, 'id1', 'Alice@Example.com', 'Work', 100, 200, 'PRO');
		INSERT INTO summaries VALUES (1, 1, 'id2', 'alice@example.com', 'Dup', 101, 201, 'PRO');
		INSERT INTO summaries VALUES (1, 2, 'id3', 'bob@example.com', '', 102, 202, 'ULTRA');
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	entries, err := ReadAccountList(dbPath)
	if err != nil {
		t.Fatalf("ReadAccountList: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 deduplicated entries, got %d", len(entries))
	}
	if entries[0].Email != "alice@example.com" || entries[0].Name != "Work" || entries[1].Email != "bob@example.com" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}
