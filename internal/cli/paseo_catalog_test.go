package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"agyctl/internal/store"
)

func TestSyncPaseoCatalogFollowsActiveAccount(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PASEO_HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "paseo"), []byte("#!/bin/sh\n[ \"$1\" = reload ] && [ \"$3\" = \"$PASEO_HOME\" ] || exit 1\necho '{}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.json")
	cfg := []byte(`{
		"pluginsEnabled": true,
		"plugins": {"agyctl-bridge": {"enabled": true}, "better-paseo-antigravity": {"enabled": true}},
		"agents": {"providers": {
			"better-paseo-antigravity": {"env": {"CUSTOM_VALUE": "keep"}, "shownModels": ["gemini-4-neon"]},
			"codex": {"enabled": true},
			"better-paseo-antigravity-work": {"env": {"HOME": "/other"}}
		}}
	}`)
	if err := os.WriteFile(configPath, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "agyctl"))
	if err != nil {
		t.Fatal(err)
	}
	state := &store.State{Accounts: []store.Account{
		{ID: "a", Alias: "first", SignedIn: true},
		{ID: "b", Alias: "second", SignedIn: true},
	}}
	for _, acc := range state.Accounts {
		state.ActiveAccountID = acc.ID
		if err := db.Save(state); err != nil {
			t.Fatal(err)
		}
		synced, err := syncPaseoCatalog(t.Context(), db)
		if err != nil || !synced {
			t.Fatalf("同步 %s: synced=%v err=%v", acc.ID, synced, err)
		}
		data, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Agents struct {
				Providers map[string]struct {
					Env         map[string]string `json:"env"`
					Enabled     bool              `json:"enabled"`
					ShownModels []string          `json:"shownModels"`
				} `json:"providers"`
			} `json:"agents"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		providers := result.Agents.Providers
		provider := providers[betterAntigravityProvider]
		wantHome := db.ProfileHome(acc.ID)
		if provider.Env["HOME"] != wantHome ||
			provider.Env["ANTIGRAVITY_HOME"] != filepath.Join(wantHome, ".gemini", "antigravity-cli") ||
			provider.Env["AGY_CLI_FORCE_FILE_TOKEN_STORAGE"] != "1" ||
			provider.Env["CUSTOM_VALUE"] != "keep" || len(provider.ShownModels) != 1 ||
			!providers["codex"].Enabled || providers["better-paseo-antigravity-work"].Env["HOME"] != "/other" {
			t.Fatalf("供应商配置异常：%+v", providers)
		}
	}
}
