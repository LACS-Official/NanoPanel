package api

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"nanopanel/internal/version"
)

// updateArch 返回当前运行架构对应的发布资产后缀。
func updateArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "amd64"
	case "arm64":
		return "arm64"
	case "arm":
		return "armv7"
	}
	return ""
}

// StartAutoUpdate 启动后台自动更新检查：启动后延迟 5 分钟做首次检查，
// 之后每小时轮询一次；当开启自动更新且当前小时等于配置的检查小时时，
// 发现新版本会推送 "update" 通知并在开启自动更新时下载安装。
func (s *Server) StartAutoUpdate(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Minute):
		}
		s.autoUpdateTick()
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.autoUpdateTick()
			}
		}
	}()
}

// autoUpdateTick 执行一次后台检查：仅在开启自动更新且当前小时匹配时动作。
func (s *Server) autoUpdateTick() {
	s.mu.RLock()
	auto := s.cfg.AutoUpdate
	hour := s.cfg.UpdateCheckHour
	s.mu.RUnlock()
	if !auto {
		return
	}
	if time.Now().Hour() != hour {
		return
	}
	if _, err := s.checkAndApplyUpdate(true); err != nil {
		log.Printf("自动更新失败: %v", err)
	}
}

// checkAndApplyUpdate 检查最新版本；apply=true 时在发现新版本后执行安装。
// 发现新版本时始终推送 "update" 通知（自动更新提示自动安装，手动检查提示手动升级）。
func (s *Server) checkAndApplyUpdate(apply bool) (UpdateInfo, error) {
	return s.checkAndApplyUpdateWithLog(apply, nil)
}

// checkAndApplyUpdateWithLog 与 checkAndApplyUpdate 相同，但把每一步输出到 logf。
// 手动升级的 SSE 接口传入实时回调；后台自动更新传 nil，走服务端日志。
func (s *Server) checkAndApplyUpdateWithLog(apply bool, logf updateLogf) (UpdateInfo, error) {
	if logf == nil {
		logf = func(format string, args ...interface{}) {
			log.Printf("更新: "+format, args...)
		}
	}
	logf("正在探测最新版本...")
	info := UpdateInfo{
		CurrentVersion: version.Version,
		CheckedAt:      time.Now().UTC().Format(time.RFC3339),
		Status:         "unknown",
	}
	tag, url, err := latestReleaseTag()
	if err != nil {
		info.Status = "unreachable"
		info.Message = err.Error()
		return info, err
	}
	info.LatestVersion = tag
	info.ReleaseURL = url
	info.Status = "ok"
	logf("版本检查完成：当前 %s，最新 %s", fmtVer(version.Version), fmtVer(tag))
	if !VersionGreater(tag, version.Version) {
		info.HasUpdate = false
		info.Message = "已是最新版本"
		return info, nil
	}
	info.HasUpdate = true
	info.Message = "发现新版本 v" + tag
	s.notifyAsync("update", "NanoPanel 发现新版本 v"+tag,
		fmt.Sprintf("当前版本 %s，最新版本 v%s。%s", version.Version, tag,
			map[bool]string{true: "将自动下载并安装，请留意后续升级结果通知。",
				false: "可前往「关于」页手动升级。"}[apply]))
	if !apply {
		return info, nil
	}
	if aerr := s.applyUpdate(tag, logf); aerr != nil {
		s.notifyAsync("update", "NanoPanel 自动升级失败", aerr.Error())
		return info, aerr
	}
	s.notifyAsync("update", "NanoPanel 已升级到 v"+tag, "面板正在重启，请稍后刷新页面。")
	return info, nil
}

