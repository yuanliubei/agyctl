package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agyctl/internal/store"
)

func TestUsageCachesSelectedAccount(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	db, err := store.Open(filepath.Join(dir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	st := &store.State{ActiveAccountID: "a", Accounts: []store.Account{
		{ID: "a", Alias: "first", SignedIn: true}, {ID: "b", Alias: "second", SignedIn: true},
	}}
	if err := db.Save(st); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "agy")
	t.Setenv("AGYCTL_AGY_BIN", bin)
	t.Setenv("CALLS", filepath.Join(dir, "calls"))
	t.Setenv("EXPECTED_HOME", db.ProfileHome("b"))
	script := `#!/bin/sh
[ "$HOME" = "$EXPECTED_HOME" ] && [ "$*" = "usage --json" ] || exit 2
echo call >> "$CALLS"
echo "$REPLY_JSON"
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(reply string, args ...string) (string, error) {
		t.Setenv("REPLY_JSON", reply)
		root := NewRootCmd()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(append([]string{"--home", db.RootDir, "usage", "second"}, args...))
		err := root.Execute()
		return out.String(), err
	}
	reply := `{"status":"SUCCESS","response":"Gemini 42%","command":{"data":{"groups":[{"name":"Gemini","buckets":[{"window":"5h","remaining_fraction":0.42}]}]}}}`
	out, err := run(reply, "--json")
	if err != nil || strings.TrimSpace(out) != reply {
		t.Fatalf("usage: %s %v", out, err)
	}
	calls, err := os.ReadFile(os.Getenv("CALLS"))
	if err != nil || string(calls) != "call\n" {
		t.Fatalf("calls: %q %v", calls, err)
	}
	loaded, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	acc := store.FindByID(loaded, "b")
	if loaded.ActiveAccountID != "a" || loaded.Accounts[0].Quota != nil || acc.Quota == nil || acc.LastQuotaAt == nil || !acc.LastQuotaAt.Equal(acc.Quota.FetchedAt) || acc.Quota.Groups[0].Buckets[0].RemainingFraction != 0.42 {
		t.Fatal("额度未正确写入选中账号")
	}
	if _, err := run(`{"status":"SUCCESS"}`); err == nil {
		t.Fatal("空结果应该报错")
	}
	after, err := db.Load()
	if err != nil {
		t.Fatal(err)
	}
	saved := store.FindByID(after, "b")
	if saved.Quota == nil || saved.Quota.RawSummary != "Gemini 42%" || !saved.LastQuotaAt.Equal(*acc.LastQuotaAt) {
		t.Fatal("失败查询覆盖了旧缓存")
	}
}
