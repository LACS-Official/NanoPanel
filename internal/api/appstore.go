package api

// 应用商店远程更新：从 GitHub 仓库拉取最新的 manifest.json 与应用脚本，
// 原地合并（保留 config.env / installed_version 等运行时状态）。
// 仓库与分支可通过环境变量 NP_APPS_REPO / NP_APPS_BRANCH 覆盖，
// GITHUB_MIRROR 为完整前缀（如 https://ghfast.top/https://github.com）。
//
// 同一套落盘逻辑（applyAppsBundle）也服务于站内升级：完整安装包自带 apps/
// 目录，升级时直接合并进本地应用商店，新增应用不必重新安装面板才可见。

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// repoAppsURL 返回清单目录的下载基址（以 / 结尾）。
// 走 raw.githubusercontent 通道（比 github.com/raw 重定向兼容性好），
// GITHUB_MIRROR 为完整前缀（如 https://ghfast.top/https://github.com）时，
// 把前缀中的 github.com 换成 raw.githubusercontent.com。
func (s *Server) repoAppsURL() string {
	if s.appsRepoURL != "" {
		return s.appsRepoURL // 测试注入
	}
	repo := os.Getenv("NP_APPS_REPO")
	if repo == "" {
		repo = "LACS-Official/NanoPanel"
	}
	branch := os.Getenv("NP_APPS_BRANCH")
	if branch == "" {
		branch = "main"
	}
	raw := "https://raw.githubusercontent.com/" + repo + "/" + branch + "/deploy/apps/"
	if mirror := os.Getenv("GITHUB_MIRROR"); mirror != "" {
		// https://ghfast.top/https://github.com → https://ghfast.top/https://raw.githubusercontent.com
		raw = strings.Replace(mirror, "://github.com", "://raw.githubusercontent.com", 1) + "/" + repo + "/" + branch + "/deploy/apps/"
	}
	return raw
}

// appUpdateHTTPClient 远程拉取专用客户端。
var appUpdateHTTPClient = &http.Client{Timeout: 90 * time.Second}

// fetchRepoFile 拉取仓库文件，404 视为不存在返回 (nil, nil)。
func fetchRepoFile(base, name string) ([]byte, error) {
	resp, err := appUpdateHTTPClient.Get(base + name)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, name)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

// updatedApp 应用商店更新结果中的单个应用。
type updatedApp struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// appScriptNames 应用脚本清单：前三个必需，config.sh 可选（无 config 字段的应用没有）。
var appScriptNames = []string{"install.sh", "remove.sh", "status.sh", "config.sh"}

// applyAppsBundle 把一份应用商店内容（清单 + 脚本源目录）合并落盘到本地。
// 只写清单声明应用的脚本文件，绝不触碰 config.env 等运行时状态；
// 清单在全部脚本就位后最后写入，中途失败不会留下「清单指向了缺失脚本」的半套状态。
// 返回每个应用的 ID 与版本。
func applyAppsBundle(appsDir, manifestPath string, manifest []byte, srcDir string) ([]updatedApp, error) {
	var probe appManifestFile
	if err := json.Unmarshal(manifest, &probe); err != nil {
		return nil, fmt.Errorf("清单不是合法 JSON: %w", err)
	}
	if len(probe.Apps) == 0 {
		return nil, fmt.Errorf("清单没有任何应用")
	}
	for _, a := range probe.Apps {
		if !appIDRe.MatchString(a.ID) {
			return nil, fmt.Errorf("清单含非法应用 ID: %s", a.ID)
		}
	}
	for _, a := range probe.Apps {
		dir := filepath.Join(appsDir, a.ID)
		if err := os.MkdirAll(dir, 0750); err != nil {
			return nil, fmt.Errorf("创建应用目录失败: %w", err)
		}
		for i, sc := range appScriptNames {
			data, err := os.ReadFile(filepath.Join(srcDir, a.ID, sc))
			if err != nil {
				if i < 3 {
					return nil, fmt.Errorf("%s 缺少 %s: %w", a.ID, sc, err)
				}
				continue // config.sh 可选
			}
			if err := os.WriteFile(filepath.Join(dir, sc), data, 0750); err != nil {
				return nil, fmt.Errorf("写入 %s/%s 失败: %w", a.ID, sc, err)
			}
		}
	}
	// 清单最后落盘：全部脚本就位后生效。
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0750); err != nil {
		return nil, fmt.Errorf("创建清单目录失败: %w", err)
	}
	if err := os.WriteFile(manifestPath, manifest, 0640); err != nil {
		return nil, fmt.Errorf("写入清单失败: %w", err)
	}
	out := make([]updatedApp, 0, len(probe.Apps))
	for _, a := range probe.Apps {
		out = append(out, updatedApp{ID: a.ID, Version: a.Version})
	}
	return out, nil
}