// applyUpdate 下载新版本、校验、备份当前二进制、替换并重启面板；失败回滚。
// 优先下载稳定名完整安装包（可一并升级 npctl 与卸载脚本），失败回退单二进制。
// logf 非空时逐步输出日志；下载前会并发探测所有候选节点并按延迟择优。
func (s *Server) applyUpdate(tag string, logf updateLogf) error {
	if logf == nil {
		logf = func(format string, args ...interface{}) {
			log.Printf("升级: "+format, args...)
		}
	}
	s.updateMu.Lock()
	defer s.updateMu.Unlock()

	logf("开始升级到 %s", fmtVer(tag))
	arch := updateArch()
	if arch == "" {
		return fmt.Errorf("当前架构 %s 暂不支持自动更新", runtime.GOARCH)
	}
	logf("目标架构: %s", arch)
	bin, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取当前路径失败: %w", err)
	}
	if bin, err = filepath.EvalSymlinks(bin); err != nil {
		return fmt.Errorf("解析可执行路径失败: %w", err)
	}
	backup := bin + ".bak"
	logf("备份当前程序 → %s", backup)
	if err := copyFile(bin, backup); err != nil {
		return fmt.Errorf("备份当前版本失败: %w", err)
	}
	logf("备份完成")

	// 下载前先探测全部候选节点对真实资产的延迟，排序后供两种下载路径共用。
	pkgAsset := "nanopanel-linux-" + arch + ".tar.gz"
	nodes := probeUpdateNodes(tag, pkgAsset, updateNodes(), logf)
	if len(nodes) == 0 {
		return fmt.Errorf("没有可用的下载节点")
	}

	// 1) 完整安装包：主程序 + npctl + uninstall.sh
	logf("优先下载完整安装包 %s", pkgAsset)
	if err := s.applyFullPackage(tag, arch, bin, backup, nodes, logf); err == nil {
		logf("完整包安装成功")
		logf("正在重启面板服务...")
		if rerr := s.restartSelf(); rerr != nil {
			return fmt.Errorf("升级文件已就位，但重启面板失败（请手动重启）: %w", rerr)
		}
		return nil
	} else {
		logf("完整包升级不可用（%v），回退单二进制", err)
	}

	// 2) 回退：仅下载单二进制
	asset := "nanopanel-" + arch
	logf("回退下载单二进制 %s", asset)
	tmp, err := os.CreateTemp("", "nanopanel-update-")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)

	if _, err := s.downloadReleaseAsset(tag, asset, tmpName, nodes, logf); err != nil {
		return err
	}
	logf("正在校验新二进制...")
	// 从同一批节点下载 .sha256 校验文件；缺失或校验失败一律拒绝安装。
	sumAsset := asset + ".sha256"
	sumTmp, serr := os.CreateTemp("", "nanopanel-sum-")
	if serr != nil {
		return fmt.Errorf("创建校验文件临时空间失败: %w", serr)
	}
	sumName := sumTmp.Name()
	sumTmp.Close()
	defer os.Remove(sumName)
	if _, err := s.downloadReleaseAsset(tag, sumAsset, sumName, nodes, logf); err != nil {
		return fmt.Errorf("下载 SHA256 校验文件失败: %w", err)
	}
	if err := verifyBinaryChecksum(tmpName, sumName); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0755); err != nil {
		return fmt.Errorf("设置可执行权限失败: %w", err)
	}
	if !verifyBinary(tmpName) {
		return fmt.Errorf("下载的文件无法执行，已取消升级（可能为损坏或不兼容的版本）")
	}
	logf("替换主程序 %s", bin)
	if err := replaceBinary(tmpName, bin); err != nil {
		_ = copyFile(backup, bin) // 替换失败回滚到备份
		return fmt.Errorf("替换二进制失败，已回滚: %w", err)
	}
	// 让响应与通知先发出，再延迟重启面板服务。
	logf("正在重启面板服务...")
	if rerr := s.restartSelf(); rerr != nil {
		return fmt.Errorf("升级文件已就位，但重启面板失败（请手动重启）: %w", rerr)
	}
	return nil
}

