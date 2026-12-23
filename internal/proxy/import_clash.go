package proxy

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type clashProfilesIndex struct {
	Current string              `yaml:"current"`
	Items   []clashProfileEntry `yaml:"items"`
}

type clashProfileEntry struct {
	UID  string `yaml:"uid"`
	Type string `yaml:"type"`
	Name string `yaml:"name"`
	File string `yaml:"file"`
}

type clashYAMLDoc struct {
	Proxies []map[string]any `yaml:"proxies"`
}

// DiscoverClashSources 自动发现本机 Clash Verge / Mihomo Party / ClashX 的配置文件，无需用户手填路径。
func DiscoverClashSources(homeDir string) ([]DiscoveredSource, []string) {
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return nil, []string{fmt.Sprintf("无法定位用户目录: %v", err)}
		}
	}

	var sources []DiscoveredSource
	var warnings []string
	seenPath := make(map[string]struct{})
	addSource := func(src DiscoveredSource) {
		abs, err := filepath.Abs(src.Path)
		if err != nil {
			abs = src.Path
		}
		if _, ok := seenPath[abs]; ok {
			return
		}
		info, err := os.Stat(abs)
		if err != nil || info.IsDir() || info.Size() == 0 {
			return
		}
		seenPath[abs] = struct{}{}
		src.Path = abs
		sources = append(sources, src)
	}

	// 1. Clash Verge Rev & 旧版 Clash Verge（解析 profiles.yaml，把当前活跃订阅排最前）
	for _, base := range clashVergeDirs(homeDir) {
		indexPath := filepath.Join(base, "profiles.yaml")
		raw, err := os.ReadFile(indexPath)
		if err == nil {
			var idx clashProfilesIndex
			if yErr := yaml.Unmarshal(raw, &idx); yErr == nil {
				// 先加当前激活配置，再加其余配置
				ordered := make([]clashProfileEntry, 0, len(idx.Items))
				for _, item := range idx.Items {
					if item.UID != "" && item.UID == idx.Current {
						ordered = append(ordered, item)
					}
				}
				for _, item := range idx.Items {
					if item.UID == "" || item.UID != idx.Current {
						ordered = append(ordered, item)
					}
				}
				for _, item := range ordered {
					t := strings.ToLower(strings.TrimSpace(item.Type))
					if t != "remote" && t != "local" {
						continue
					}
					if strings.TrimSpace(item.File) == "" {
						continue
					}
					p := filepath.Join(base, "profiles", item.File)
					name := strings.TrimSpace(item.Name)
					if name == "" {
						name = strings.TrimSuffix(item.File, filepath.Ext(item.File))
					}
					label := fmt.Sprintf("Clash Verge (%s)", name)
					addSource(DiscoveredSource{
						Kind:   "clash-verge",
						Label:  label,
						Path:   p,
						Active: item.UID != "" && item.UID == idx.Current,
					})
				}
				continue
			} else {
				warnings = append(warnings, fmt.Sprintf("解析 Clash Verge profiles.yaml 失败: %v", yErr))
			}
		}
		// 若没有 profiles.yaml，回退扫描该目录下 clash-verge.yaml / config.yaml
		for _, fallback := range []string{"clash-verge.yaml", "config.yaml"} {
			addSource(DiscoveredSource{
				Kind:  "clash-verge",
				Label: "Clash Verge (" + fallback + ")",
				Path:  filepath.Join(base, fallback),
			})
		}
	}

	// 2. Mihomo Party
	for _, base := range mihomoPartyDirs(homeDir) {
		profDir := filepath.Join(base, "profiles")
		entries, err := os.ReadDir(profDir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(entry.Name()))
			if ext != ".yaml" && ext != ".yml" {
				continue
			}
			addSource(DiscoveredSource{
				Kind:  "mihomo-party",
				Label: "Mihomo Party (" + strings.TrimSuffix(entry.Name(), ext) + ")",
				Path:  filepath.Join(profDir, entry.Name()),
			})
		}
	}

	// 3. ClashX / ClashX Meta / 通用 ~/.config/clash
	for _, dir := range []string{
		filepath.Join(homeDir, ".config", "clash"),
		filepath.Join(homeDir, ".config", "clashx-meta"),
		filepath.Join(homeDir, ".config", "mihomo"),
	} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(entry.Name()))
			if ext != ".yaml" && ext != ".yml" {
				continue
			}
			addSource(DiscoveredSource{
				Kind:  "clash",
				Label: "Clash (" + strings.TrimSuffix(entry.Name(), ext) + ")",
				Path:  filepath.Join(dir, entry.Name()),
			})
		}
	}

	return sources, warnings
}

