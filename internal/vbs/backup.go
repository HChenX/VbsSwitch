package vbs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ValidateBackupPath 校验 ESP 备份路径：必须位于备份目录内、是普通文件且非空。
// 还原、回滚和 disable 计划复用同一套校验，避免只校验其中一条路径。
func ValidateBackupPath(root, p string) error {
	if strings.TrimSpace(root) == "" {
		return fmt.Errorf("备份目录为空")
	}
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("备份路径为空")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(rootAbs, abs)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("备份路径不在备份目录内: %s", p)
	}
	st, err := os.Stat(abs)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("备份路径是目录: %s", p)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("备份路径不是普通文件: %s", p)
	}
	if st.Size() == 0 {
		return fmt.Errorf("备份文件为空: %s", p)
	}
	return nil
}
