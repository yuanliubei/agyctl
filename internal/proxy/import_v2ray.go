package proxy

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

// DiscoverV2RayNSources 自动发现本机 v2rayN 的只读 SQLite 数据库。
func DiscoverV2RayNSources(homeDir string) []DiscoveredSource {
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return nil
		}
	}

	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			filepath.Join(homeDir, "Library", "Application Support", "v2rayN", "guiConfigs", "guiNDB.db"),
		}
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(homeDir, "AppData", "Roaming")
		}
		candidates = []string{
			filepath.Join(appData, "v2rayN", "guiConfigs", "guiNDB.db"),
		}
	default:
		candidates = []string{
			filepath.Join(homeDir, ".local", "share", "v2rayN", "guiConfigs", "guiNDB.db"),
			filepath.Join(homeDir, ".config", "v2rayN", "guiConfigs", "guiNDB.db"),
		}
	}

	var out []DiscoveredSource
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Size() > 0 {
			out = append(out, DiscoveredSource{
				Kind:  "v2rayn",
				Label: "v2rayN",
				Path:  p,
			})
		}
	}
	return out
}

// ImportV2RayNDatabase 以严格只读模式读取 v2rayN 的 guiNDB.db，提取所有可用节点并归一化为 Mihomo 配置。
func ImportV2RayNDatabase(dbPath string) ([]Node, error) {
	dsn := fmt.Sprintf("file:%s?mode=ro", filepath.ToSlash(dbPath))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开 v2rayN 数据库失败: %w", err)
	}
	defer db.Close()

	// 先读订阅名称映射（容忍 SubItem 表缺失）
	subNames := make(map[string]string)
	if subRows, sErr := db.Query(`SELECT Id, COALESCE(Remarks, '') FROM SubItem`); sErr == nil {
		for subRows.Next() {
			var id, remarks string
			if err := subRows.Scan(&id, &remarks); err == nil && id != "" {
				subNames[id] = strings.TrimSpace(remarks)
			}
		}
		_ = subRows.Close()
	}

	rows, err := db.Query(`
		SELECT
			COALESCE(ConfigType, 0),
			COALESCE(Address, ''),
			COALESCE(Port, 0),
			COALESCE(Ports, ''),
			COALESCE(Id, ''),
			COALESCE(AlterId, 0),
			COALESCE(Security, ''),
			COALESCE(Network, ''),
			COALESCE(Remarks, ''),
			COALESCE(HeaderType, ''),
			COALESCE(RequestHost, ''),
			COALESCE(Path, ''),
			COALESCE(StreamSecurity, ''),
			COALESCE(AllowInsecure, ''),
			COALESCE(Subid, ''),
			COALESCE(Flow, ''),
			COALESCE(Sni, ''),
			COALESCE(Alpn, ''),
			COALESCE(Fingerprint, ''),
			COALESCE(PublicKey, ''),
			COALESCE(ShortId, '')
		FROM ProfileItem
	`)
	if err != nil {
		return nil, fmt.Errorf("读取 v2rayN ProfileItem 失败: %w", err)
	}
	defer rows.Close()

	var nodes []Node
	for rows.Next() {
		var (
			cfgType, port, alterID int
			address, ports, id, security, network, remarks, headerType, reqHost, pathStr string
			streamSec, allowInsecure, subID, flow, sni, alpn, fp, pubKey, shortID        string
		)
		if err := rows.Scan(
			&cfgType, &address, &port, &ports, &id, &alterID, &security, &network,
			&remarks, &headerType, &reqHost, &pathStr, &streamSec, &allowInsecure,
			&subID, &flow, &sni, &alpn, &fp, &pubKey, &shortID,
		); err != nil {
			continue
		}
		address = strings.TrimSpace(address)
		if address == "" || port <= 0 {
			continue
		}
		detail := "v2rayN"
		if sub := subNames[subID]; sub != "" {
			detail = fmt.Sprintf("v2rayN (%s)", sub)
		}
		n, ok := v2rayNRowToNode(v2rayNRow{
			ConfigType:     cfgType,
			Address:        address,
			Port:           port,
			Ports:          strings.TrimSpace(ports),
			ID:             strings.TrimSpace(id),
			AlterID:        alterID,
			Security:       strings.TrimSpace(security),
			Network:        strings.ToLower(strings.TrimSpace(network)),
			Remarks:        strings.TrimSpace(remarks),
			HeaderType:     strings.TrimSpace(headerType),
			RequestHost:    strings.TrimSpace(reqHost),
			Path:           strings.TrimSpace(pathStr),
			StreamSecurity: strings.ToLower(strings.TrimSpace(streamSec)),
			AllowInsecure:  strings.ToLower(strings.TrimSpace(allowInsecure)),
			Flow:           strings.TrimSpace(flow),
			SNI:            strings.TrimSpace(sni),
			ALPN:           strings.TrimSpace(alpn),
			Fingerprint:    strings.TrimSpace(fp),
			PublicKey:      strings.TrimSpace(pubKey),
			ShortID:        strings.TrimSpace(shortID),
		}, detail)
		if ok {
			nodes = append(nodes, n)
		}
	}
	return nodes, rows.Err()
}

