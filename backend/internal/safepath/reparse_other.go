//go:build !windows

package safepath

import "os"

// 非 Windows 平台由文件类型位判断链接和特殊文件。
func isReparsePoint(os.FileInfo) bool { return false }
