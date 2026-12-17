package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// ErrBridgeUnavailable 表示 Paseo 桥接插件未启动或 Unix Socket 不可达。
var ErrBridgeUnavailable = errors.New("paseo bridge unavailable")

// StatusResponse 是桥接插件 /status 接口响应。
type StatusResponse struct {
	OK            bool   `json:"ok"`
	PluginVersion string `json:"plugin_version"`
	ActiveAlias   string `json:"active_alias,omitempty"`
	ActiveID      string `json:"active_account_id,omitempty"`
	PaseoReady    bool   `json:"paseo_ready"`
}

// AgentInfo 描述一个在 Paseo 中存活的 Antigravity agent。
type AgentInfo struct {
	ID            string `json:"id"`
	Title         string `json:"title,omitempty"`
	Provider      string `json:"provider"`
	Status        string `json:"status"`
	Busy          bool   `json:"busy"`
	ActiveAccount string `json:"active_account,omitempty"`
}

// AgentsResponse 是 /agents 接口响应。
type AgentsResponse struct {
	Agents []AgentInfo `json:"agents"`
}

// ReloadRequest 发给 /reload 接口，指示桥接插件热重载空闲 Antigravity 会话。
type ReloadRequest struct {
	AgentID string `json:"agent_id,omitempty"` // 为空表示全部空闲 Antigravity agent
	Reason  string `json:"reason,omitempty"`
}

// ReloadItem 记录单个 agent 的热重载结果。
type ReloadItem struct {
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Action string `json:"action"` // "reloaded" | "skipped_busy" | "error"
	Error  string `json:"error,omitempty"`
}

// ReloadResponse 是 /reload 接口响应。
type ReloadResponse struct {
	Reloaded    int          `json:"reloaded"`
	SkippedBusy int          `json:"skipped_busy"`
	Failed      int          `json:"failed"`
	Items       []ReloadItem `json:"items"`
}

// Client 通过本地 0600 Unix Domain Socket 与 agyctl-bridge Paseo 插件通信。
type Client struct {
	SocketPath string
	httpClient *http.Client
}

// NewClient 创建桥接客户端。
func NewClient(socketPath string) *Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{
		SocketPath: socketPath,
		httpClient: &http.Client{
			Transport: transport,
			// 桥接插件逐个重启空闲会话，多会话重载可能超过 15 秒。
			Timeout: 90 * time.Second,
		},
	}
}

func (c *Client) checkSocket() error {
	if _, err := os.Stat(c.SocketPath); err != nil {
		return fmt.Errorf("%w (%s)", ErrBridgeUnavailable, c.SocketPath)
	}
	return nil
}

// Status 检查桥接插件连通性与当前活跃账号状态。
func (c *Client) Status(ctx context.Context) (*StatusResponse, error) {
	if err := c.checkSocket(); err != nil {
		return nil, err
	}
	var resp StatusResponse
	if err := c.doJSON(ctx, http.MethodGet, "/status", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ListAgents 列出当前 Paseo 中未归档的 Antigravity agent。
func (c *Client) ListAgents(ctx context.Context) ([]AgentInfo, error) {
	if err := c.checkSocket(); err != nil {
		return nil, err
	}
	var resp AgentsResponse
	if err := c.doJSON(ctx, http.MethodGet, "/agents", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Agents, nil
}

// Reload 通知桥接插件对空闲 Antigravity agent 执行原地会话热重载（不中断运行中回合）。
func (c *Client) Reload(ctx context.Context, req ReloadRequest) (*ReloadResponse, error) {
	if err := c.checkSocket(); err != nil {
		return nil, err
	}
	var resp ReloadResponse
	if err := c.doJSON(ctx, http.MethodPost, "/reload", req, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBridgeUnavailable, err)
	}
	defer resp.Body.Close()

	payload, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("paseo bridge HTTP %d: %s", resp.StatusCode, string(bytes.TrimSpace(payload)))
	}
	if out != nil && len(payload) > 0 {
		if err := json.Unmarshal(payload, out); err != nil {
			return fmt.Errorf("decode bridge response: %w", err)
		}
	}
	return nil
}
