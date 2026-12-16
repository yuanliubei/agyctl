package profile

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// UnifiedOAuthTokenFileName 是新版 agy (1.5+) 在独立隔离目录保存登录态的文件名。
	UnifiedOAuthTokenFileName = "antigravity-oauth-token-unified"
	// OAuthTokenFileName 是旧版 agy 在文件存储模式下保存登录态的文件名。
	OAuthTokenFileName = "jetski-standalone-oauth-token"
	maxCredentialBytes = 64 * 1024
)

// sharedCLIDirs 为跨账号共享的对话与产物目录，切号后无缝继续同一会话。
var sharedCLIDirs = []string{"conversations", "brain", "implicit"}

// credentialNamePattern 屏蔽真实 ~/.gemini 根目录中任何可能包含系统登录凭证或会话锁的文件。
var credentialNamePattern = regexp.MustCompile(`(?i)(auth|token|cred|oauth|keyring|secret|account|session)`)

// HealthReport 描述单个账号隔离目录的健康状态。
type HealthReport struct {
	ProfileHomeExists bool
	GeminiIsolated    bool
	CLIIsolated       bool
	SharedDirsOK      bool
	TokenFilePresent  bool
	TokenFilePath     string
	Issues            []string
}

// Manager 负责为每个账号创建、同步、体检和安全清理隔离 HOME。
type Manager struct {
	RealHome string
}

// NewManager 使用当前用户的真实 HOME 创建隔离目录管理器。
func NewManager() (*Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve real home: %w", err)
	}
	return &Manager{RealHome: home}, nil
}

func (m *Manager) realGeminiDir() string   { return filepath.Join(m.RealHome, ".gemini") }
func (m *Manager) realCLIDir() string      { return filepath.Join(m.realGeminiDir(), "antigravity-cli") }
func (m *Manager) realSettingsPath() string { return filepath.Join(m.realCLIDir(), "settings.json") }

// Ensure 同步账号的隔离 HOME：
// 1) 顶层软链镜像真实 HOME（跳过 .gemini），让 git/ssh/工具链照常工作；
// 2) 独立创建 .gemini（跳过 antigravity-cli 及任何系统凭证文件）；
// 3) 独立创建 .gemini/antigravity-cli，并将 conversations/brain/implicit 软链回真实目录；
// 4) 原子复制 settings.json，避免并发写冲突。
func (m *Manager) Ensure(profileHome string) error {
	if err := ensureRealDir(filepath.Dir(profileHome)); err != nil {
		return err
	}
	if err := ensureRealDir(profileHome); err != nil {
		return err
	}
	if err := mirrorDir(m.RealHome, profileHome, func(name string) bool {
		return name == ".gemini"
	}); err != nil {
		return fmt.Errorf("mirror home entries: %w", err)
	}

	profileGemini := filepath.Join(profileHome, ".gemini")
	if err := ensureRealDir(profileGemini); err != nil {
		return err
	}
	if err := mirrorDir(m.realGeminiDir(), profileGemini, func(name string) bool {
		return name == "antigravity-cli" || credentialNamePattern.MatchString(name)
	}); err != nil {
		return fmt.Errorf("mirror .gemini entries: %w", err)
	}

	profileCLI := filepath.Join(profileGemini, "antigravity-cli")
	if err := ensureRealDir(profileCLI); err != nil {
		return err
	}
	for _, dirName := range sharedCLIDirs {
		target := filepath.Join(m.realCLIDir(), dirName)
		if err := os.MkdirAll(target, 0o700); err != nil {
			return fmt.Errorf("ensure real shared dir %s: %w", dirName, err)
		}
		if err := ensureSymlink(filepath.Join(profileCLI, dirName), target); err != nil {
			return fmt.Errorf("link shared dir %s: %w", dirName, err)
		}
	}

	if err := syncSettingsFile(m.realSettingsPath(), filepath.Join(profileCLI, "settings.json")); err != nil {
		return fmt.Errorf("sync settings.json: %w", err)
	}
	return nil
}

// FindTokenFile 检查隔离 profile 中是否存在非符号链接的真实凭证文件（兼容新版 unified 与旧版 jetski 文件名）。
func FindTokenFile(profileHome string) (string, bool) {
	candidates := []string{
		filepath.Join(profileHome, ".gemini", "antigravity-cli", UnifiedOAuthTokenFileName),
		filepath.Join(profileHome, ".gemini", "antigravity-cli", OAuthTokenFileName),
		filepath.Join(profileHome, ".gemini", UnifiedOAuthTokenFileName),
		filepath.Join(profileHome, ".gemini", OAuthTokenFileName),
	}
	for _, p := range candidates {
		info, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > 0 && info.Size() <= maxCredentialBytes {
			return p, true
		}
	}
	return "", false
}

// Identity 仅包含从本地隔离凭证中提取的非敏感身份元信息（不含任何 Token）。
type Identity struct {
	Email           string
	TierDisplayName string
}

// ExtractIdentity 从隔离 profile 的真实凭证文件中提取邮箱与套餐显示名，读取后立即清零内存缓冲区。
// 不记录、不返回、不保存任何 OAuth token 字段。
func ExtractIdentity(profileHome string) (Identity, error) {
	tokenPath, ok := FindTokenFile(profileHome)
	if !ok {
		return Identity{}, nil
	}
	f, err := os.Open(tokenPath)
	if err != nil {
		return Identity{}, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxCredentialBytes+1))
	if err != nil {
		return Identity{}, err
	}
	defer zeroBytes(data)

	if len(data) == 0 || len(data) > maxCredentialBytes {
		return Identity{}, nil
	}
	return extractIdentityFromJSONBytes(data, false), nil
}