// applyFullPackage 下载稳定名完整安装包并就地升级主程序与配套工具。
// 下载或解压失败时返回错误，由调用方回退到单二进制路径。
func (s *Server) applyFullPackage(tag, arch, bin, backup string, nodes []updateNode, logf updateLogf) error {
	asset := "nanopanel-linux-" + arch + ".tar.gz"
	tmp, err := os.CreateTemp("", "nanopanel-pkg-")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpName)
	if _, err := s.downloadReleaseAsset(tag, asset, tmpName, nodes, logf); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "nanopanel-pkgdir-")
	if err != nil {
		return fmt.Errorf("创建临时目录失败: %w", err)
	}
	defer os.RemoveAll(dir)
	logf("正在解压安装包...")
	n, err := extractTarGz(tmpName, dir)
	if err != nil {
		return fmt.Errorf("解压安装包失败: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("安装包内容为空")
	}
	logf("解压完成，共 %d 个文件", n)
	newBin := filepath.Join(dir, "nanopanel-"+arch)
	if _, err := os.Stat(newBin); err != nil {
		return fmt.Errorf("安装包内缺少二进制")
	}
	if err := os.Chmod(newBin, 0755); err != nil {
		return fmt.Errorf("设置可执行权限失败: %w", err)
	}
	logf("正在校验新二进制...")
	// 完整包自带 nanopanel-<arch>.sha256，先做完整性校验再执行 -version 自检。
	sumFile := filepath.Join(dir, "nanopanel-"+arch+".sha256")
	if err := verifyBinaryChecksum(newBin, sumFile); err != nil {
		return err
	}
	if !verifyBinary(newBin) {
		return fmt.Errorf("新二进制自检失败")
	}
	logf("替换主程序 %s", bin)
	if err := replaceBinary(newBin, bin); err != nil {
		_ = copyFile(backup, bin) // 替换失败回滚到备份
		return fmt.Errorf("替换二进制失败，已回滚: %w", err)
	}
	// 配套工具：npctl 与卸载脚本就位（不存在对应文件或不可写时静默跳过）
	if src := filepath.Join(dir, "npctl"); regularFile(src) {
		if err := replaceBinary(src, "/usr/local/bin/npctl"); err != nil {
			logf("更新 npctl 失败（忽略）: %v", err)
		} else {
			logf("已更新 npctl")
		}
	}
	if src := filepath.Join(dir, "uninstall.sh"); regularFile(src) {
		if err := replaceBinary(src, filepath.Join(filepath.Dir(bin), "uninstall.sh")); err != nil {
			logf("更新 uninstall.sh 失败（忽略）: %v", err)
		} else {
			logf("已更新 uninstall.sh")
		}
	}
	// 应用商店：完整包自带 apps/ 目录，合并进本地（保留 config.env 等运行时状态）。
	// 不然新版本新增的应用（如 SmartDNS）只在全新安装时可见，站内升级永远看不到。
	s.mu.RLock()
	appsDir, manifestPath := s.cfg.AppsDir, s.cfg.ManifestPath
	s.mu.RUnlock()
	if manifest, err := os.ReadFile(filepath.Join(dir, "apps", "manifest.json")); err == nil {
		if n, aerr := applyAppsBundle(appsDir, manifestPath, manifest, filepath.Join(dir, "apps")); aerr != nil {
			logf("更新应用商店失败（忽略，不影响本次升级）: %v", aerr)
		} else {
			logf("应用商店已同步（%d 个应用）", n)
		}
	} else {
		logf("安装包内没有应用清单，跳过应用商店同步")
	}
	return nil
}

// extractTarGz 把 src 的 tar.gz 内容解压到 dir，返回解出的普通文件数。
// 跳过绝对路径、.. 穿越与软链，保证解压内容始终位于 dir 内。
func extractTarGz(src, dir string) (int, error) {
	f, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	count := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, err
		}
		name := filepath.Clean(hdr.Name)
		if filepath.IsAbs(name) || strings.HasPrefix(name, "..") {
			continue
		}
		target := filepath.Join(dir, filepath.ToSlash(name))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return count, err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return count, err
			}
			mode := hdr.FileInfo().Mode().Perm()
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return count, err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return count, err
			}
			out.Close()
			count++
		}
	}
	return count, nil
}

// regularFile 判断路径存在且为普通文件。
func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// verifyBinary 运行 <path> -version 校验其可执行且为本项目二进制（早期退出，不绑定端口）。
func verifyBinary(path string) bool {
	out, err := exec.Command(path, "-version").CombinedOutput()
	if err != nil {
		return false
	}
	return len(out) > 0
}