func clashVergeDirs(homeDir string) []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{
			filepath.Join(homeDir, "Library", "Application Support", "io.github.clash-verge-rev.clash-verge-rev"),
			filepath.Join(homeDir, "Library", "Application Support", "io.github.zzzgydi.clash-verge"),
		}
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(homeDir, "AppData", "Roaming")
		}
		return []string{
			filepath.Join(appData, "io.github.clash-verge-rev.clash-verge-rev"),
			filepath.Join(appData, "io.github.zzzgydi.clash-verge"),
		}
	default:
		return []string{
			filepath.Join(homeDir, ".local", "share", "io.github.clash-verge-rev.clash-verge-rev"),
			filepath.Join(homeDir, ".config", "clash-verge"),
		}
	}
}

func mihomoPartyDirs(homeDir string) []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{filepath.Join(homeDir, "Library", "Application Support", "mihomo-party")}
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(homeDir, "AppData", "Roaming")
		}
		return []string{filepath.Join(appData, "mihomo-party")}
	default:
		return []string{filepath.Join(homeDir, ".config", "mihomo-party")}
	}
}

// ParseClashYAMLFile 从 Clash / Mihomo YAML 文件中提取所有有效代理节点。
func ParseClashYAMLFile(path, source, sourceDetail string) ([]Node, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseClashYAML(raw, source, sourceDetail)
}

// ParseClashYAML 解析 Clash / Mihomo YAML 内容中的 proxies 节点列表。
func ParseClashYAML(raw []byte, source, sourceDetail string) ([]Node, error) {
	var doc clashYAMLDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("解析 Clash YAML 失败: %w", err)
	}
	if len(doc.Proxies) == 0 {
		return nil, nil
	}
	nodes := make([]Node, 0, len(doc.Proxies))
	for _, item := range doc.Proxies {
		n, ok := clashMapToNode(item, source, sourceDetail)
		if !ok {
			continue
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

func clashMapToNode(raw map[string]any, source, sourceDetail string) (Node, bool) {
	if len(raw) == 0 {
		return Node{}, false
	}
	norm := normalizeYAMLMap(raw)
	proto := strings.ToLower(strings.TrimSpace(asString(norm["type"])))
	server := strings.TrimSpace(asString(norm["server"]))
	port := asInt(norm["port"])
	if proto == "" || server == "" || port <= 0 {
		return Node{}, false
	}
	// 跳过 Clash 内置伪节点或策略组名
	switch proto {
	case "direct", "reject", "reject-drop", "pass", "compatible":
		return Node{}, false
	}
	name := strings.TrimSpace(asString(norm["name"]))
	delete(norm, "name")
	norm["type"] = proto
	norm["server"] = server
	norm["port"] = port

	passthrough := ""
	if (proto == "http" || proto == "socks5") && asString(norm["username"]) == "" && asString(norm["password"]) == "" && !asBool(norm["tls"]) {
		cand := fmt.Sprintf("%s://%s:%d", proto, server, port)
		if u, ok := IsLocalPassthrough(cand); ok {
			passthrough = u
		}
	}

	if name == "" {
		name = fmt.Sprintf("%s-%s", proto, maskHost(server))
	}
	return Node{
		Name:         name,
		Protocol:     proto,
		Server:       server,
		Port:         port,
		Source:       source,
		SourceDetail: sourceDetail,
		Fingerprint:  ComputeFingerprint(proto, server, port, norm, passthrough),
		MihomoConfig: norm,
		Passthrough:  passthrough,
	}, true
}

func normalizeYAMLValue(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		return normalizeYAMLMap(tv)
	case map[any]any:
		m := make(map[string]any, len(tv))
		for k, val := range tv {
			m[fmt.Sprint(k)] = normalizeYAMLValue(val)
		}
		return m
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = normalizeYAMLValue(item)
		}
		return out
	default:
		return v
	}
}

func normalizeYAMLMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = normalizeYAMLValue(v)
	}
	return out
}

func asString(v any) string {
	switch tv := v.(type) {
	case string:
		return tv
	case nil:
		return ""
	default:
		return fmt.Sprint(tv)
	}
}

func asInt(v any) int {
	switch tv := v.(type) {
	case int:
		return tv
	case int64:
		return int(tv)
	case float64:
		return int(tv)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(tv))
		return n
	default:
		return 0
	}
}

func asBool(v any) bool {
	switch tv := v.(type) {
	case bool:
		return tv
	case string:
		s := strings.ToLower(strings.TrimSpace(tv))
		return s == "true" || s == "1" || s == "yes"
	case int:
		return tv != 0
	default:
		return false
	}
}

