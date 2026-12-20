package safepath

import (
	"os"
	"syscall"
)

// 部分重解析点（如 Windows 数据去重文件）在 Go 中仍显示为常规文件。
func isReparsePoint(info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
