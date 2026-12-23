package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agyctl/internal/agy"
	"agyctl/internal/store"
)

func TestResolveRealBinarySkipsShim(t *testing.T) {
	root := t.TempDir()
	shimDir := filepath.Join(root, "shims")
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(shimDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	shimPath := filepath.Join(shimDir, "agy")
	realPath := filepath.Join(realDir, "agy")
	if err := os.WriteFile(shimPath, []byte(renderAgyShimScript("/usr/local/bin/agyctl", realPath, root)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realPath, []byte("#!/bin/sh\necho real\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AGYCTL_AGY_BIN", "")
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+realDir)

	resolved, err := agy.ResolveRealBinary()
	if err != nil {
		t.Fatalf("ResolveRealBinary failed: %v", err)
	}
	if resolved != realPath {
		t.Fatalf("expected real agy %s, got %s", realPath, resolved)
	}
}

func TestShimRCBlockIdempotent(t *testing.T) {
	rc := filepath.Join(t.TempDir(), ".zshrc")
	if err := os.WriteFile(rc, []byte("export FOO=bar\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := upsertShimRCBlock(rc, "/tmp/agyctl/shims")
	if err != nil || !changed {
		t.Fatalf("first upsert expected changed=true, got changed=%v err=%v", changed, err)
	}
	changed2, err := upsertShimRCBlock(rc, "/tmp/agyctl/shims")
	if err != nil || changed2 {
		t.Fatalf("second upsert expected changed=false, got changed=%v err=%v", changed2, err)
	}
	removed, err := removeShimRCBlock(rc)
	if err != nil || !removed {
		t.Fatalf("remove expected true, got removed=%v err=%v", removed, err)
	}
	raw, _ := os.ReadFile(rc)
	if strings.Contains(string(raw), shimRCStart) || !strings.Contains(string(raw), "export FOO=bar") {
		t.Fatalf("unexpected rc content after remove: %q", string(raw))
	}
}

func TestSyncPaseoCatalogPropagatesAndClearsProxyEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PASEO_HOME", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	fakePaseo := filepath.Join(dir, "paseo")
	if err := os.WriteFile(fakePaseo, []byte("#!/bin/sh\nprintf '{\"restartRequiredPaths\":[],\"overrideControlledPaths\":[]}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{
  "pluginsEnabled": true,
  "plugins": {
    "agyctl-bridge": {"enabled": true},
    "better-paseo-antigravity": {"enabled": true}
  },
  "agents": {
    "providers": {
      "better-paseo-antigravity": {"env": {"CUSTOM": "keep"}}
    }
  }
}`), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(dir, "agyctl"))
	if err != nil {
		t.Fatal(err)
	}
	state, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	state.Accounts = []store.Account{
		{
			ID:       "acct_proxy",
			Alias:    "work",
			SignedIn: true,
			Proxy: &store.ProxyBinding{
				Mode:      store.ProxyModeNode,
				NodeID:    "node_1",
				NodeName:  "US-01",
				LocalPort: 28101,
			},
		},
		{
			ID:       "acct_plain",
			Alias:    "plain",
			SignedIn: true,
		},
	}
	if _, err := store.RecordSwitch(state, "acct_proxy", "test", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(state); err != nil {
		t.Fatal(err)
	}

	if synced, err := syncPaseoCatalog(context.Background(), st); err != nil || !synced {
		t.Fatalf("syncPaseoCatalog (proxy) failed: synced=%v err=%v", synced, err)
	}

	readEnv := func() map[string]string {
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Agents struct {
				Providers map[string]struct {
					Env map[string]string `json:"env"`
				} `json:"providers"`
			} `json:"agents"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Agents.Providers[betterAntigravityProvider].Env
	}

	env := readEnv()
	if env["HTTP_PROXY"] != "http://127.0.0.1:28101" || env["https_proxy"] != "http://127.0.0.1:28101" || env["CUSTOM"] != "keep" {
		t.Fatalf("unexpected synced proxy env: %+v", env)
	}
	if !strings.Contains(env["NO_PROXY"], "127.0.0.1") || !strings.Contains(env["NO_PROXY"], "localhost") {
		t.Fatalf("expected loopback in NO_PROXY: %q", env["NO_PROXY"])
	}

	// 切回无绑定账号后应自动移除 6 个代理变量，并保留 CUSTOM
	if _, err := store.RecordSwitch(state, "acct_plain", "test", time.Now().UTC().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(state); err != nil {
		t.Fatal(err)
	}
	if synced, err := syncPaseoCatalog(context.Background(), st); err != nil || !synced {
		t.Fatalf("syncPaseoCatalog (plain) failed: synced=%v err=%v", synced, err)
	}
	env2 := readEnv()
	if _, has := env2["HTTP_PROXY"]; has {
		t.Fatalf("expected HTTP_PROXY cleared after switching to plain account: %+v", env2)
	}
	if env2["CUSTOM"] != "keep" {
		t.Fatalf("expected custom env preserved: %+v", env2)
	}
}