// FetchSubscriptionURL 显式单次拉取订阅链接（兼容 Clash YAML 与 Base64 节点分享列表）。
// 仅在用户主动传入 --url 时调用，绝不后台定时拉取。
func FetchSubscriptionURL(ctx context.Context, rawURL string) ([]Node, error) {
	u := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return nil, fmt.Errorf("订阅链接必须以 http:// 或 https:// 开头")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "clash.meta/1.19")
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("拉取订阅失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("拉取订阅返回状态码 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	return ParseAnyContent(body, "subscription", "url")
}

// ParseAnyContent 自动识别 Clash YAML、Xray/v2ray JSON 或 Base64/明文分享链接。
func ParseAnyContent(raw []byte, source, detail string) ([]Node, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, nil
	}
	// 1. 尝试 Xray/v2ray JSON
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		if nodes, err := ParseV2RayJSON(raw, source, detail); err == nil && len(nodes) > 0 {
			return nodes, nil
		}
	}
	// 2. 尝试 Clash YAML（包含 proxies:）
	if strings.Contains(trimmed, "proxies:") {
		if nodes, err := ParseClashYAML(raw, source, detail); err == nil && len(nodes) > 0 {
			return nodes, nil
		}
	}
	// 3. 尝试分享链接（明文或 Base64）
	nodes := ParseShareText(trimmed, source, detail)
	if len(nodes) > 0 {
		return nodes, nil
	}
	// 4. 兜底：若整体是 Base64 编码的 Clash YAML
	if decoded, err := decodeBase64Flexible(trimmed); err == nil && strings.Contains(string(decoded), "proxies:") {
		if nodes, err := ParseClashYAML(decoded, source, detail); err == nil && len(nodes) > 0 {
			return nodes, nil
		}
	}
	return nil, fmt.Errorf("未在输入中识别到有效的 Clash 或 v2ray 节点")
}

func decodeBase64Flexible(s string) ([]byte, error) {
	clean := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
	if clean == "" {
		return nil, fmt.Errorf("empty")
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if out, err := enc.DecodeString(clean); err == nil {
			return out, nil
		}
	}
	// 补齐 padding 后重试
	if mod := len(clean) % 4; mod != 0 {
		padded := clean + strings.Repeat("=", 4-mod)
		if out, err := base64.StdEncoding.DecodeString(padded); err == nil {
			return out, nil
		}
		if out, err := base64.URLEncoding.DecodeString(padded); err == nil {
			return out, nil
		}
	}
	return nil, fmt.Errorf("invalid base64")
}

// AutoScan 自动扫描本机 Clash Verge / Mihomo Party / ClashX 和 v2rayN 中的所有节点并按指纹去重。
// sourceFilter 可选 "all"（默认）、"clash"、"v2ray"。
func AutoScan(homeDir, sourceFilter string) (*ScanResult, error) {
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
	}
	filter := strings.ToLower(strings.TrimSpace(sourceFilter))
	if filter == "" {
		filter = "all"
	}

	res := &ScanResult{}
	seenFP := make(map[string]struct{})
	appendUnique := func(nodes []Node) {
		for _, n := range nodes {
			if n.Fingerprint == "" {
				n.Fingerprint = ComputeFingerprint(n.Protocol, n.Server, n.Port, n.MihomoConfig, n.Passthrough)
			}
			if _, ok := seenFP[n.Fingerprint]; ok {
				continue
			}
			seenFP[n.Fingerprint] = struct{}{}
			res.Nodes = append(res.Nodes, n)
		}
	}

	if filter == "all" || filter == "clash" {
		clashSources, warns := DiscoverClashSources(homeDir)
		res.Warnings = append(res.Warnings, warns...)
		for _, src := range clashSources {
			nodes, err := ParseClashYAMLFile(src.Path, src.Kind, src.Label)
			if err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %v", src.Label, err))
				continue
			}
			if len(nodes) == 0 {
				continue
			}
			res.Sources = append(res.Sources, src)
			appendUnique(nodes)
		}
	}

	if filter == "all" || filter == "v2ray" {
		v2Sources := DiscoverV2RayNSources(homeDir)
		for _, src := range v2Sources {
			nodes, err := ImportV2RayNDatabase(src.Path)
			if err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %v", src.Label, err))
				continue
			}
			if len(nodes) == 0 {
				continue
			}
			res.Sources = append(res.Sources, src)
			appendUnique(nodes)
		}
	}

	// 稳定排序：保持来源优先级（活跃 Clash 配置在前，其次其余 Clash，再 v2rayN），同源按名称序
	sort.SliceStable(res.Nodes, func(i, j int) bool {
		if res.Nodes[i].SourceDetail != res.Nodes[j].SourceDetail {
			return false
		}
		return strings.ToLower(res.Nodes[i].Name) < strings.ToLower(res.Nodes[j].Name)
	})
	return res, nil
}