type v2rayNRow struct {
	ConfigType     int
	Address        string
	Port           int
	Ports          string
	ID             string
	AlterID        int
	Security       string
	Network        string
	Remarks        string
	HeaderType     string
	RequestHost    string
	Path           string
	StreamSecurity string
	AllowInsecure  string
	Flow           string
	SNI            string
	ALPN           string
	Fingerprint    string
	PublicKey      string
	ShortID        string
}

func v2rayNRowToNode(r v2rayNRow, detail string) (Node, bool) {
	cfg := map[string]any{
		"server": r.Address,
		"port":   r.Port,
	}
	var proto string
	passthrough := ""

	switch r.ConfigType {
	case 1: // VMess
		proto = "vmess"
		cfg["type"] = "vmess"
		cfg["uuid"] = r.ID
		cfg["alterId"] = r.AlterID
		cipher := r.Security
		if cipher == "" {
			cipher = "auto"
		}
		cfg["cipher"] = cipher
		cfg["udp"] = true
		applyMihomoTransport(cfg, r.Network, r.RequestHost, r.Path, r.HeaderType)
		applyMihomoTLS(cfg, r.StreamSecurity, r.SNI, r.ALPN, r.Fingerprint, r.AllowInsecure, r.PublicKey, r.ShortID)
	case 3: // Shadowsocks
		proto = "ss"
		cfg["type"] = "ss"
		cfg["cipher"] = r.Security
		cfg["password"] = r.ID
		cfg["udp"] = true
	case 4: // SOCKS5（v2rayN 中 Security 存用户名，Id 存密码）
		proto = "socks5"
		cfg["type"] = "socks5"
		cfg["udp"] = true
		if r.Security != "" {
			cfg["username"] = r.Security
		}
		if r.ID != "" {
			cfg["password"] = r.ID
		}
		if r.Security == "" && r.ID == "" {
			if u, ok := IsLocalPassthrough(fmt.Sprintf("socks5://%s:%d", r.Address, r.Port)); ok {
				passthrough = u
			}
		}
	case 5: // VLESS
		proto = "vless"
		cfg["type"] = "vless"
		cfg["uuid"] = r.ID
		cfg["udp"] = true
		if r.Flow != "" {
			cfg["flow"] = r.Flow
		}
		applyMihomoTransport(cfg, r.Network, r.RequestHost, r.Path, r.HeaderType)
		applyMihomoTLS(cfg, r.StreamSecurity, r.SNI, r.ALPN, r.Fingerprint, r.AllowInsecure, r.PublicKey, r.ShortID)
	case 6: // Trojan
		proto = "trojan"
		cfg["type"] = "trojan"
		cfg["password"] = r.ID
		cfg["udp"] = true
		applyMihomoTransport(cfg, r.Network, r.RequestHost, r.Path, r.HeaderType)
		applyMihomoTLS(cfg, "tls", r.SNI, r.ALPN, r.Fingerprint, r.AllowInsecure, r.PublicKey, r.ShortID)
	case 7: // Hysteria2
		proto = "hysteria2"
		cfg["type"] = "hysteria2"
		cfg["password"] = r.ID
		if r.Ports != "" {
			cfg["ports"] = r.Ports
		}
		if r.SNI != "" {
			cfg["sni"] = r.SNI
		}
		if r.AllowInsecure == "true" || r.AllowInsecure == "1" {
			cfg["skip-cert-verify"] = true
		}
		if alpn := splitCSV(r.ALPN); len(alpn) > 0 {
			cfg["alpn"] = alpn
		}
	case 8: // TUIC
		proto = "tuic"
		cfg["type"] = "tuic"
		cfg["uuid"] = r.ID
		cfg["password"] = r.Security
		if r.SNI != "" {
			cfg["sni"] = r.SNI
		}
		if r.AllowInsecure == "true" || r.AllowInsecure == "1" {
			cfg["skip-cert-verify"] = true
		}
		if alpn := splitCSV(r.ALPN); len(alpn) > 0 {
			cfg["alpn"] = alpn
		}
	case 10: // HTTP
		proto = "http"
		cfg["type"] = "http"
		if r.Security != "" {
			cfg["username"] = r.Security
		}
		if r.ID != "" {
			cfg["password"] = r.ID
		}
		if r.Security == "" && r.ID == "" {
			if u, ok := IsLocalPassthrough(fmt.Sprintf("http://%s:%d", r.Address, r.Port)); ok {
				passthrough = u
			}
		}
	default:
		// 跳过 Custom(2) 和虚拟分组(101/102/103)
		return Node{}, false
	}

	name := r.Remarks
	if name == "" {
		name = fmt.Sprintf("%s-%s:%d", proto, maskHost(r.Address), r.Port)
	}
	return Node{
		Name:         name,
		Protocol:     proto,
		Server:       r.Address,
		Port:         r.Port,
		Source:       "v2rayn",
		SourceDetail: detail,
		Fingerprint:  ComputeFingerprint(proto, r.Address, r.Port, cfg, passthrough),
		MihomoConfig: cfg,
		Passthrough:  passthrough,
	}, true
}

