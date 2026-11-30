package app

import "runtime"

// dogeUserAgent 返回 doge 的模型网关 User-Agent（库默认会被覆盖）。
// 格式与旧版 ai.Version 拼接保持一致："doge/<version> (<goos> <goarch>)"。
func dogeUserAgent(version string) string {
	if version == "" {
		version = "unknown"
	}
	return "doge/" + version + " (" + runtime.GOOS + " " + runtime.GOARCH + ")"
}
