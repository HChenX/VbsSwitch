package winapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var procGetVolumeInformationW = kernel32.NewProc("GetVolumeInformationW")

// ValidDriveLetter 判断字符串是否为形如 "X:" 的盘符。
func ValidDriveLetter(s string) bool {
	if len(s) != 2 || s[1] != ':' {
		return false
	}
	c := s[0]
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// volumeInfo 返回卷序列号与文件系统名。序列号用于区分盘符被复用后的不同卷。
func volumeInfo(root string) (uint32, string, error) {
	if !strings.HasSuffix(root, "\\") {
		root += "\\"
	}
	p, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return 0, "", err
	}
	var serial, maxComponent, flags uint32
	var fsBuf [64]uint16
	r, _, errno := procGetVolumeInformationW.Call(
		uintptr(unsafe.Pointer(p)),
		0, 0,
		uintptr(unsafe.Pointer(&serial)),
		uintptr(unsafe.Pointer(&maxComponent)),
		uintptr(unsafe.Pointer(&flags)),
		uintptr(unsafe.Pointer(&fsBuf[0])),
		uintptr(len(fsBuf)))
	if r == 0 {
		return 0, "", fmt.Errorf("读取卷 %s 信息失败: %v", root, errno)
	}
	return serial, syscall.UTF16ToString(fsBuf[:]), nil
}

// VolumeFileSystem 返回盘符根目录的文件系统名（例如 "NTFS"、"FAT32"）。
func VolumeFileSystem(root string) (string, error) {
	_, fs, err := volumeInfo(root)
	return fs, err
}

// VolumeSerial 返回卷序列号，用于校验记录的 ESP 盘符仍指向同一个卷。
func VolumeSerial(root string) (uint32, error) {
	serial, _, err := volumeInfo(root)
	return serial, err
}

// IsEFISystemPartition 判断盘符是否像一个已挂载的 EFI 系统分区：
// 盘符格式合法、文件系统为 FAT/FAT32、根目录下存在 EFI 目录。
func IsEFISystemPartition(letter string) bool {
	if !ValidDriveLetter(letter) {
		return false
	}
	root := letter + "\\"
	fs, err := VolumeFileSystem(root)
	if err != nil {
		return false
	}
	fs = strings.ToUpper(fs)
	if fs != "FAT" && fs != "FAT32" {
		return false
	}
	st, err := os.Stat(filepath.Join(root, "EFI"))
	return err == nil && st.IsDir()
}