func applyMihomoTransport(cfg map[string]any, network, host, pathStr, headerType string) {
	netType := strings.ToLower(strings.TrimSpace(network))
	switch netType {
	case "", "tcp", "raw":
		if strings.EqualFold(headerType, "http") {
			cfg["network"] = "http"
			opts := map[string]any{}
			if pathStr != "" {
				opts["path"] = splitCSV(pathStr)
			}
			if host != "" {
				opts["headers"] = map[string]any{"Host": splitCSV(host)}
			}
			if len(opts) > 0 {
				cfg["http-opts"] = opts
			}
		}
	case "ws", "websocket":
		cfg["network"] = "ws"
		wsOpts := map[string]any{}
		if pathStr != "" {
			wsOpts["path"] = pathStr
		}
		if host != "" {
			wsOpts["headers"] = map[string]any{"Host": host}
		}
		if len(wsOpts) > 0 {
			cfg["ws-opts"] = wsOpts
		}
	case "httpupgrade":
		cfg["network"] = "ws"
		wsOpts := map[string]any{"v2ray-http-upgrade": true}
		if pathStr != "" {
			wsOpts["path"] = pathStr
		}
		if host != "" {
			wsOpts["headers"] = map[string]any{"Host": host}
		}
		cfg["ws-opts"] = wsOpts
	case "grpc":
		cfg["network"] = "grpc"
		if pathStr != "" {
			cfg["grpc-opts"] = map[string]any{"grpc-service-name": pathStr}
		}
	case "h2", "http":
		cfg["network"] = "h2"
		h2Opts := map[string]any{}
		if pathStr != "" {
			h2Opts["path"] = pathStr
		}
		if host != "" {
			h2Opts["host"] = splitCSV(host)
		}
		if len(h2Opts) > 0 {
			cfg["h2-opts"] = h2Opts
		}
	}
}

