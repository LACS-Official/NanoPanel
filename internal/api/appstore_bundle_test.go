package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestApplyAppsBundle 升级/远程更新共用的落盘逻辑：脚本更新、运行时状态保留、
// 失败时清单不落盘。
func TestApplyAppsBundle(t *testing.T) {
	appsDir := t.TempDir()
	manifestPath := filepath.Join(appsDir, "manifest.json")
	srcDir := t.TempDir()

	// 源：hello（原有应用，脚本升版）+ smartdns（新增应用，带可选 config.sh）
	mustWrite := func(dir, name, content string) {
		if err := os.MkdirAll(dir, 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0750); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(filepath.Join(srcDir, "hello"), "install.sh", "#!/bin/bash\necho v2\n")
	mustWrite(filepath.Join(srcDir, "hello"), "remove.sh", "#!/bin/bash\ntrue\n")
	mustWrite(filepath.Join(srcDir, "hello"), "status.sh", "#!/bin/bash\necho not_installed\n")
	mustWrite(filepath.Join(srcDir, "smartdns"), "install.sh", "#!/bin/bash\necho dns\n")
	mustWrite(filepath.Join(srcDir, "smartdns"), "remove.sh", "#!/bin/bash\ntrue\n")
	mustWrite(filepath.Join(srcDir, "smartdns"), "status.sh", "#!/bin/bash\necho not_installed\n")
	mustWrite(filepath.Join(srcDir, "smartdns"), "config.sh", "#!/bin/bash\ntrue\n")
	manifest := []byte(`{"version":1,"apps":[` +
		`{"id":"hello","name":"Hello","description":"d","version":"2.0.0","category":"demo"},` +
		`{"id":"smartdns","name":"SmartDNS","description":"d","version":"46","category":"网络"}]}`)

	// 本地运行时状态：hello 的 config.env 与一个不在新清单里的旧应用
	if err := os.MkdirAll(filepath.Join(appsDir, "hello"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appsDir, "hello", "config.env"), []byte("k=v\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(appsDir, "legacy"), 0750); err != nil {
		t.Fatal(err)
	}

	apps, err := applyAppsBundle(appsDir, manifestPath, manifest, srcDir)
	if err != nil {
		t.Fatalf("合并失败: %v", err)
	}
	if len(apps) != 2 || apps[1].ID != "smartdns" || apps[1].Version != "46" {
		t.Fatalf("返回结果异常: %+v", apps)
	}

	data, err := os.ReadFile(filepath.Join(appsDir, "hello", "install.sh"))
	if err != nil || !strings.Contains(string(data), "v2") {
		t.Fatalf("原有应用脚本未更新: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appsDir, "hello", "config.env")); err != nil {
		t.Fatalf("运行时状态不应被清除: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appsDir, "smartdns", "config.sh")); err != nil {
		t.Fatalf("可选脚本未落盘: %v", err)
	}
	if _, err := os.Stat(filepath.Join(appsDir, "legacy")); err != nil {
		t.Fatalf("不在新清单中的本地应用不应被删除: %v", err)
	}
	got, err := os.ReadFile(manifestPath)
	if err != nil || !strings.Contains(string(got), "smartdns") {
		t.Fatalf("清单未落盘: %v", err)
	}

	// 缺少必需脚本：报错且清单不被替换（保持旧清单可用）
	before, _ := os.ReadFile(manifestPath)
	badSrc := t.TempDir()
	mustWrite(filepath.Join(badSrc, "smartdns"), "install.sh", "#!/bin/bash\n")
	if _, err := applyAppsBundle(appsDir, manifestPath, manifest, badSrc); err == nil {
		t.Fatal("缺少必需脚本应报错")
	}
	after, err := os.ReadFile(manifestPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("失败时旧清单应保持原样: %v", err)
	}

	// 非法应用 ID 拒绝
	evil := []byte(`{"version":1,"apps":[{"id":"../evil","name":"x","description":"d","version":"1"}]}`)
	if _, err := applyAppsBundle(appsDir, manifestPath, evil, srcDir); err == nil {
		t.Fatal("非法应用 ID 应拒绝")
	}
}
