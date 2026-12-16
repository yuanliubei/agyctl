package profile

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestProfileIsolationAndEmailExtraction(t *testing.T) {
	realHome := t.TempDir()
	// 构造模拟真实 HOME、系统凭证与统一会话锁文件
	if err := os.WriteFile(filepath.Join(realHome, ".gitconfig"), []byte("[user]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	realGemini := filepath.Join(realHome, ".gemini")
	realCLI := filepath.Join(realGemini, "antigravity-cli")
	if err := os.MkdirAll(realCLI, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realGemini, OAuthTokenFileName), []byte(`{"id_token_email":"system@example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realGemini, "antigravity-unified-session"), []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realCLI, "settings.json"), []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{RealHome: realHome}
	profileRoot := filepath.Join(t.TempDir(), "acct_test")
	profileHome := filepath.Join(profileRoot, "home")

	if err := mgr.Ensure(profileHome); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	// 系统 token 与 unified-session 绝不能被软链进隔离目录
	if _, ok := FindTokenFile(profileHome); ok {
		t.Fatal("system token leaked into isolated profile")
	}
	if _, err := os.Lstat(filepath.Join(profileHome, ".gemini", "antigravity-unified-session")); err == nil {
		t.Fatal("antigravity-unified-session should not be mirrored into isolated profile")
	}

	// 1. 测试新版 unified token 文件（antigravity-oauth-token-unified）
	unifiedPath := filepath.Join(profileHome, ".gemini", "antigravity-cli", UnifiedOAuthTokenFileName)
	if err := os.WriteFile(unifiedPath, []byte(`{"id_token_email":"Pro.User@Gmail.com","tier_display_name":"Google AI Pro","unified":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := ExtractIdentity(profileHome)
	if err != nil {
		t.Fatalf("ExtractIdentity unified: %v", err)
	}
	if id.Email != "pro.user@gmail.com" || id.TierDisplayName != "Google AI Pro" {
		t.Fatalf("unexpected unified identity: %+v", id)
	}

	// 2. 删除 unified 后测试旧版嵌套 base64 jetski token
	if err := os.Remove(unifiedPath); err != nil {
		t.Fatal(err)
	}
	nested := base64.StdEncoding.EncodeToString([]byte(`{"id_token_email":"Isolated.User@Gmail.com","access_token":"secret"}`))
	if err := os.WriteFile(filepath.Join(profileHome, ".gemini", OAuthTokenFileName), []byte(`{"token":"`+nested+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	email, err := ExtractEmail(profileHome)
	if err != nil {
		t.Fatalf("ExtractEmail: %v", err)
	}
	if email != "isolated.user@gmail.com" {
		t.Fatalf("unexpected email: %q", email)
	}

	hr := mgr.CheckHealth(profileHome)
	if len(hr.Issues) != 0 || !hr.TokenFilePresent || !hr.SharedDirsOK {
		t.Fatalf("expected healthy profile, got %+v", hr)
	}

	// SafeRemove 必须只删 profileRoot，绝不影响 realHome 里的文件
	if err := SafeRemove(profileRoot); err != nil {
		t.Fatalf("SafeRemove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(realHome, ".gitconfig")); err != nil {
		t.Fatalf("real .gitconfig should remain untouched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(realCLI, "conversations")); err != nil {
		t.Fatalf("real shared conversations dir should remain untouched: %v", err)
	}
}
