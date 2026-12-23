package proxy

import (
	"strings"

	"agyctl/internal/store"
)

// ProxyEnvKeys 为必须统一覆盖或清空的大小写 6 个代理环境变量，防止宿主机 shell 环境变量残留串代理。
var ProxyEnvKeys = []string{
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"ALL_PROXY",
	"http_proxy",
	"https_proxy",
	"all_proxy",
}

// ApplyEnv 将 ActiveProxy 应用到进程环境变量 map 中：
// - nil / inherit：不修改宿主机已有代理环境变量；
// - direct：主动清空大小写 6 个代理环境变量；
// - node：统一覆写大小写 6 个代理变量，并强制合并 127.0.0.1,localhost,::1 到 NO_PROXY 与 no_proxy。
func ApplyEnv(envMap map[string]string, active *store.ActiveProxy) {
	if envMap == nil || active == nil {
		return
	}
	switch active.Mode {
	case store.ProxyModeDirect:
		for _, k := range ProxyEnvKeys {
			delete(envMap, k)
		}
	case store.ProxyModeNode:
		proxyURL := strings.TrimSpace(active.ProxyURL)
		if proxyURL == "" {
			return
		}
		for _, k := range ProxyEnvKeys {
			envMap[k] = proxyURL
		}
		merged := store.MergeNoProxyList(
			[]string{envMap["NO_PROXY"], envMap["no_proxy"]},
			active.NoProxy,
		)
		noProxyStr := strings.Join(merged, ",")
		envMap["NO_PROXY"] = noProxyStr
		envMap["no_proxy"] = noProxyStr
	}
}
