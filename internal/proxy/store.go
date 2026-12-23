package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Store 管理 ~/.config/agyctl/proxies.json 的 0600 原子读写。
type Store struct {
	Path string
}

// NewStore 返回基于指定路径的代理节点存储。
func NewStore(path string) *Store {
	return &Store{Path: path}
}

// Load 读取 proxies.json；不存在时返回空列表。
func (s *Store) Load() (*NodeCatalog, error) {
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &NodeCatalog{Version: proxyStoreVersion, Nodes: []Node{}}, nil
		}
		return nil, fmt.Errorf("read proxies file: %w", err)
	}
	var cat NodeCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return nil, fmt.Errorf("parse proxies file: %w", err)
	}
	if cat.Version == 0 {
		cat.Version = proxyStoreVersion
	}
	if cat.Nodes == nil {
		cat.Nodes = []Node{}
	}
	return &cat, nil
}

// Save 以 0600 权限原子落盘 proxies.json。
func (s *Store) Save(cat *NodeCatalog) error {
	if cat.Version == 0 {
		cat.Version = proxyStoreVersion
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal proxies: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(s.Path), ".proxies-*.tmp")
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
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, s.Path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// FindByID 按节点 ID 精确查找。
func FindByID(cat *NodeCatalog, id string) *Node {
	if cat == nil || id == "" {
		return nil
	}
	for i := range cat.Nodes {
		if cat.Nodes[i].ID == id {
			return &cat.Nodes[i]
		}
	}
	return nil
}

// Resolve 按 ID 或名称（精确优先，其次大小写不敏感精确匹配，最后唯一前缀/子串匹配）查找节点。
func Resolve(cat *NodeCatalog, query string) *Node {
	if cat == nil {
		return nil
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	for i := range cat.Nodes {
		if cat.Nodes[i].ID == q {
			return &cat.Nodes[i]
		}
	}
	for i := range cat.Nodes {
		if cat.Nodes[i].Name == q {
			return &cat.Nodes[i]
		}
	}
	qLower := strings.ToLower(q)
	for i := range cat.Nodes {
		if strings.ToLower(cat.Nodes[i].Name) == qLower {
			return &cat.Nodes[i]
		}
	}
	var matched *Node
	for i := range cat.Nodes {
		if strings.Contains(strings.ToLower(cat.Nodes[i].Name), qLower) {
			if matched != nil {
				return nil // 多重匹配不猜，避免绑错节点
			}
			matched = &cat.Nodes[i]
		}
	}
	return matched
}

// UpsertNode 按 Fingerprint 去重更新或新增节点，返回落库后的节点和是否新建。
func UpsertNode(cat *NodeCatalog, incoming Node, now time.Time) (*Node, bool, error) {
	if incoming.Fingerprint == "" {
		incoming.Fingerprint = ComputeFingerprint(incoming.Protocol, incoming.Server, incoming.Port, incoming.MihomoConfig, incoming.Passthrough)
	}
	incoming.Name = strings.TrimSpace(incoming.Name)
	if incoming.Name == "" {
		incoming.Name = fmt.Sprintf("%s-%s", incoming.Protocol, incoming.MaskEndpoint())
	}

	for i := range cat.Nodes {
		if cat.Nodes[i].Fingerprint == incoming.Fingerprint {
			cat.Nodes[i].Name = ensureUniqueName(cat, incoming.Name, cat.Nodes[i].ID)
			cat.Nodes[i].Protocol = incoming.Protocol
			cat.Nodes[i].Server = incoming.Server
			cat.Nodes[i].Port = incoming.Port
			cat.Nodes[i].Source = incoming.Source
			cat.Nodes[i].SourceDetail = incoming.SourceDetail
			cat.Nodes[i].MihomoConfig = incoming.MihomoConfig
			cat.Nodes[i].Passthrough = incoming.Passthrough
			cat.Nodes[i].UpdatedAt = now
			return &cat.Nodes[i], false, nil
		}
	}

	if incoming.ID == "" {
		id, err := NewNodeID()
		if err != nil {
			return nil, false, err
		}
		incoming.ID = id
	}
	incoming.Name = ensureUniqueName(cat, incoming.Name, incoming.ID)
	incoming.CreatedAt = now
	incoming.UpdatedAt = now
	cat.Nodes = append(cat.Nodes, incoming)
	return &cat.Nodes[len(cat.Nodes)-1], true, nil
}

// RemoveNode 从节点库删除指定 ID 的节点。
func RemoveNode(cat *NodeCatalog, id string) (*Node, bool) {
	for i := range cat.Nodes {
		if cat.Nodes[i].ID == id {
			removed := cat.Nodes[i]
			cat.Nodes = append(cat.Nodes[:i], cat.Nodes[i+1:]...)
			return &removed, true
		}
	}
	return nil, false
}

func ensureUniqueName(cat *NodeCatalog, preferred, selfID string) string {
	base := strings.TrimSpace(preferred)
	if base == "" {
		base = "node"
	}
	conflict := func(cand string) bool {
		for _, n := range cat.Nodes {
			if n.ID != selfID && strings.EqualFold(n.Name, cand) {
				return true
			}
		}
		return false
	}
	if !conflict(base) {
		return base
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s #%d", base, i)
		if !conflict(cand) {
			return cand
		}
	}
	return fmt.Sprintf("%s-%s", base, selfID)
}
