// 仓库/PR URL → owner/repo 坐标解析（store 层持有实现，prsync 等上层包复用，避免循环依赖）。
package store

import (
	"fmt"
	"net/url"
	"strings"
)

// RepoCoords 从仓库 URL 解析 owner/repo（https://gitcode.com/owner/repo[.git]）。
func RepoCoords(raw string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("仓库地址非法: %q", raw)
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(u.Path, ".git"), "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("无法解析 owner/repo: %q", raw)
	}
	return parts[0], parts[1], nil
}

// PRURLCoords 从 PR 链接解析 owner/repo（https://gitcode.com/owner/repo/pull(s)/N，
// 容忍多余尾段；与 RepoCoords 的差别是不要求路径恰好两段）。
func PRURLCoords(raw string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("PR 地址非法: %q", raw)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("无法从 PR 地址解析 owner/repo: %q", raw)
	}
	return parts[0], strings.TrimSuffix(parts[1], ".git"), nil
}
