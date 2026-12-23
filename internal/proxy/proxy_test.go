package proxy

import (
	"context"
	"database/sql"
	"encoding/base64"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agyctl/internal/store"

	"gopkg.in/yaml.v3"
	_ "modernc.org/sqlite"
)

func TestParseClashYAMLAndRenderMihomo(t *testing.T) {
	raw := []byte(`
proxies:
  - name: "US-Reality"
    type: vless
    server: 198.51.100.10
    port: 443
    uuid: 11111111-2222-3333-4444-555555555555
    tls: true
    flow: xtls-rprx-vision
    reality-opts:
      public-key: pubkey123
      short-id: abcd
  - name: "Local-Passthrough"
    type: http
    server: 127.0.0.1
    port: 7897
  - name: "Skip-Direct"
    type: direct
    server: 1.1.1.1
    port: 80
`)
	nodes, err := ParseClashYAML(raw, "clash-verge", "Clash Verge (Test)")
	if err != nil {
		t.Fatalf("ParseClashYAML failed: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 valid nodes, got %d", len(nodes))
	}
	if nodes[0].Protocol != "vless" || nodes[0].Passthrough != "" {
		t.Fatalf("unexpected vless node: %+v", nodes[0])
	}
	if nodes[1].Passthrough != "http://127.0.0.1:7897" {
		t.Fatalf("expected local passthrough url, got %q", nodes[1].Passthrough)
	}

	cat := &NodeCatalog{Version: 1}
	now := time.Now().UTC()
	saved0, isNew, err := UpsertNode(cat, nodes[0], now)
	if err != nil || !isNew {
		t.Fatalf("UpsertNode failed: err=%v isNew=%v", err, isNew)
	}
	// 相同指纹再次导入应更新而非重复新增
	_, isNew2, err := UpsertNode(cat, nodes[0], now.Add(time.Minute))
	if err != nil || isNew2 || len(cat.Nodes) != 1 {
		t.Fatalf("expected dedup update, got isNew=%v len=%d err=%v", isNew2, len(cat.Nodes), err)
	}

	st := &store.State{
		Accounts: []store.Account{
			{
				ID:    "acct_a",
				Alias: "work",
				Proxy: &store.ProxyBinding{
					Mode:      store.ProxyModeNode,
					NodeID:    saved0.ID,
					NodeName:  saved0.Name,
					LocalPort: 28101,
				},
			},
			{
				ID:    "acct_b",
				Alias: "local",
				Proxy: &store.ProxyBinding{
					Mode:           store.ProxyModeNode,
					NodeID:         "local-id",
					NodeName:       "Local",
					PassthroughURL: "http://127.0.0.1:7897",
				},
			},
		},
	}

	cfgBytes, ports, err := RenderMihomoConfig(st, cat)
	if err != nil {
		t.Fatalf("RenderMihomoConfig failed: %v", err)
	}
	if len(ports) != 1 || ports[0] != 28101 {
		t.Fatalf("expected single managed port 28101, got %v", ports)
	}

	var parsed struct {
		AllowLAN  bool             `yaml:"allow-lan"`
		Listeners []map[string]any `yaml:"listeners"`
		Proxies   []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(cfgBytes, &parsed); err != nil {
		t.Fatalf("unmarshal rendered yaml: %v", err)
	}
	if parsed.AllowLAN {
		t.Fatal("allow-lan must be false")
	}
	if len(parsed.Listeners) != 1 || parsed.Listeners[0]["listen"] != "127.0.0.1" || parsed.Listeners[0]["proxy"] != saved0.ID {
		t.Fatalf("unexpected listener: %+v", parsed.Listeners)
	}
	if len(parsed.Proxies) != 1 || parsed.Proxies[0]["name"] != saved0.ID {
		t.Fatalf("unexpected proxy entry: %+v", parsed.Proxies)
	}
}

func TestParseShareURIsAndBase64(t *testing.T) {
	vmessJSON := `{"v":"2","ps":"JP-VMess","add":"203.0.113.5","port":"8443","id":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee","aid":"0","net":"ws","host":"cdn.example.com","path":"/ws","tls":"tls"}`
	vmessURI := "vmess://" + base64.StdEncoding.EncodeToString([]byte(vmessJSON))
	vlessURI := "vless://11111111-2222-3333-4444-555555555555@198.51.100.2:443?security=reality&sni=example.com&fp=chrome&pbk=pub123&sid=01&flow=xtls-rprx-vision#US-VLESS"
	trojanURI := "trojan://secretpw@198.51.100.3:443?sni=trojan.example.com#SG-Trojan"
	ssURI := "ss://" + base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:sspass")) + "@198.51.100.4:8388#HK-SS"
	hy2URI := "hy2://hy2pass@198.51.100.5:443?sni=hy.example.com&insecure=1#UK-Hy2"

	joined := strings.Join([]string{vmessURI, vlessURI, trojanURI, ssURI, hy2URI}, "\n")
	encoded := base64.StdEncoding.EncodeToString([]byte(joined))

	nodes := ParseShareText(encoded, "clipboard", "剪贴板")
	if len(nodes) != 5 {
		t.Fatalf("expected 5 nodes from base64 share list, got %d", len(nodes))
	}
	names := []string{nodes[0].Name, nodes[1].Name, nodes[2].Name, nodes[3].Name, nodes[4].Name}
	want := []string{"JP-VMess", "US-VLESS", "SG-Trojan", "HK-SS", "UK-Hy2"}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("node[%d] name=%q want %q", i, names[i], want[i])
		}
	}
	if ro, ok := nodes[1].MihomoConfig["reality-opts"].(map[string]any); !ok || ro["public-key"] != "pub123" {
		t.Fatalf("vless reality-opts missing: %+v", nodes[1].MihomoConfig)
	}
}