func applyMihomoTLS(cfg map[string]any, security, sni, alpn, fp, allowInsecure, pubKey, shortID string) {
	sec := strings.ToLower(strings.TrimSpace(security))
	if sec == "tls" || sec == "reality" {
		cfg["tls"] = true
	}
	if sni != "" {
		// VMess/VLESS 用 servername，Trojan 用 sni
		if cfg["type"] == "trojan" {
			cfg["sni"] = sni
		} else {
			cfg["servername"] = sni
		}
	}
	if fp != "" {
		cfg["client-fingerprint"] = fp
	}
	if list := splitCSV(alpn); len(list) > 0 {
		cfg["alpn"] = list
	}
	if allowInsecure == "true" || allowInsecure == "1" {
		cfg["skip-cert-verify"] = true
	}
	if sec == "reality" && pubKey != "" {
		rOpts := map[string]any{"public-key": pubKey}
		if shortID != "" {
			rOpts["short-id"] = shortID
		}
		cfg["reality-opts"] = rOpts
	}
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ParseShareText 解析明文或 Base64 编码的 v2ray/Clash 节点分享链接文本。
func ParseShareText(text, source, detail string) []Node {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	lines := splitShareLines(trimmed)
	// 若原文未直接包含协议头，尝试整体 Base64 解码后再按行拆分
	if !hasShareScheme(lines) {
		if decoded, err := decodeBase64Flexible(trimmed); err == nil {
			lines = splitShareLines(string(decoded))
		}
	}
	var out []Node
	for _, line := range lines {
		if n, ok := ParseShareURI(line, source, detail); ok {
			out = append(out, n)
		}
	}
	return out
}

func splitShareLines(s string) []string {
	raw := strings.FieldsFunc(s, func(r rune) bool {
		return r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(raw))
	for _, l := range raw {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "#") {
			out = append(out, t)
		}
	}
	return out
}

func hasShareScheme(lines []string) bool {
	for _, l := range lines {
		lower := strings.ToLower(l)
		for _, prefix := range []string{"vless://", "vmess://", "trojan://", "ss://", "hysteria2://", "hy2://", "tuic://", "socks://", "socks5://", "http://", "https://"} {
			if strings.HasPrefix(lower, prefix) {
				return true
			}
		}
	}
	return false
}

// ParseShareURI 解析单条代理分享链接或静态代理 URL。
func ParseShareURI(rawURI, source, detail string) (Node, bool) {
	line := strings.TrimSpace(rawURI)
	lower := strings.ToLower(line)
	switch {
	case strings.HasPrefix(lower, "vless://"):
		return parseVLESSURI(line, source, detail)
	case strings.HasPrefix(lower, "vmess://"):
		return parseVMessURI(line, source, detail)
	case strings.HasPrefix(lower, "trojan://"):
		return parseTrojanURI(line, source, detail)
	case strings.HasPrefix(lower, "ss://"):
		return parseSSURI(line, source, detail)
	case strings.HasPrefix(lower, "hysteria2://") || strings.HasPrefix(lower, "hy2://"):
		return parseHysteria2URI(line, source, detail)
	case strings.HasPrefix(lower, "tuic://"):
		return parseTUICURI(line, source, detail)
	case strings.HasPrefix(lower, "socks://") || strings.HasPrefix(lower, "socks5://") || strings.HasPrefix(lower, "socks5h://"):
		return parseBasicProxyURI(line, "socks5", source, detail)
	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		return parseBasicProxyURI(line, "http", source, detail)
	default:
		return Node{}, false
	}
}

func parseVLESSURI(raw, source, detail string) (Node, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User == nil {
		return Node{}, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 {
		return Node{}, false
	}
	q := u.Query()
	cfg := map[string]any{
		"type":   "vless",
		"server": u.Hostname(),
		"port":   port,
		"uuid":   u.User.Username(),
		"udp":    true,
	}
	if flow := q.Get("flow"); flow != "" {
		cfg["flow"] = flow
	}
	netType := q.Get("type")
	applyMihomoTransport(cfg, netType, q.Get("host"), firstNonEmpty(q.Get("path"), q.Get("serviceName")), q.Get("headerType"))
	applyMihomoTLS(
		cfg,
		q.Get("security"),
		q.Get("sni"),
		q.Get("alpn"),
		q.Get("fp"),
		firstNonEmpty(q.Get("allowInsecure"), q.Get("insecure")),
		q.Get("pbk"),
		q.Get("sid"),
	)
	name := decodeFragment(u.Fragment, "vless", u.Hostname(), port)
	return Node{
		Name:         name,
		Protocol:     "vless",
		Server:       u.Hostname(),
		Port:         port,
		Source:       source,
		SourceDetail: detail,
		Fingerprint:  ComputeFingerprint("vless", u.Hostname(), port, cfg, ""),
		MihomoConfig: cfg,
	}, true
}

func parseVMessURI(raw, source, detail string) (Node, bool) {
	payload := strings.TrimPrefix(raw, "vmess://")
	payload = strings.TrimPrefix(payload, "VMESS://")
	decoded, err := decodeBase64Flexible(payload)
	if err != nil {
		return Node{}, false
	}
	var m map[string]any
	if err := json.Unmarshal(decoded, &m); err != nil {
		return Node{}, false
	}
	server := strings.TrimSpace(asString(m["add"]))
	port := asInt(m["port"])
	uuid := strings.TrimSpace(asString(m["id"]))
	if server == "" || port <= 0 || uuid == "" {
		return Node{}, false
	}
	cipher := strings.TrimSpace(asString(m["scy"]))
	if cipher == "" {
		cipher = "auto"
	}
	cfg := map[string]any{
		"type":    "vmess",
		"server":  server,
		"port":    port,
		"uuid":    uuid,
		"alterId": asInt(m["aid"]),
		"cipher":  cipher,
		"udp":     true,
	}
	applyMihomoTransport(cfg, asString(m["net"]), asString(m["host"]), asString(m["path"]), asString(m["type"]))
	tlsMode := ""
	if strings.EqualFold(asString(m["tls"]), "tls") {
		tlsMode = "tls"
	}
	applyMihomoTLS(cfg, tlsMode, asString(m["sni"]), asString(m["alpn"]), asString(m["fp"]), "", "", "")
	name := strings.TrimSpace(asString(m["ps"]))
	if name == "" {
		name = fmt.Sprintf("vmess-%s:%d", maskHost(server), port)
	}
	return Node{
		Name:         name,
		Protocol:     "vmess",
		Server:       server,
		Port:         port,
		Source:       source,
		SourceDetail: detail,
		Fingerprint:  ComputeFingerprint("vmess", server, port, cfg, ""),
		MihomoConfig: cfg,
	}, true
}

func parseTrojanURI(raw, source, detail string) (Node, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User == nil {
		return Node{}, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 {
		return Node{}, false
	}
	q := u.Query()
	cfg := map[string]any{
		"type":     "trojan",
		"server":   u.Hostname(),
		"port":     port,
		"password": u.User.Username(),
		"udp":      true,
	}
	applyMihomoTransport(cfg, q.Get("type"), q.Get("host"), firstNonEmpty(q.Get("path"), q.Get("serviceName")), q.Get("headerType"))
	applyMihomoTLS(cfg, "tls", q.Get("sni"), q.Get("alpn"), q.Get("fp"), firstNonEmpty(q.Get("allowInsecure"), q.Get("insecure")), "", "")
	name := decodeFragment(u.Fragment, "trojan", u.Hostname(), port)
	return Node{
		Name:         name,
		Protocol:     "trojan",
		Server:       u.Hostname(),
		Port:         port,
		Source:       source,
		SourceDetail: detail,
		Fingerprint:  ComputeFingerprint("trojan", u.Hostname(), port, cfg, ""),
		MihomoConfig: cfg,
	}, true
}

func parseSSURI(raw, source, detail string) (Node, bool) {
	body := raw[len("ss://"):]
	frag := ""
	if idx := strings.IndexByte(body, '#'); idx >= 0 {
		frag = body[idx+1:]
		body = body[:idx]
	}
	// Legacy 整体 Base64：method:password@host:port
	if !strings.Contains(body, "@") {
		if decoded, err := decodeBase64Flexible(body); err == nil {
			body = string(decoded)
		}
	}
	u, err := url.Parse("ss://" + body)
	if err != nil || u.Hostname() == "" || u.User == nil {
		return Node{}, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 {
		return Node{}, false
	}
	var cipher, password string
	if pw, ok := u.User.Password(); ok {
		cipher = u.User.Username()
		password = pw
	} else if decoded, dErr := decodeBase64Flexible(u.User.Username()); dErr == nil {
		if parts := strings.SplitN(string(decoded), ":", 2); len(parts) == 2 {
			cipher, password = parts[0], parts[1]
		}
	}
	if cipher == "" || password == "" {
		return Node{}, false
	}
	cfg := map[string]any{
		"type":     "ss",
		"server":   u.Hostname(),
		"port":     port,
		"cipher":   cipher,
		"password": password,
		"udp":      true,
	}
	name := decodeFragment(frag, "ss", u.Hostname(), port)
	return Node{
		Name:         name,
		Protocol:     "ss",
		Server:       u.Hostname(),
		Port:         port,
		Source:       source,
		SourceDetail: detail,
		Fingerprint:  ComputeFingerprint("ss", u.Hostname(), port, cfg, ""),
		MihomoConfig: cfg,
	}, true
}

func parseHysteria2URI(raw, source, detail string) (Node, bool) {
	normalized := raw
	if strings.HasPrefix(strings.ToLower(normalized), "hy2://") {
		normalized = "hysteria2://" + normalized[len("hy2://"):]
	}
	u, err := url.Parse(normalized)
	if err != nil || u.Hostname() == "" || u.User == nil {
		return Node{}, false
	}
	port := 443
	if u.Port() != "" {
		p, pErr := strconv.Atoi(u.Port())
		if pErr != nil || p <= 0 {
			return Node{}, false
		}
		port = p
	}
	q := u.Query()
	cfg := map[string]any{
		"type":     "hysteria2",
		"server":   u.Hostname(),
		"port":     port,
		"password": u.User.Username(),
	}
	if obfs := q.Get("obfs"); obfs != "" {
		cfg["obfs"] = obfs
		if pw := q.Get("obfs-password"); pw != "" {
			cfg["obfs-password"] = pw
		}
	}
	if sni := q.Get("sni"); sni != "" {
		cfg["sni"] = sni
	}
	if mport := q.Get("mport"); mport != "" {
		cfg["ports"] = mport
	}
	if insecure := firstNonEmpty(q.Get("insecure"), q.Get("allowInsecure")); insecure == "1" || strings.EqualFold(insecure, "true") {
		cfg["skip-cert-verify"] = true
	}
	if alpn := splitCSV(q.Get("alpn")); len(alpn) > 0 {
		cfg["alpn"] = alpn
	}
	name := decodeFragment(u.Fragment, "hysteria2", u.Hostname(), port)
	return Node{
		Name:         name,
		Protocol:     "hysteria2",
		Server:       u.Hostname(),
		Port:         port,
		Source:       source,
		SourceDetail: detail,
		Fingerprint:  ComputeFingerprint("hysteria2", u.Hostname(), port, cfg, ""),
		MihomoConfig: cfg,
	}, true
}

func parseTUICURI(raw, source, detail string) (Node, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User == nil {
		return Node{}, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 {
		return Node{}, false
	}
	pw, _ := u.User.Password()
	q := u.Query()
	cfg := map[string]any{
		"type":     "tuic",
		"server":   u.Hostname(),
		"port":     port,
		"uuid":     u.User.Username(),
		"password": pw,
	}
	if sni := q.Get("sni"); sni != "" {
		cfg["sni"] = sni
	}
	if cc := q.Get("congestion_control"); cc != "" {
		cfg["congestion-controller"] = cc
	}
	if alpn := splitCSV(q.Get("alpn")); len(alpn) > 0 {
		cfg["alpn"] = alpn
	}
	if insecure := firstNonEmpty(q.Get("allow_insecure"), q.Get("insecure")); insecure == "1" || strings.EqualFold(insecure, "true") {
		cfg["skip-cert-verify"] = true
	}
	name := decodeFragment(u.Fragment, "tuic", u.Hostname(), port)
	return Node{
		Name:         name,
		Protocol:     "tuic",
		Server:       u.Hostname(),
		Port:         port,
		Source:       source,
		SourceDetail: detail,
		Fingerprint:  ComputeFingerprint("tuic", u.Hostname(), port, cfg, ""),
		MihomoConfig: cfg,
	}, true
}

func parseBasicProxyURI(raw, proto, source, detail string) (Node, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return Node{}, false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 {
		return Node{}, false
	}
	cfg := map[string]any{
		"type":   proto,
		"server": u.Hostname(),
		"port":   port,
	}
	if proto == "socks5" {
		cfg["udp"] = true
	}
	if strings.EqualFold(u.Scheme, "https") {
		cfg["tls"] = true
	}
	if u.User != nil {
		if user := u.User.Username(); user != "" {
			cfg["username"] = user
		}
		if pw, ok := u.User.Password(); ok && pw != "" {
			cfg["password"] = pw
		}
	}
	passthrough := ""
	if pURL, ok := IsLocalPassthrough(raw); ok {
		passthrough = pURL
	}
	name := decodeFragment(u.Fragment, proto, u.Hostname(), port)
	return Node{
		Name:         name,
		Protocol:     proto,
		Server:       u.Hostname(),
		Port:         port,
		Source:       source,
		SourceDetail: detail,
		Fingerprint:  ComputeFingerprint(proto, u.Hostname(), port, cfg, passthrough),
		MihomoConfig: cfg,
		Passthrough:  passthrough,
	}, true
}

// ParseV2RayJSON 解析标准 Xray / v2ray config.json 中的 outbounds 节点。
func ParseV2RayJSON(raw []byte, source, detail string) ([]Node, error) {
	var doc struct {
		Outbounds []struct {
			Tag            string         `json:"tag"`
			Protocol       string         `json:"protocol"`
			Settings       map[string]any `json:"settings"`
			StreamSettings map[string]any `json:"streamSettings"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var out []Node
	for _, ob := range doc.Outbounds {
		proto := strings.ToLower(strings.TrimSpace(ob.Protocol))
		switch proto {
		case "vless", "vmess":
			vnext, _ := ob.Settings["vnext"].([]any)
			for _, item := range vnext {
				m, _ := item.(map[string]any)
				server := asString(m["address"])
				port := asInt(m["port"])
				users, _ := m["users"].([]any)
				if server == "" || port <= 0 || len(users) == 0 {
					continue
				}
				u0, _ := users[0].(map[string]any)
				cfg := map[string]any{
					"type":   proto,
					"server": server,
					"port":   port,
					"uuid":   asString(u0["id"]),
					"udp":    true,
				}
				if proto == "vmess" {
					cfg["alterId"] = asInt(u0["alterId"])
					cipher := asString(u0["security"])
					if cipher == "" {
						cipher = "auto"
					}
					cfg["cipher"] = cipher
				} else if flow := asString(u0["flow"]); flow != "" {
					cfg["flow"] = flow
				}
				applyXrayStreamSettings(cfg, ob.StreamSettings)
				name := firstNonEmpty(ob.Tag, fmt.Sprintf("%s-%s:%d", proto, maskHost(server), port))
				out = append(out, Node{
					Name:         name,
					Protocol:     proto,
					Server:       server,
					Port:         port,
					Source:       source,
					SourceDetail: detail,
					Fingerprint:  ComputeFingerprint(proto, server, port, cfg, ""),
					MihomoConfig: cfg,
				})
			}
		case "trojan", "shadowsocks":
			servers, _ := ob.Settings["servers"].([]any)
			for _, item := range servers {
				m, _ := item.(map[string]any)
				server := asString(m["address"])
				port := asInt(m["port"])
				if server == "" || port <= 0 {
					continue
				}
				mihomoProto := proto
				if proto == "shadowsocks" {
					mihomoProto = "ss"
				}
				cfg := map[string]any{
					"type":     mihomoProto,
					"server":   server,
					"port":     port,
					"password": asString(m["password"]),
					"udp":      true,
				}
				if mihomoProto == "ss" {
					cfg["cipher"] = asString(m["method"])
				} else {
					applyXrayStreamSettings(cfg, ob.StreamSettings)
				}
				name := firstNonEmpty(ob.Tag, fmt.Sprintf("%s-%s:%d", mihomoProto, maskHost(server), port))
				out = append(out, Node{
					Name:         name,
					Protocol:     mihomoProto,
					Server:       server,
					Port:         port,
					Source:       source,
					SourceDetail: detail,
					Fingerprint:  ComputeFingerprint(mihomoProto, server, port, cfg, ""),
					MihomoConfig: cfg,
				})
			}
		case "socks", "http":
			servers, _ := ob.Settings["servers"].([]any)
			for _, item := range servers {
				m, _ := item.(map[string]any)
				server := asString(m["address"])
				port := asInt(m["port"])
				if server == "" || port <= 0 {
					continue
				}
				mihomoProto := proto
				if proto == "socks" {
					mihomoProto = "socks5"
				}
				cfg := map[string]any{
					"type":   mihomoProto,
					"server": server,
					"port":   port,
				}
				if users, ok := m["users"].([]any); ok && len(users) > 0 {
					if u0, ok := users[0].(map[string]any); ok {
						if user := asString(u0["user"]); user != "" {
							cfg["username"] = user
						}
						if pass := asString(u0["pass"]); pass != "" {
							cfg["password"] = pass
						}
					}
				}
				passthrough := ""
				if asString(cfg["username"]) == "" && asString(cfg["password"]) == "" {
					if pURL, ok := IsLocalPassthrough(fmt.Sprintf("%s://%s:%d", mihomoProto, server, port)); ok {
						passthrough = pURL
					}
				}
				name := firstNonEmpty(ob.Tag, fmt.Sprintf("%s-%s:%d", mihomoProto, maskHost(server), port))
				out = append(out, Node{
					Name:         name,
					Protocol:     mihomoProto,
					Server:       server,
					Port:         port,
					Source:       source,
					SourceDetail: detail,
					Fingerprint:  ComputeFingerprint(mihomoProto, server, port, cfg, passthrough),
					MihomoConfig: cfg,
					Passthrough:  passthrough,
				})
			}
		}
	}
	return out, nil
}

func applyXrayStreamSettings(cfg map[string]any, ss map[string]any) {
	if len(ss) == 0 {
		return
	}
	network := asString(ss["network"])
	var host, pathStr string
	if ws, ok := ss["wsSettings"].(map[string]any); ok {
		pathStr = asString(ws["path"])
		if hdrs, ok := ws["headers"].(map[string]any); ok {
			host = asString(hdrs["Host"])
		}
	}
	if grpc, ok := ss["grpcSettings"].(map[string]any); ok && pathStr == "" {
		pathStr = asString(grpc["serviceName"])
	}
	applyMihomoTransport(cfg, network, host, pathStr, "")

	sec := asString(ss["security"])
	var sni, fp, alpn, allowInsecure, pbk, sid string
	if tls, ok := ss["tlsSettings"].(map[string]any); ok {
		sni = asString(tls["serverName"])
		fp = asString(tls["fingerprint"])
		if asBool(tls["allowInsecure"]) {
			allowInsecure = "true"
		}
		if list, ok := tls["alpn"].([]any); ok {
			parts := make([]string, 0, len(list))
			for _, v := range list {
				if s := asString(v); s != "" {
					parts = append(parts, s)
				}
			}
			alpn = strings.Join(parts, ",")
		}
	}
	if reality, ok := ss["realitySettings"].(map[string]any); ok {
		sni = firstNonEmpty(asString(reality["serverName"]), sni)
		fp = firstNonEmpty(asString(reality["fingerprint"]), fp)
		pbk = asString(reality["publicKey"])
		sid = asString(reality["shortId"])
	}
	applyMihomoTLS(cfg, sec, sni, alpn, fp, allowInsecure, pbk, sid)
}

func decodeFragment(frag, proto, host string, port int) string {
	if frag != "" {
		if unescaped, err := url.QueryUnescape(frag); err == nil && strings.TrimSpace(unescaped) != "" {
			return strings.TrimSpace(unescaped)
		}
		return strings.TrimSpace(frag)
	}
	return fmt.Sprintf("%s-%s:%d", proto, maskHost(host), port)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// ReadClipboard 读取系统剪贴板文本（用于 `agyctl proxy import --clipboard`）。
func ReadClipboard() (string, error) {
	var cmds [][]string
	switch runtime.GOOS {
	case "darwin":
		cmds = [][]string{{"pbpaste"}}
	case "linux":
		cmds = [][]string{{"wl-paste", "--no-newline"}, {"xclip", "-o", "-selection", "clipboard"}, {"xsel", "-ob"}}
	case "windows":
		cmds = [][]string{{"powershell", "-NoProfile", "-Command", "Get-Clipboard"}}
	}
	for _, args := range cmds {
		if p, err := exec.LookPath(args[0]); err == nil {
			out, err := exec.Command(p, args[1:]...).Output()
			if err == nil {
				return string(out), nil
			}
		}
	}
	return "", fmt.Errorf("未找到可用的系统剪贴板读取工具")
}
