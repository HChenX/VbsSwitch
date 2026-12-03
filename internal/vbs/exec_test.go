package vbs

import (
	"os"
	"path/filepath"
	"testing"

	"vbsswitch/internal/bcd"
)

func TestCopyFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.efi")
	content := []byte("SecConfig-binary-content")
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "sub", "dst.efi")
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("复制失败: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Fatalf("复制内容不一致: %q", got)
	}
	// 覆盖已有文件
	content2 := []byte("second")
	if err := os.WriteFile(src, content2, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("覆盖复制失败: %v", err)
	}
	got, _ = os.ReadFile(dst)
	if string(got) != string(content2) {
		t.Fatalf("覆盖后内容不一致: %q", got)
	}
	// 源不存在时报错
	if err := copyFile(filepath.Join(dir, "missing"), dst); err == nil {
		t.Fatalf("源不存在应报错")
	}
}

func TestKeyAliasDistinguishesPolicy(t *testing.T) {
	local := keyAlias(`SYSTEM\CurrentControlSet\Control\DeviceGuard`)
	policy := keyAlias(`SOFTWARE\Policies\Microsoft\Windows\DeviceGuard`)
	if local == policy {
		t.Fatalf("本地键与策略键的别名不能相同: %s", local)
	}
	if policy != "policy.DeviceGuard" {
		t.Fatalf("策略键别名 = %q", policy)
	}
}

func TestPointsToSec(t *testing.T) {
	if !pointsToSec("{0cb3b571-2f2e-4343-a879-d86a476d7215}") {
		t.Fatalf("应识别 SecConfig GUID")
	}
	if pointsToSec("{current}") {
		t.Fatalf("普通条目不应识别为 SecConfig GUID")
	}
	if pointsToSec("") {
		t.Fatalf("空值不应识别为 SecConfig GUID")
	}
	_ = bcd.SecGUID
}
