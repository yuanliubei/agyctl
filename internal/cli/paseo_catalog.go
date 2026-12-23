package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"agyctl/internal/proxy"
	"agyctl/internal/store"
)

const betterAntigravityProvider = "better-paseo-antigravity"

func syncPaseoCatalog(ctx context.Context, st *store.Store) (bool, error) {
	paseoDir := strings.TrimSpace(os.Getenv("PASEO_HOME"))
	if paseoDir == "" {
		userDir, err := os.UserHomeDir()
		if err != nil {
			return false, err
		}
		paseoDir = filepath.Join(userDir, ".paseo")
	}
	configPath := filepath.Join(paseoDir, "config.json")
	original, err := os.ReadFile(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	var config map[string]any
	decoder := json.NewDecoder(bytes.NewReader(original))
	decoder.UseNumber()
	if err := decoder.Decode(&config); err != nil {
		return false, errors.New("无法解析 Paseo config.json")
	}
	pluginEnabled, _ := config["pluginsEnabled"].(bool)
	plugins, _ := config["plugins"].(map[string]any)
	bridgeEnabled := paseoPluginEnabled(plugins, "agyctl-bridge")
	providerEnabled := paseoPluginEnabled(plugins, betterAntigravityProvider)
	if !pluginEnabled || !bridgeEnabled || !providerEnabled {
		return false, nil
	}

	agents := configObject(config, "agents")
	providers := configObject(agents, "providers")
	provider := configObject(providers, betterAntigravityProvider)
	if provider["enabled"] == false {
		return false, nil
	}

	// 用落盘后的账号指针，避免并行切换时沿用过期的命令参数。
	active, err := st.ReadActivePointer()
	if err != nil {
		return false, err
	}
	if active == nil || active.ProfileHome == "" || active.ProfileCLIDir == "" {
		return false, errors.New("当前账号缺少隔离目录")
	}
	env := configObject(provider, "env")
	changed := false
	setEnv := func(k, v string) {
		if env[k] != v {
			env[k] = v
			changed = true
		}
	}
	delEnv := func(k string) {
		if _, ok := env[k]; ok {
			delete(env, k)
			changed = true
		}
	}

	setEnv("HOME", active.ProfileHome)
	setEnv("ANTIGRAVITY_HOME", active.ProfileCLIDir)
	setEnv("AGY_CLI_FORCE_FILE_TOKEN_STORAGE", "1")

	if active.Proxy != nil && active.Proxy.Mode == store.ProxyModeNode && strings.TrimSpace(active.Proxy.ProxyURL) != "" {
		for _, k := range proxy.ProxyEnvKeys {
			setEnv(k, active.Proxy.ProxyURL)
		}
		existingNoProxy, _ := env["NO_PROXY"].(string)
		existingLowerNoProxy, _ := env["no_proxy"].(string)
		merged := store.MergeNoProxyList([]string{existingNoProxy, existingLowerNoProxy}, active.Proxy.NoProxy)
		noProxyStr := strings.Join(merged, ",")
		setEnv("NO_PROXY", noProxyStr)
		setEnv("no_proxy", noProxyStr)
	} else {
		for _, k := range proxy.ProxyEnvKeys {
			delEnv(k)
		}
	}

	if changed {
		if err := writePaseoCatalogConfig(configPath, original, config); err != nil {
			return false, err
		}
	}

	// 即使文件未变化，也重试上一次可能失败的热加载。
	reloadCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	result, err := exec.CommandContext(reloadCtx, "paseo", "reload", "--home", paseoDir, "--json").Output()
	if err != nil {
		return false, fmt.Errorf("paseo reload 失败: %w", err)
	}
	var status struct {
		RestartRequiredPaths    []string `json:"restartRequiredPaths"`
		OverrideControlledPaths []string `json:"overrideControlledPaths"`
	}
	if err := json.Unmarshal(result, &status); err != nil {
		return false, errors.New("无法确认 Paseo 配置热加载结果")
	}
	for _, blocked := range append(status.RestartRequiredPaths, status.OverrideControlledPaths...) {
		if blocked == "agents" || blocked == "agents.providers" || strings.HasPrefix(blocked, "agents.providers."+betterAntigravityProvider) {
			return false, fmt.Errorf("Paseo 未应用供应商配置（%s）", blocked)
		}
	}
	return true, nil
}

func paseoPluginEnabled(plugins map[string]any, name string) bool {
	plugin, ok := plugins[name].(map[string]any)
	return ok && plugin["enabled"] != false
}

func configObject(parent map[string]any, key string) map[string]any {
	child, ok := parent[key].(map[string]any)
	if !ok {
		child = make(map[string]any)
		parent[key] = child
	}
	return child
}

func writePaseoCatalogConfig(path string, original []byte, config map[string]any) error {
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".agyctl-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(append(data, '\n'))
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	latest, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(latest, original) {
		return errors.New("Paseo 配置刚被修改，请重试切号")
	}
	return os.Rename(tmp.Name(), path)
}