// ExtractEmail 仅从隔离 profile 的真实凭证文件中提取邮箱，读取后立即清零内存缓冲区。
func ExtractEmail(profileHome string) (string, error) {
	id, err := ExtractIdentity(profileHome)
	return id.Email, err
}

func extractIdentityFromJSONBytes(buf []byte, nested bool) Identity {
	var raw map[string]any
	if err := json.Unmarshal(buf, &raw); err != nil {
		return Identity{}
	}
	var out Identity
	if v, ok := raw["id_token_email"].(string); ok {
		out.Email = sanitizeEmail(v)
	}
	if v, ok := raw["tier_display_name"].(string); ok {
		out.TierDisplayName = strings.TrimSpace(v)
	}
	if out.Email != "" || nested {
		return out
	}
	if encoded, ok := raw["token"].(string); ok && encoded != "" {
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err == nil {
			defer zeroBytes(decoded)
			inner := extractIdentityFromJSONBytes(decoded, true)
			if out.Email == "" {
				out.Email = inner.Email
			}
			if out.TierDisplayName == "" {
				out.TierDisplayName = inner.TierDisplayName
			}
		}
	}
	return out
}

func sanitizeEmail(s string) string {
	email := strings.ToLower(strings.TrimSpace(s))
	if len(email) == 0 || len(email) > 254 {
		return ""
	}
	at := strings.IndexByte(email, '@')
	if at <= 0 || at >= len(email)-1 {
		return ""
	}
	if !strings.Contains(email[at+1:], ".") || strings.ContainsAny(email, " \t\r\n\"<>:") {
		return ""
	}
	return email
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// CheckHealth 校验隔离目录结构和软链是否完整，防止误把真实 .gemini 暴露给隔离账号。
func (m *Manager) CheckHealth(profileHome string) HealthReport {
	r := HealthReport{}
	if st, err := os.Lstat(profileHome); err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0 {
		r.ProfileHomeExists = true
	} else {
		r.Issues = append(r.Issues, "profile home 目录不存在或不是真实目录")
		return r
	}

	gDir := filepath.Join(profileHome, ".gemini")
	if st, err := os.Lstat(gDir); err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0 {
		r.GeminiIsolated = true
	} else {
		r.Issues = append(r.Issues, ".gemini 未隔离（不是真实目录）")
	}

	cDir := filepath.Join(gDir, "antigravity-cli")
	if st, err := os.Lstat(cDir); err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0 {
		r.CLIIsolated = true
	} else {
		r.Issues = append(r.Issues, ".gemini/antigravity-cli 未隔离")
	}

	r.SharedDirsOK = true
	for _, name := range sharedCLIDirs {
		linkPath := filepath.Join(cDir, name)
		expected := filepath.Join(m.realCLIDir(), name)
		target, err := os.Readlink(linkPath)
		if err != nil || target != expected {
			r.SharedDirsOK = false
			r.Issues = append(r.Issues, fmt.Sprintf("共享目录软链异常: %s", name))
		}
	}

	if tp, ok := FindTokenFile(profileHome); ok {
		r.TokenFilePresent = true
		r.TokenFilePath = tp
	} else {
		r.Issues = append(r.Issues, "未找到独立文件凭证（需重新 agyctl login）")
	}
	return r
}

// SafeRemove 仅删除 profileRoot 目录本身及其内部真实文件/符号链接，绝不跟随软链删除真实 HOME 内容。
func SafeRemove(profileRoot string) error {
	info, err := os.Lstat(profileRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return os.Remove(profileRoot)
	}
	// os.RemoveAll 在 POSIX 下不会跟随目录软链进入目标目录，只会 unlink 软链本身。
	return os.RemoveAll(profileRoot)
}

func ensureRealDir(dir string) error {
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(dir); err != nil {
				return err
			}
		} else if info.IsDir() {
			return nil
		} else {
			return fmt.Errorf("%s exists and is not a directory", dir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.MkdirAll(dir, 0o700)
}

func ensureSymlink(linkPath, target string) error {
	info, err := os.Lstat(linkPath)
	if err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			// 保留用户在隔离目录中真实创建的文件或目录，不覆盖。
			return nil
		}
		existing, readErr := os.Readlink(linkPath)
		if readErr == nil && existing == target {
			return nil
		}
		if err := os.Remove(linkPath); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Symlink(target, linkPath)
}

func mirrorDir(srcDir, dstDir string, skip func(name string) bool) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	keep := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if skip(name) {
			continue
		}
		keep[name] = struct{}{}
		if err := ensureSymlink(filepath.Join(dstDir, name), filepath.Join(srcDir, name)); err != nil {
			return err
		}
	}
	// 清理失效的旧软链。
	dstEntries, err := os.ReadDir(dstDir)
	if err != nil {
		return nil
	}
	for _, entry := range dstEntries {
		if entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		if _, ok := keep[entry.Name()]; ok {
			continue
		}
		linkPath := filepath.Join(dstDir, entry.Name())
		target, err := os.Readlink(linkPath)
		if err == nil && filepath.Dir(target) == srcDir {
			_ = os.Remove(linkPath)
		}
	}
	return nil
}

func syncSettingsFile(srcPath, dstPath string) error {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if existing, err := os.ReadFile(dstPath); err == nil && string(existing) == string(data) {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".settings-*.tmp")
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
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
