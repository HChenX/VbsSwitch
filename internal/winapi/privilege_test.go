package winapi

import (
	"testing"
	"unsafe"
)

func TestPrivilegeSufficient(t *testing.T) {
	cases := []struct {
		name     string
		info     PrivilegeInfo
		expected bool
	}{
		{"not-elevated-high", PrivilegeInfo{Elevated: false, IntegrityLevel: IntegrityHigh}, false},
		{"elevated-low", PrivilegeInfo{Elevated: true, IntegrityLevel: IntegrityLow}, false},
		{"elevated-medium", PrivilegeInfo{Elevated: true, IntegrityLevel: IntegrityMedium}, false},
		{"elevated-high", PrivilegeInfo{Elevated: true, IntegrityLevel: IntegrityHigh}, true},
		{"elevated-system", PrivilegeInfo{Elevated: true, IntegrityLevel: IntegritySystem}, true},
		{"unknown-level", PrivilegeInfo{Elevated: true, IntegrityLevel: 0}, false},
	}
	for _, c := range cases {
		if got := c.info.Sufficient(); got != c.expected {
			t.Fatalf("%s: Sufficient=%v, 期望 %v", c.name, got, c.expected)
		}
	}
}

func TestIntegrityText(t *testing.T) {
	for level, want := range map[uint32]string{
		IntegrityLow: "Low", IntegrityMedium: "Medium", IntegrityHigh: "High",
		IntegritySystem: "System", 0: "Unknown",
	} {
		if got := integrityText(level); got != want {
			t.Fatalf("integrityText(%#x)=%q, 期望 %q", level, got, want)
		}
	}
}

func TestCurrentPrivilege(t *testing.T) {
	p := CurrentPrivilege()
	if p.IntegrityText == "" {
		t.Fatalf("应返回完整性级别文本")
	}
	if p.Sufficient() != (p.Elevated && p.IntegrityLevel >= IntegrityHigh) {
		t.Fatalf("Sufficient 与字段不一致: %+v", p)
	}
	if p.Sufficient() && p.IntegrityText != "High" && p.IntegrityText != "System" {
		t.Fatalf("Sufficient 为真时完整性应为 High/System: %+v", p)
	}
	if p.String() == "" {
		t.Fatalf("String 不应为空")
	}
}
func TestIntegrityFromSID(t *testing.T) {
	// 构造 SID S-1-16-<level>：Revision=1, SubAuthorityCount=1, IdentifierAuthority=16。
	makeSID := func(sub uint32) []byte {
		b := make([]byte, 12)
		b[0] = 1
		b[1] = 1
		b[7] = 16
		b[8] = byte(sub)
		b[9] = byte(sub >> 8)
		b[10] = byte(sub >> 16)
		b[11] = byte(sub >> 24)
		return b
	}
	cases := []struct {
		sub   uint32
		level uint32
		text  string
	}{
		{4096, IntegrityLow, "Low"},
		{8192, IntegrityMedium, "Medium"},
		{12288, IntegrityHigh, "High"},
		{16384, IntegritySystem, "System"},
	}
	for _, c := range cases {
		sid := makeSID(c.sub)
		level, sidText, ok := integrityFromSID(unsafe.Pointer(&sid[0]))
		if !ok {
			t.Fatalf("解析 SID 失败: %d", c.sub)
		}
		if level != c.level {
			t.Fatalf("level=%#x, 期望 %#x", level, c.level)
		}
		if got := integrityText(level); got != c.text {
			t.Fatalf("integrityText(%#x)=%q, 期望 %q", level, got, c.text)
		}
		if sidText == "" {
			t.Fatalf("应返回 SID 字符串")
		}
	}
}