func TestImportV2RayNDatabaseAndAutoScan(t *testing.T) {
	home := t.TempDir()

	// 1. 构造模拟 Clash Verge 目录
	cvDir := clashVergeDirs(home)[0]
	if err := os.MkdirAll(filepath.Join(cvDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cvDir, "profiles.yaml"), []byte(`
current: u1
items:
  - uid: u1
    type: remote
    name: 主机场
    file: sub1.yaml
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cvDir, "profiles", "sub1.yaml"), []byte(`
proxies:
  - name: "Clash-JP-01"
    type: trojan
    server: 198.51.100.20
    port: 443
    password: pw1
`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. 构造模拟 v2rayN SQLite 数据库
	var v2DB string
	switch runtime.GOOS {
	case "darwin":
		v2DB = filepath.Join(home, "Library", "Application Support", "v2rayN", "guiConfigs", "guiNDB.db")
	default:
		v2DB = filepath.Join(home, ".local", "share", "v2rayN", "guiConfigs", "guiNDB.db")
	}
	if err := os.MkdirAll(filepath.Dir(v2DB), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", v2DB)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE SubItem (Id varchar primary key, Remarks varchar);
		CREATE TABLE ProfileItem (
			IndexId varchar primary key, ConfigType integer, Address varchar, Port integer, Ports varchar,
			Id varchar, AlterId integer, Security varchar, Network varchar, Remarks varchar,
			HeaderType varchar, RequestHost varchar, Path varchar, StreamSecurity varchar, AllowInsecure varchar,
			Subid varchar, Flow varchar, Sni varchar, Alpn varchar, Fingerprint varchar, PublicKey varchar, ShortId varchar
		);
		INSERT INTO SubItem VALUES ('s1', '自建');
		INSERT INTO ProfileItem VALUES (
			'p1', 5, '198.51.100.30', 443, '', 'uuid-1', 0, 'none', 'tcp', 'V2-US-Reality',
			'', '', '', 'reality', '', 's1', 'xtls-rprx-vision', 'example.org', '', 'chrome', 'pbk1', 'sid1'
		);
		INSERT INTO ProfileItem VALUES (
			'p2', 4, '198.51.100.31', 1080, '', 'sockspw', 0, 'socksuser', '', 'V2-JP-Socks',
			'', '', '', '', '', '', '', '', '', '', '', ''
		);
		INSERT INTO ProfileItem VALUES (
			'p3', 102, '', 0, '', '', 0, '', '', 'GroupShouldSkip',
			'', '', '', '', '', '', '', '', '', '', '', ''
		);
	`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}

	res, err := AutoScan(home, "all")
	if err != nil {
		t.Fatalf("AutoScan failed: %v", err)
	}
	if len(res.Sources) != 2 {
		t.Fatalf("expected 2 sources (clash + v2rayn), got %+v", res.Sources)
	}
	if len(res.Nodes) != 3 {
		t.Fatalf("expected 3 nodes total, got %d: %+v", len(res.Nodes), res.Nodes)
	}
}

func TestApplyEnvAndFailClosed(t *testing.T) {
	// 1. node 模式应覆写大小写 6 个变量并合并 loopback 到 NO_PROXY
	env := map[string]string{
		"http_proxy": "http://127.0.0.1:7897",
		"NO_PROXY":   ".internal.corp",
	}
	ApplyEnv(env, &store.ActiveProxy{
		Mode:     store.ProxyModeNode,
		ProxyURL: "http://127.0.0.1:28101",
		NoProxy:  []string{"127.0.0.1", "localhost", "::1", "10.0.0.0/8"},
	})
	for _, k := range ProxyEnvKeys {
		if env[k] != "http://127.0.0.1:28101" {
			t.Fatalf("expected %s=http://127.0.0.1:28101, got %q", k, env[k])
		}
	}
	for _, must := range []string{"127.0.0.1", "localhost", "::1", ".internal.corp", "10.0.0.0/8"} {
		if !strings.Contains(env["NO_PROXY"], must) || !strings.Contains(env["no_proxy"], must) {
			t.Fatalf("NO_PROXY missing %q: upper=%q lower=%q", must, env["NO_PROXY"], env["no_proxy"])
		}
	}

	// 2. direct 模式应清空全部 6 个变量
	ApplyEnv(env, &store.ActiveProxy{Mode: store.ProxyModeDirect})
	for _, k := range ProxyEnvKeys {
		if _, exists := env[k]; exists {
			t.Fatalf("direct mode should delete %s", k)
		}
	}

	// 3. Fail-Closed：直透本地端口未监听必须报错；监听后应放行
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // 立刻关闭使端口未监听

	rt := NewRuntimeManager(t.TempDir())
	st := &store.State{Settings: store.DefaultSettings()}
	acc := &store.Account{
		ID:    "acct_1",
		Alias: "work",
		Proxy: &store.ProxyBinding{
			Mode:           store.ProxyModeNode,
			NodeName:       "DeadLocal",
			PassthroughURL: "http://" + addr,
		},
	}
	if _, err := rt.EnsureAccountProxyReady(context.Background(), st, &NodeCatalog{}, acc); err == nil {
		t.Fatal("expected fail-closed error when local proxy port is not listening")
	}

	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	acc.Proxy.PassthroughURL = "http://" + ln2.Addr().String()
	got, err := rt.EnsureAccountProxyReady(context.Background(), st, &NodeCatalog{}, acc)
	if err != nil || got == nil || got.ProxyURL != acc.Proxy.PassthroughURL {
		t.Fatalf("expected ready passthrough proxy, got=%+v err=%v", got, err)
	}
}
