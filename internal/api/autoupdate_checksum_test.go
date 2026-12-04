package api

// 升级包 SHA256 校验回归：确保篡改/截断的二进制在替换前被拒绝。

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyBinaryChecksum(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "nanopanel-arm64")
	sum := filepath.Join(dir, "nanopanel-arm64.sha256")
	content := []byte("fake-binary-content-for-checksum-test")
	if err := os.WriteFile(bin, content, 0755); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(content)
	good := hex.EncodeToString(h[:])

	// 合法：标准 "<hash>  filename" 格式。
	if err := os.WriteFile(sum, []byte(good+"  nanopanel-arm64\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyBinaryChecksum(bin, sum); err != nil {
		t.Fatalf("合法校验应通过: %v", err)
	}

	// 篡改二进制：校验必须失败。
	tampered := append([]byte(nil), content...)
	tampered[0] ^= 0xff
	if err := os.WriteFile(bin, tampered, 0755); err != nil {
		t.Fatal(err)
	}
	if err := verifyBinaryChecksum(bin, sum); err == nil {
		t.Fatal("篡改后的二进制应被拒绝")
	}
	if err := os.WriteFile(bin, content, 0755); err != nil {
		t.Fatal(err)
	}

	// 校验文件缺失：必须拒绝（不能静默降级为 -version 自检）。
	if err := os.Remove(sum); err != nil {
		t.Fatal(err)
	}
	if err := verifyBinaryChecksum(bin, sum); err == nil {
		t.Fatal("校验文件缺失应被拒绝")
	}

	// 校验文件格式非法（非 64 位 hex）。
	if err := os.WriteFile(sum, []byte("not-a-hash  nanopanel-arm64\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyBinaryChecksum(bin, sum); err == nil {
		t.Fatal("非法格式校验文件应被拒绝")
	}

	// 大写 hex 也应通过（标准化为小写比对）。
	if err := os.WriteFile(sum, []byte(strings.ToUpper(good)+"  nanopanel-arm64\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyBinaryChecksum(bin, sum); err != nil {
		t.Fatalf("大写 hex 应通过: %v", err)
	}
}