// UpdateManifest 从远程仓库更新应用清单与脚本。
func (s *Server) UpdateManifest(w http.ResponseWriter, r *http.Request) {
	base := s.repoAppsURL()

	manifest, err := fetchRepoFile(base, "manifest.json")
	if err != nil {
		fail(w, http.StatusBadGateway, "拉取清单失败: "+err.Error())
		return
	}
	if manifest == nil {
		fail(w, http.StatusBadGateway, "远程仓库没有 manifest.json（仓库尚未发布，或 NP_APPS_REPO 配置的路径不正确）")
		return
	}
	// 先校验清单再下载脚本，明显损坏的清单不浪费流量。
	var probe appManifestFile
	if err := json.Unmarshal(manifest, &probe); err != nil {
		fail(w, http.StatusBadGateway, "远程清单损坏: "+err.Error())
		return
	}
	if len(probe.Apps) == 0 {
		fail(w, http.StatusBadGateway, "远程清单没有任何应用")
		return
	}
	for _, a := range probe.Apps {
		if !appIDRe.MatchString(a.ID) {
			fail(w, http.StatusBadGateway, "远程清单含非法应用 ID: "+a.ID)
			return
		}
	}

	// 原子性：全部脚本先落到临时目录，再由 applyAppsBundle 统一搬进应用商店。
	tmp, err := os.MkdirTemp("", "nanopanel-apps-")
	if err != nil {
		fail(w, http.StatusInternalServerError, "创建临时目录失败: "+err.Error())
		return
	}
	defer os.RemoveAll(tmp)
	for _, a := range probe.Apps {
		for _, sc := range appScriptNames {
			data, err := fetchRepoFile(base, a.ID+"/"+sc)
			if err != nil {
				fail(w, http.StatusBadGateway, "拉取 "+a.ID+"/"+sc+" 失败: "+err.Error())
				return
			}
			if data == nil {
				if sc == "config.sh" {
					continue // 可选脚本，远程没有就跳过
				}
				fail(w, http.StatusBadGateway, "远程缺少 "+a.ID+"/"+sc)
				return
			}
			dst := filepath.Join(tmp, a.ID, sc)
			if err := os.MkdirAll(filepath.Dir(dst), 0750); err != nil {
				fail(w, http.StatusInternalServerError, "暂存脚本失败: "+err.Error())
				return
			}
			if err := os.WriteFile(dst, data, 0750); err != nil {
				fail(w, http.StatusInternalServerError, "暂存脚本失败: "+err.Error())
				return
			}
		}
	}

	s.mu.RLock()
	appsDir, manifestPath := s.cfg.AppsDir, s.cfg.ManifestPath
	s.mu.RUnlock()

	results, err := applyAppsBundle(appsDir, manifestPath, manifest, tmp)
	if err != nil {
		fail(w, http.StatusInternalServerError, "应用商店更新失败: "+err.Error())
		return
	}

	s.audit(r, "app", "更新应用商店清单", fmt.Sprintf("%d 个应用", len(results)))
	ok(w, map[string]interface{}{
		"msg":    "清单已更新",
		"apps":   results,
		"count":  len(results),
		"source": regexp.MustCompile(`\?.*`).ReplaceAllString(base, ""),
	})
}