// verifyBinaryChecksum 用 Release 随附的 .sha256 校验二进制完整性。
// 校验文件格式为 "<hash>  <filename>"，只取首字段。校验失败或文件缺失一律返回错误：
// 只靠 -version 自检无法发现镜像投毒或下载截断，必须在替换 root 权限二进制前拦住。
func verifyBinaryChecksum(bin, sumFile string) error {
	raw, err := os.ReadFile(sumFile)
	if err != nil {
		return fmt.Errorf("读取 SHA256 校验文件失败: %w", err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return fmt.Errorf("SHA256 校验文件为空")
	}
	want := strings.ToLower(strings.TrimSpace(fields[0]))
	if len(want) != 64 {
		return fmt.Errorf("SHA256 校验文件格式无效")
	}
	f, err := os.Open(bin)
	if err != nil {
		return fmt.Errorf("打开待校验文件失败: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("计算 SHA256 失败: %w", err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("SHA256 校验失败（期望 %s…，实际 %s…），已拒绝安装", want[:12], got[:12])
	}
	return nil
}

// copyFile 复制文件内容并保留权限位。
func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	mode := os.FileMode(0755)
	if info, serr := os.Stat(src); serr == nil {
		mode = info.Mode().Perm()
	}
	return os.WriteFile(dst, data, mode)
}

// replaceBinary 用 src 替换 dst（优先 install，失败回退拷贝）。
func replaceBinary(src, dst string) error {
	if err := exec.Command("install", "-m", "0755", src, dst).Run(); err == nil {
		return nil
	}
	return copyFile(src, dst)
}

// GetUpdateSettings 返回自动更新相关设置。
func (s *Server) GetUpdateSettings(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ok(w, map[string]interface{}{
		"auto_update":       s.cfg.AutoUpdate,
		"update_check_hour": s.cfg.UpdateCheckHour,
		"current_version":   version.Version,
	})
}

type updateSettingsReq struct {
	AutoUpdate      *bool `json:"auto_update"`
	UpdateCheckHour *int  `json:"update_check_hour"`
}

// SaveUpdateSettings 保存自动更新设置并持久化。
func (s *Server) SaveUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req updateSettingsReq
	if err := decodeJSON(w, r, &req); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.Lock()
	if req.AutoUpdate != nil {
		s.cfg.AutoUpdate = *req.AutoUpdate
	}
	if req.UpdateCheckHour != nil {
		if *req.UpdateCheckHour < 0 || *req.UpdateCheckHour > 23 {
			s.mu.Unlock()
			fail(w, http.StatusBadRequest, "检查小时需在 0-23 之间")
			return
		}
		s.cfg.UpdateCheckHour = *req.UpdateCheckHour
	}
	if err := s.cfg.Save(s.configPath); err != nil {
		s.mu.Unlock()
		fail(w, http.StatusInternalServerError, "保存失败: "+err.Error())
		return
	}
	s.mu.Unlock()
	s.audit(r, "settings", "保存自动更新设置",
		fmt.Sprintf("auto=%v hour=%d", s.cfg.AutoUpdate, s.cfg.UpdateCheckHour))
	ok(w, map[string]string{"msg": "已保存"})
}

// ApplyUpdate 手动立即升级：检查并安装最新版本（若有），返回状态。
func (s *Server) ApplyUpdate(w http.ResponseWriter, r *http.Request) {
	info, err := s.checkAndApplyUpdate(true)
	if err != nil {
		if info.Status == "unreachable" {
			ok(w, map[string]string{"msg": "无法连接更新源：" + info.Message, "status": "unreachable"})
			return
		}
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	if !info.HasUpdate {
		ok(w, map[string]string{"msg": "已是最新版本", "status": "uptodate"})
		return
	}
	ok(w, map[string]string{
		"msg":            "已下载新版本，面板将在数秒后自动重启。",
		"status":         "updating",
		"latest_version": info.LatestVersion,
	})
}
