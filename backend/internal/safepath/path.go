package safepath

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var ErrInvalidPath = errors.New("工作空间路径非法或越界")

func NormalizeRelPath(input string) (string, error) {
	s := strings.ReplaceAll(input, "\\", "/")
	if strings.TrimSpace(s) == "" || strings.HasPrefix(s, "/") || strings.ContainsAny(s, ":\x00") {
		return "", ErrInvalidPath
	}
	// 必须先逐段检查，否则 Clean 会抹掉 a/../b 中的上跳。
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || part == "." {
			continue
		}
		if part == ".." || strings.TrimSpace(part) == "" || strings.HasSuffix(part, " ") ||
			strings.HasSuffix(part, ".") || reservedDevice(part) {
			return "", ErrInvalidPath
		}
	}
	clean := path.Clean(s)
	if clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", ErrInvalidPath
	}
	return clean, nil
}

// 各平台统一拒绝设备名，包括 Windows 11 可能允许的带扩展名形式。
func reservedDevice(part string) bool {
	base, _, _ := strings.Cut(part, ".")
	switch strings.ToUpper(strings.TrimRight(base, " ")) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
		"COM¹", "COM²", "COM³", "LPT¹", "LPT²", "LPT³":
		return true
	}
	return false
}

// LinkFree 检查配置路径已有的各级目录，允许冷启动时末端尚未创建。
// Windows 的目录联接可能带 ModeIrregular 标志。
func LinkFree(absPath string) bool {
	if !filepath.IsAbs(absPath) {
		return false
	}
	for p := absPath; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err == nil {
			if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				return false
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return false
		}
		if filepath.Dir(p) == p {
			return true
		}
	}
}
