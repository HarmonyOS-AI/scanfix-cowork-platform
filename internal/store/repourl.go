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

// NormalizePRURL PR 链接归一：gitcode 的 /pulls/N、/pull/N、/merge_requests/N 统一为
// /merge_requests/N（网页有效形态；自动拉取与人工录入曾各存一种导致同 PR 重复行，2026-10-22 实证）。
// 解析不了的原样返回。
func NormalizePRURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return raw
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, p := range parts {
		if p == "pulls" || p == "pull" || p == "merge_requests" {
			if i+1 < len(parts) {
				u.Path = "/" + strings.Join(parts[:i], "/") + "/merge_requests/" + parts[i+1]
				return u.String()
			}
		}
	}
	return raw
}
