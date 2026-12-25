package safepath

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var (
	ErrInvalidPath    = errors.New("工作空间路径非法或越界")
	ErrReservedPrefix = errors.New("路径包含系统保留前缀")
)

// ValidateUserPath 在通用路径校验后拦截任意层级的系统文件名。
// 内部探测和写入临时文件仍可使用 NormalizeRelPath。
func ValidateUserPath(input string) (string, error) {
	rel, err := NormalizeRelPath(input)
	if err != nil {
		return "", err
	}
	for seg := range strings.SplitSeq(rel, "/") {
		if reservedPrefix(seg) {
			return "", fmt.Errorf("%w: %w", ErrInvalidPath, ErrReservedPrefix)
		}
	}
	return rel, nil
}

func reservedPrefix(seg string) bool {
	return strings.HasPrefix(strings.ToLower(seg), ".codo-")
}

// PathKey 为规范化路径生成大小写无关的索引键，展示路径保持原样。
func PathKey(normRel string) string {
	return strings.ToLower(normRel)
}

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

// 只接受常规文件或普通目录，排除链接、管道、设备和 Windows 重解析点。
func plainFileOrDir(info os.FileInfo) bool {
	typ := info.Mode().Type()
	return (typ == 0 || typ == os.ModeDir) && !isReparsePoint(info)
}

// LinkFree 检查配置路径已有的各级目录，允许冷启动时末端尚未创建。
func LinkFree(absPath string) bool {
	if !filepath.IsAbs(absPath) {
		return false
	}
	for p := absPath; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err == nil {
			if !plainFileOrDir(info) {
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

// SensitiveAgentPath 逐段屏蔽敏感目录和文件，供工具、审查与落盘共用。
func SensitiveAgentPath(relPath string) bool {
	for part := range strings.SplitSeq(strings.ToLower(strings.ReplaceAll(relPath, "\\", "/")), "/") {
		if part == ".git" || strings.HasPrefix(part, ".env") ||
			strings.HasPrefix(part, "id_rsa") || strings.HasPrefix(part, "id_ed25519") ||
			strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") ||
			strings.HasSuffix(part, ".p12") || strings.HasSuffix(part, ".pfx") {
			return true
		}
	}
	return false
}
