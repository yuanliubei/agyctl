package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"agyctl/internal/store"

	"gopkg.in/yaml.v3"
)

// RuntimeManager 管理单实例本地多端口代理内核（复用本机 Clash Verge / v2rayN / 系统 Mihomo）。
type RuntimeManager struct {
	RuntimeDir string
	KernelBin  string // 可选覆盖，空时自动探测
}

// RuntimeStatus 描述本地多端口代理内核的运行与监听状态。
type RuntimeStatus struct {
	KernelPath    string       `json:"kernel_path,omitempty"`
	KernelFound   bool         `json:"kernel_found"`
	Running       bool         `json:"running"`
	PID           int          `json:"pid,omitempty"`
	ConfigPath    string       `json:"config_path"`
	LogPath       string       `json:"log_path"`
	NeedsManaged  bool         `json:"needs_managed"`
	ConfigChanged bool         `json:"config_changed"`
	Ports         []PortStatus `json:"ports,omitempty"`
}

// PortStatus 描述单个账号绑定端口的监听状态。
type PortStatus struct {
	AccountID    string `json:"account_id"`
	AccountAlias string `json:"account_alias"`
	NodeID       string `json:"node_id"`
	NodeName     string `json:"node_name"`
	LocalPort    int    `json:"local_port"`
	Passthrough  string `json:"passthrough,omitempty"`
	Listening    bool   `json:"listening"`
}

// NewRuntimeManager 创建基于 runtime 目录的代理内核管理器。
func NewRuntimeManager(runtimeDir string) *RuntimeManager {
	return &RuntimeManager{RuntimeDir: runtimeDir}
}

func (m *RuntimeManager) ConfigPath() string { return filepath.Join(m.RuntimeDir, "mihomo.yaml") }
func (m *RuntimeManager) HashPath() string   { return filepath.Join(m.RuntimeDir, "config.sha256") }
func (m *RuntimeManager) PIDPath() string    { return filepath.Join(m.RuntimeDir, "mihomo.pid") }
func (m *RuntimeManager) LogPath() string    { return filepath.Join(m.RuntimeDir, "mihomo.log") }

// ResolveKernel 按优先级自动查找本机 Mihomo 内核（优先复用 Clash Verge / v2rayN 自带内核）。
func (m *RuntimeManager) ResolveKernel() (string, error) {
	if custom := strings.TrimSpace(m.KernelBin); custom != "" {
		if isExecutableFile(custom) {
			return custom, nil
		}
		return "", fmt.Errorf("指定的代理内核不可执行: %s", custom)
	}
	if envBin := strings.TrimSpace(os.Getenv("AGYCTL_PROXY_BIN")); envBin != "" {
		if isExecutableFile(envBin) {
			return envBin, nil
		}
		return "", fmt.Errorf("AGYCTL_PROXY_BIN=%s 不存在或不可执行", envBin)
	}
	for _, name := range []string{"mihomo", "clash-meta", "verge-mihomo"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}

	home, _ := os.UserHomeDir()
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Clash Verge.app/Contents/MacOS/verge-mihomo",
			"/Applications/Clash Verge.app/Contents/MacOS/verge-mihomo-alpha",
			"/Applications/Mihomo Party.app/Contents/Resources/sidecar/mihomo",
			filepath.Join(home, "Library", "Application Support", "v2rayN", "bin", "mihomo", "mihomo"),
			"/opt/homebrew/bin/mihomo",
			"/usr/local/bin/mihomo",
		}
	case "windows":
		appData := os.Getenv("APPDATA")
		candidates = []string{
			filepath.Join(appData, "v2rayN", "bin", "mihomo", "mihomo.exe"),
		}
	default:
		candidates = []string{
			filepath.Join(home, ".local", "share", "v2rayN", "bin", "mihomo", "mihomo"),
			filepath.Join(home, ".config", "v2rayN", "bin", "mihomo", "mihomo"),
			"/usr/local/bin/mihomo",
			"/usr/bin/mihomo",
		}
	}
	for _, cand := range candidates {
		if isExecutableFile(cand) {
			return cand, nil
		}
	}
	return "", errors.New("未找到本机 Mihomo 代理内核（未检测到 Clash Verge / v2rayN 内置内核或 mihomo 命令；可运行 `brew install mihomo` 安装，或设置 AGYCTL_PROXY_BIN）")
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode()&0o111 != 0
}

