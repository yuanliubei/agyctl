package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

const proxyStoreVersion = 1

// Node 表示一个归一化保存在 ~/.config/agyctl/proxies.json 中的代理节点。
// MihomoConfig 保留完整的 Mihomo/Clash 节点字段，确保 VLESS Reality、VMess、Trojan、SS、Hysteria2、TUIC、SOCKS5、HTTP 全协议零损耗。
type Node struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Protocol     string         `json:"protocol"`
	Server       string         `json:"server"`
	Port         int            `json:"port"`
	Source       string         `json:"source"`                  // "clash-verge" | "v2rayn" | "clash-yaml" | "uri" | "clipboard" | "manual"
	SourceDetail string         `json:"source_detail,omitempty"` // 如 Clash Profile 名称或 v2rayN 订阅名
	Fingerprint  string         `json:"fingerprint"`             // 用于导入去重
	MihomoConfig map[string]any `json:"mihomo_config,omitempty"` // 不含 name，生成运行时配置时用 ID 覆盖
	Passthrough  string         `json:"passthrough,omitempty"`   // 仅当为本机无密 HTTP/SOCKS5 时零进程直透
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

// NodeCatalog 是 ~/.config/agyctl/proxies.json 的持久化根结构。
type NodeCatalog struct {
	Version int    `json:"version"`
	Nodes   []Node `json:"nodes"`
}

// DiscoveredSource 描述一次自动扫描发现的客户端配置源。
type DiscoveredSource struct {
	Kind   string // "clash-verge" | "mihomo-party" | "clash" | "v2rayn"
	Label  string // 展示名，例如 "Clash Verge (主订阅)" 或 "v2rayN"
	Path   string
	Active bool
}

// ScanResult 汇总自动扫描发现的来源与去重后的候选节点。
type ScanResult struct {
	Sources  []DiscoveredSource
	Nodes    []Node
	Warnings []string
}

// NewNodeID 生成安全的 12 位十六进制节点 ID。
func NewNodeID() (string, error) {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "node_" + hex.EncodeToString(buf), nil
}

// ComputeFingerprint 基于节点核心参数计算去重指纹（不含展示名，避免改名产生重复节点）。
func ComputeFingerprint(protocol, server string, port int, mihomoCfg map[string]any, passthrough string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%s|%d|%s|", strings.ToLower(strings.TrimSpace(protocol)), strings.ToLower(strings.TrimSpace(server)), port, strings.TrimSpace(passthrough))
	if len(mihomoCfg) > 0 {
		// 剔除 name 字段，按 JSON 规范化键序计算稳定指纹。
		clone := make(map[string]any, len(mihomoCfg))
		for k, v := range mihomoCfg {
			if k == "name" {
				continue
			}
			clone[k] = v
		}
		if raw, err := json.Marshal(clone); err == nil {
			_, _ = h.Write(raw)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// MaskEndpoint 返回脱敏后的节点端点摘要，避免在终端列表与日志中暴露完整服务器地址。
func (n Node) MaskEndpoint() string {
	if n.Passthrough != "" {
		if u, err := url.Parse(n.Passthrough); err == nil && u.Host != "" {
			return u.Scheme + "://" + u.Host
		}
		return "local"
	}
	host := strings.TrimSpace(n.Server)
	if host == "" {
		return "-"
	}
	masked := maskHost(host)
	if n.Port > 0 {
		return fmt.Sprintf("%s:%d", masked, n.Port)
	}
	return masked
}

func maskHost(host string) string {
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			return fmt.Sprintf("%d.%d.*.*", v4[0], v4[1])
		}
		parts := strings.Split(host, ":")
		if len(parts) > 2 {
			return parts[0] + ":" + parts[1] + ":*"
		}
		return "***"
	}
	parts := strings.Split(host, ".")
	if len(parts) >= 3 {
		return parts[0] + ".***." + parts[len(parts)-1]
	}
	if len(parts) == 2 {
		p0 := parts[0]
		if len(p0) > 2 {
			p0 = p0[:2] + "***"
		}
		return p0 + "." + parts[1]
	}
	if len(host) <= 3 {
		return host + "***"
	}
	return host[:2] + "***"
}

// IsLocalPassthrough 判断给定的静态代理 URL 是否为免密本机回环地址（无需拉起托管内核）。
func IsLocalPassthrough(rawURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" {
		return "", false
	}
	if u.User != nil {
		return "", false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", false
	}
	if u.Port() == "" {
		return "", false
	}
	if scheme == "socks5h" {
		u.Scheme = "socks5"
	}
	return u.String(), true
}
