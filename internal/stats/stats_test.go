package stats

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"agyctl/internal/store"

	_ "modernc.org/sqlite"
)

func TestCollectStatsBySwitchTimeline(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	_, err = db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			step_count INTEGER NOT NULL DEFAULT 0,
			last_modified_time DATETIME NOT NULL,
			parent_conversation_id TEXT NOT NULL DEFAULT ''
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO conversation_summaries VALUES ('c1', 12, ?, '')`, now.Add(-3*time.Hour).Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO conversation_summaries VALUES ('c2', 20, ?, '')`, now.Add(-1*time.Hour).Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	// 子代理记录不应被重复统计
	_, err = db.Exec(`INSERT INTO conversation_summaries VALUES ('c2-sub', 8, ?, 'c2')`, now.Add(-50*time.Minute).Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	st := &store.State{
		SwitchLog: []store.SwitchEvent{
			{At: now.Add(-4 * time.Hour), ToID: "a1", ToAlias: "pro1"},
			{At: now.Add(-2 * time.Hour), ToID: "a2", ToAlias: "pro2"},
		},
	}

	rep, err := Collect(dbPath, st, 7, "", now)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if rep.TotalConversations != 2 || rep.TotalSteps != 32 {
		t.Fatalf("unexpected totals: %+v", rep)
	}
	if len(rep.ByAccount) != 2 || rep.ByAccount[0].Account != "pro2" || rep.ByAccount[0].Steps != 20 {
		t.Fatalf("unexpected by_account: %+v", rep.ByAccount)
	}
}