// AllocatePort 为账号分配一个稳定、不冲突、当前未被系统占用的本机端口。
func AllocatePort(st *store.State) (int, error) {
	start := store.DefaultProxyPortStart
	if st != nil && st.Settings.ProxyPortStart > 0 {
		start = st.Settings.ProxyPortStart
	}
	used := make(map[int]struct{})
	if st != nil {
		for _, acc := range st.Accounts {
			if acc.Proxy != nil && acc.Proxy.LocalPort > 0 {
				used[acc.Proxy.LocalPort] = struct{}{}
			}
		}
	}
	for port := start; port < start+500; port++ {
		if _, exists := used[port]; exists {
			continue
		}
		if isPortAvailable(port) {
			return port, nil
		}
	}
	return 0, fmt.Errorf("端口段 %d-%d 内未找到可用本地端口", start, start+499)
}

func isPortAvailable(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// ProbePort 毫秒级探测本机回环端口是否正在监听（用于 Fail-Closed 断流检查）。
func ProbePort(port int, timeout time.Duration) bool {
	if port <= 0 {
		return false
	}
	if timeout <= 0 {
		timeout = 400 * time.Millisecond
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// ProbeProxyURL 探测任意本地或远程代理地址 TCP 端口是否可达。
func ProbeProxyURL(rawURL string, timeout time.Duration) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Host
	if u.Port() == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			host += ":443"
		case "socks5", "socks5h":
			host += ":1080"
		default:
			host += ":80"
		}
	}
	if timeout <= 0 {
		timeout = 500 * time.Millisecond
	}
	conn, err := net.DialTimeout("tcp", host, timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

type managedBinding struct {
	Account store.Account
	Node    Node
}

func collectManagedBindings(st *store.State, cat *NodeCatalog) ([]managedBinding, []error) {
	if st == nil {
		return nil, nil
	}
	var bindings []managedBinding
	var errs []error
	for _, acc := range st.Accounts {
		if acc.Proxy == nil || acc.Proxy.EffectiveMode() != store.ProxyModeNode {
			continue
		}
		if acc.Proxy.PassthroughURL != "" {
			continue
		}
		if acc.Proxy.LocalPort <= 0 || acc.Proxy.NodeID == "" {
			errs = append(errs, fmt.Errorf("账号 %s 的代理绑定缺少节点或本地端口，请重新运行 `agyctl proxy bind %s`", acc.Alias, acc.Alias))
			continue
		}
		node := FindByID(cat, acc.Proxy.NodeID)
		if node == nil {
			errs = append(errs, fmt.Errorf("账号 %s 绑定的节点 %s (%s) 已不存在，请重新绑定或解绑", acc.Alias, acc.Proxy.NodeName, acc.Proxy.NodeID))
			continue
		}
		bindings = append(bindings, managedBinding{Account: acc, Node: *node})
	}
	sort.Slice(bindings, func(i, j int) bool {
		return bindings[i].Account.Proxy.LocalPort < bindings[j].Account.Proxy.LocalPort
	})
	return bindings, errs
}

// RenderMihomoConfig 生成严格隔离的单实例多端口 Mihomo YAML 配置（listeners[].proxy 硬绑定，无规则回退）。
func RenderMihomoConfig(st *store.State, cat *NodeCatalog) ([]byte, []int, error) {
	bindings, errs := collectManagedBindings(st, cat)
	if len(errs) > 0 {
		return nil, nil, errs[0]
	}
	if len(bindings) == 0 {
		return nil, nil, nil
	}

	listeners := make([]map[string]any, 0, len(bindings))
	proxies := make([]map[string]any, 0, len(bindings))
	ports := make([]int, 0, len(bindings))
	seenNode := make(map[string]struct{})

	for _, b := range bindings {
		port := b.Account.Proxy.LocalPort
		ports = append(ports, port)
		listeners = append(listeners, map[string]any{
			"name":   "agy-" + b.Account.ID,
			"type":   "mixed",
			"port":   port,
			"listen": "127.0.0.1",
			"proxy":  b.Node.ID,
		})
		if _, ok := seenNode[b.Node.ID]; !ok {
			seenNode[b.Node.ID] = struct{}{}
			pMap := make(map[string]any, len(b.Node.MihomoConfig)+1)
			for k, v := range b.Node.MihomoConfig {
				pMap[k] = v
			}
			pMap["name"] = b.Node.ID
			proxies = append(proxies, pMap)
		}
	}

	doc := map[string]any{
		"mode":      "rule",
		"log-level": "warning",
		"allow-lan": false,
		"ipv6":      true,
		"listeners": listeners,
		"proxies":   proxies,
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		return nil, nil, fmt.Errorf("生成 Mihomo 配置失败: %w", err)
	}
	return data, ports, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// EnsureRunning 确保本地多端口代理内核已按最新绑定配置运行；若无任何托管节点则保持零进程（如曾运行则停止）。
func (m *RuntimeManager) EnsureRunning(ctx context.Context, st *store.State, cat *NodeCatalog) error {
	cfgBytes, ports, err := RenderMihomoConfig(st, cat)
	if err != nil {
		return err
	}
	if len(ports) == 0 {
		// 没有任何账号绑定托管协议节点：保持零常驻进程。
		_ = m.Stop()
		return nil
	}

	hash := sha256Hex(cfgBytes)
	running, pid := m.currentProcess()
	if running && pid > 0 {
		prevHash, _ := os.ReadFile(m.HashPath())
		if strings.TrimSpace(string(prevHash)) == hash && allPortsListening(ports) {
			return nil
		}
	}
	return m.restartWithConfig(ctx, cfgBytes, hash, ports)
}

// Restart 强制重新生成配置并重启本地多端口代理内核。
func (m *RuntimeManager) Restart(ctx context.Context, st *store.State, cat *NodeCatalog) error {
	cfgBytes, ports, err := RenderMihomoConfig(st, cat)
	if err != nil {
		return err
	}
	if len(ports) == 0 {
		return m.Stop()
	}
	return m.restartWithConfig(ctx, cfgBytes, sha256Hex(cfgBytes), ports)
}

func (m *RuntimeManager) restartWithConfig(ctx context.Context, cfgBytes []byte, hash string, ports []int) error {
	kernel, err := m.ResolveKernel()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.RuntimeDir, 0o700); err != nil {
		return fmt.Errorf("创建代理运行目录失败: %w", err)
	}

	// 先写临时文件并用 `mihomo -t` 做语法校验，防止坏节点导致已有代理挂掉。
	tmpCfg := filepath.Join(m.RuntimeDir, ".mihomo-check.yaml")
	if err := os.WriteFile(tmpCfg, cfgBytes, 0o600); err != nil {
		return err
	}
	defer os.Remove(tmpCfg)

	testCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	testCmd := exec.CommandContext(testCtx, kernel, "-d", m.RuntimeDir, "-t", "-f", tmpCfg)
	out, tErr := testCmd.CombinedOutput()
	cancel()
	if tErr != nil {
		return fmt.Errorf("代理节点配置校验失败（内核拒绝加载）: %v\n%s", tErr, strings.TrimSpace(string(out)))
	}

	// 停止旧实例，确保端口释放后再起新实例。
	if err := m.Stop(); err != nil {
		return err
	}

	if err := os.WriteFile(m.ConfigPath(), cfgBytes, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(m.HashPath(), []byte(hash+"\n"), 0o600); err != nil {
		return err
	}

	logFile, err := os.OpenFile(m.LogPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()

	cmd := exec.Command(kernel, "-d", m.RuntimeDir, "-f", m.ConfigPath())
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	detachProcess(cmd)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动本地代理内核失败: %w", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()

	if err := os.WriteFile(m.PIDPath(), []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		return err
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if allPortsListening(ports) {
			return nil
		}
		if !isManagedProcessAlive(pid) {
			logBytes, _ := os.ReadFile(m.LogPath())
			return fmt.Errorf("本地代理内核启动后异常退出: %s", strings.TrimSpace(string(logBytes)))
		}
		time.Sleep(120 * time.Millisecond)
	}

	var missing []string
	for _, p := range ports {
		if !ProbePort(p, 200*time.Millisecond) {
			missing = append(missing, strconv.Itoa(p))
		}
	}
	return fmt.Errorf("本地代理内核启动超时，端口未就绪: %s（日志: %s）", strings.Join(missing, ","), m.LogPath())
}

// Stop 安全停止由 agyctl 启动的本地 Mihomo 代理内核。
func (m *RuntimeManager) Stop() error {
	running, pid := m.currentProcess()
	if !running || pid <= 0 {
		_ = os.Remove(m.PIDPath())
		return nil
	}
	if err := terminateProcess(pid); err != nil {
		return err
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !isManagedProcessAlive(pid) {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	_ = os.Remove(m.PIDPath())
	return nil
}

// Status 返回当前代理内核与各账号绑定端口的健康状态。
func (m *RuntimeManager) Status(st *store.State, cat *NodeCatalog) RuntimeStatus {
	kernel, kErr := m.ResolveKernel()
	running, pid := m.currentProcess()
	stat := RuntimeStatus{
		KernelPath:  kernel,
		KernelFound: kErr == nil,
		Running:     running,
		PID:         pid,
		ConfigPath:  m.ConfigPath(),
		LogPath:     m.LogPath(),
	}

	if st != nil {
		for _, acc := range st.Accounts {
			if acc.Proxy == nil || acc.Proxy.EffectiveMode() != store.ProxyModeNode {
				continue
			}
			ps := PortStatus{
				AccountID:    acc.ID,
				AccountAlias: acc.Alias,
				NodeID:       acc.Proxy.NodeID,
				NodeName:     acc.Proxy.NodeName,
				LocalPort:    acc.Proxy.LocalPort,
				Passthrough:  acc.Proxy.PassthroughURL,
			}
			if ps.Passthrough != "" {
				ps.Listening = ProbeProxyURL(ps.Passthrough, 300*time.Millisecond)
			} else if ps.LocalPort > 0 {
				stat.NeedsManaged = true
				ps.Listening = ProbePort(ps.LocalPort, 300*time.Millisecond)
			}
			stat.Ports = append(stat.Ports, ps)
		}
	}

	if stat.NeedsManaged {
		if cfgBytes, _, err := RenderMihomoConfig(st, cat); err == nil && len(cfgBytes) > 0 {
			prevHash, _ := os.ReadFile(m.HashPath())
			stat.ConfigChanged = strings.TrimSpace(string(prevHash)) != sha256Hex(cfgBytes)
		}
	}
	return stat
}

// EnsureAccountProxyReady 为指定账号做启动前代理就绪检查（Fail-Closed）：
// - inherit / direct：直接返回对应 ActiveProxy（不启内核）；
// - node（本地直透）：校验该本地端口存活，不通则直接报错；
// - node（托管端口）：若端口未通则自动拉起 Mihomo，仍不通则直接报错拦截，绝不降级直连。
func (m *RuntimeManager) EnsureAccountProxyReady(ctx context.Context, st *store.State, cat *NodeCatalog, acc *store.Account) (*store.ActiveProxy, error) {
	active := store.ResolveActiveProxy(acc, st.Settings)
	if active == nil || active.Mode != store.ProxyModeNode {
		return active, nil
	}
	// 纯本地无密直透代理
	if active.LocalPort == 0 && active.ProxyURL != "" {
		if !ProbeProxyURL(active.ProxyURL, 500*time.Millisecond) {
			return nil, fmt.Errorf("账号 %s 绑定的本地代理 %s 未监听（Fail-Closed 已拦截启动，避免泄露本机 IP）", acc.Alias, active.ProxyURL)
		}
		return active, nil
	}
	// 托管多端口内核
	if !ProbePort(active.LocalPort, 300*time.Millisecond) {
		if err := m.EnsureRunning(ctx, st, cat); err != nil {
			return nil, fmt.Errorf("账号 %s 绑定的代理节点 %s 启动失败（Fail-Closed 已拦截，避免泄露本机 IP）: %w", acc.Alias, active.NodeName, err)
		}
	}
	if !ProbePort(active.LocalPort, 500*time.Millisecond) {
		return nil, fmt.Errorf("账号 %s 绑定的代理端口 127.0.0.1:%d 不可达（Fail-Closed 已拦截启动，请运行 `agyctl proxy status` 排查）", acc.Alias, active.LocalPort)
	}
	return active, nil
}

func (m *RuntimeManager) currentProcess() (bool, int) {
	raw, err := os.ReadFile(m.PIDPath())
	if err != nil {
		return false, 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return false, 0
	}
	if !isManagedProcessAlive(pid) {
		return false, 0
	}
	return true, pid
}

func allPortsListening(ports []int) bool {
	for _, p := range ports {
		if !ProbePort(p, 250*time.Millisecond) {
			return false
		}
	}
	return true
}

// ProbeResult 表示按需手工节点测试结果（仅用户运行 `agyctl proxy test` 时触发）。
type ProbeResult struct {
	OK        bool          `json:"ok"`
	LatencyMs int64         `json:"latency_ms"`
	ExitIP    string        `json:"exit_ip,omitempty"`
	Error     string        `json:"error,omitempty"`
}

// TestProxyURL 通过指定本地代理端口做单次轻量外网连通性测试，返回出口 IP 与延迟。
func TestProxyURL(ctx context.Context, rawProxyURL string) ProbeResult {
	pu, err := url.Parse(strings.TrimSpace(rawProxyURL))
	if err != nil {
		return ProbeResult{Error: fmt.Sprintf("无效代理地址: %v", err)}
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyURL(pu),
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 12 * time.Second}

	endpoints := []string{
		"https://api.ipify.org",
		"https://ifconfig.me/ip",
	}
	var lastErr error
	for _, ep := range endpoints {
		start := time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "curl/8.0")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 256))
		_ = resp.Body.Close()
		if rErr != nil || resp.StatusCode != 200 {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			continue
		}
		ip := strings.TrimSpace(string(body))
		return ProbeResult{
			OK:        true,
			LatencyMs: time.Since(start).Milliseconds(),
			ExitIP:    ip,
		}
	}
	return ProbeResult{Error: fmt.Sprintf("连通性测试失败: %v", lastErr)}
}

// TestSingleNode 使用临时端口验证尚未绑定账号的单个节点连通性，测完立即退出内核。
func (m *RuntimeManager) TestSingleNode(ctx context.Context, node Node) ProbeResult {
	if node.Passthrough != "" {
		return TestProxyURL(ctx, node.Passthrough)
	}
	kernel, err := m.ResolveKernel()
	if err != nil {
		return ProbeResult{Error: err.Error()}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return ProbeResult{Error: err.Error()}
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	tmpDir, err := os.MkdirTemp("", "agyctl-proxy-test-*")
	if err != nil {
		return ProbeResult{Error: err.Error()}
	}
	defer os.RemoveAll(tmpDir)

	pMap := make(map[string]any, len(node.MihomoConfig)+1)
	for k, v := range node.MihomoConfig {
		pMap[k] = v
	}
	pMap["name"] = "test-node"
	doc := map[string]any{
		"mode":      "rule",
		"log-level": "error",
		"allow-lan": false,
		"listeners": []map[string]any{{
			"name":   "test-in",
			"type":   "mixed",
			"port":   port,
			"listen": "127.0.0.1",
			"proxy":  "test-node",
		}},
		"proxies": []map[string]any{pMap},
	}
	cfgBytes, err := yaml.Marshal(doc)
	if err != nil {
		return ProbeResult{Error: err.Error()}
	}
	cfgPath := filepath.Join(tmpDir, "test.yaml")
	if err := os.WriteFile(cfgPath, cfgBytes, 0o600); err != nil {
		return ProbeResult{Error: err.Error()}
	}

	cmd := exec.CommandContext(ctx, kernel, "-d", tmpDir, "-f", cfgPath)
	if err := cmd.Start(); err != nil {
		return ProbeResult{Error: fmt.Sprintf("启动测试内核失败: %v", err)}
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if ProbePort(port, 150*time.Millisecond) {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !ProbePort(port, 200*time.Millisecond) {
		return ProbeResult{Error: "临时代理端口未能就绪，请检查节点参数是否有效"}
	}
	return TestProxyURL(ctx, fmt.Sprintf("http://127.0.0.1:%d", port))
}
