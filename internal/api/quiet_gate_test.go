package api

// 免打扰统一网关回归：覆盖 health/temp 豁免开关与资源/更新等静默事件。

import (
	"testing"
	"time"
)

func TestQuietSuppresses(t *testing.T) {
	srv, _ := newTestServer(t)
	night := time.Date(2026, 12, 4, 23, 30, 0, 0, time.Local)
	day := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)

	// 关闭免打扰：任何时刻都不抑制。
	srv.cfg.QuietEnabled = false
	if srv.quietSuppresses("health", night) || srv.quietSuppresses("resource", night) {
		t.Fatal("免打扰关闭时不应抑制任何事件")
	}

	// 开启免打扰，豁免关闭：所有事件（含 health/temp）静默。
	srv.cfg.QuietEnabled = true
	srv.cfg.QuietStart, srv.cfg.QuietEnd = "23:00", "07:00"
	srv.cfg.QuietExemptHealth = false
	for _, ev := range []string{"health", "temp", "resource", "update", "security"} {
		if !srv.quietSuppresses(ev, night) {
			t.Fatalf("免打扰时段豁免关闭时 %s 应被抑制", ev)
		}
	}
	// 非免打扰时段不抑制。
	for _, ev := range []string{"health", "resource"} {
		if srv.quietSuppresses(ev, day) {
			t.Fatalf("非免打扰时段 %s 不应被抑制", ev)
		}
	}

	// 开启健康豁免：health/temp 仍推送，其余静默。
	srv.cfg.QuietExemptHealth = true
	if srv.quietSuppresses("health", night) || srv.quietSuppresses("temp", night) {
		t.Fatal("健康豁免开启时 health/temp 不应被抑制")
	}
	for _, ev := range []string{"resource", "update", "security", "settings"} {
		if !srv.quietSuppresses(ev, night) {
			t.Fatalf("健康豁免开启时 %s 仍应被抑制", ev)
		}
	}
}

func TestQuietSuppressesCrossMidnight(t *testing.T) {
	srv, _ := newTestServer(t)
	srv.cfg.QuietEnabled = true
	srv.cfg.QuietStart, srv.cfg.QuietEnd = "23:00", "07:00"
	srv.cfg.QuietExemptHealth = false
	// 跨午夜：03:00 命中，08:00 不命中。
	if !srv.quietSuppresses("update", time.Date(2026, 12, 5, 3, 0, 0, 0, time.Local)) {
		t.Fatal("跨午夜时段 03:00 应被抑制")
	}
	if srv.quietSuppresses("update", time.Date(2026, 12, 5, 8, 0, 0, 0, time.Local)) {
		t.Fatal("跨午夜时段 08:00 不应被抑制")
	}
}
