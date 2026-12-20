package filesvc

import (
	"bytes"
	"mime"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"
)

// 安全光栅图片扩展名与允许内联的 MIME 白名单（严格排除 SVG/HTML 等可执行脚本类型）。
var safeImageExts = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
	".ico":  "image/x-icon",
}

var safeImageMimes = map[string]bool{
	"image/png":                true,
	"image/jpeg":               true,
	"image/gif":                true,
	"image/webp":               true,
	"image/bmp":                true,
	"image/x-icon":             true,
	"image/vnd.microsoft.icon": true,
}

var textExts = map[string]string{
	".md":        "text/markdown; charset=utf-8",
	".markdown":  "text/markdown; charset=utf-8",
	".txt":       "text/plain; charset=utf-8",
	".json":      "application/json; charset=utf-8",
	".yaml":      "text/yaml; charset=utf-8",
	".yml":       "text/yaml; charset=utf-8",
	".toml":      "text/plain; charset=utf-8",
	".xml":       "application/xml; charset=utf-8",
	".csv":       "text/csv; charset=utf-8",
	".go":        "text/plain; charset=utf-8",
	".ts":        "text/plain; charset=utf-8",
	".tsx":       "text/plain; charset=utf-8",
	".js":        "text/plain; charset=utf-8",
	".jsx":       "text/plain; charset=utf-8",
	".css":       "text/css; charset=utf-8",
	".html":      "text/html; charset=utf-8",
	".htm":       "text/html; charset=utf-8",
	".svg":       "image/svg+xml",
	".py":        "text/plain; charset=utf-8",
	".c":         "text/plain; charset=utf-8",
	".cpp":       "text/plain; charset=utf-8",
	".h":         "text/plain; charset=utf-8",
	".hpp":       "text/plain; charset=utf-8",
	".java":      "text/plain; charset=utf-8",
	".rs":        "text/plain; charset=utf-8",
	".sh":        "text/plain; charset=utf-8",
	".ps1":       "text/plain; charset=utf-8",
	".sql":       "text/plain; charset=utf-8",
	".ini":       "text/plain; charset=utf-8",
	".conf":      "text/plain; charset=utf-8",
	".log":       "text/plain; charset=utf-8",
	".gitignore": "text/plain; charset=utf-8",
	".env":       "text/plain; charset=utf-8",
}

// detectFileKind 根据扩展名、文件内容前 512 字节嗅探和体积判定文件展示类别与 MIME。
// 返回 kind ("text" | "image" | "binary") 与 mimeType。
func detectFileKind(name string, sample []byte, size int64) (string, string) {
	ext := strings.ToLower(path.Ext(name))
	sniffSample := sample
	if len(sniffSample) > 512 {
		sniffSample = sniffSample[:512]
	}
	sniffed := ""
	if len(sniffSample) > 0 {
		sniffed = baseMime(http.DetectContentType(sniffSample))
	}

	// 1. 仅当扩展名与内容嗅探均落入安全光栅图片白名单时才归类为 image。
	if expectedMime, ok := safeImageExts[ext]; ok {
		if safeImageMimes[sniffed] {
			return "image", sniffed
		}
		// 极小或空图片文件不误当可内联图片，防止伪装载荷。
		if size > 0 && expectedMime == "image/x-icon" && sniffed == "application/octet-stream" {
			return "binary", "application/octet-stream"
		}
	}

	// 2. 文本 / 代码扩展名（注意 .html/.svg 仅在 /api/files/content 中按纯文本代码查看，/api/files/raw 绝不内联）。
	if textMime, ok := textExts[ext]; ok {
		if !bytes.ContainsRune(sample, 0) && utf8.Valid(sample) {
			return "text", textMime
		}
		return "binary", "application/octet-stream"
	}

	// 3. 无已知扩展名但体积在文本编辑上限内、无 NUL 字节且为合法 UTF-8，允许按文本查看编辑。
	if size <= MaxTextBytes && int64(len(sample)) == size && !bytes.ContainsRune(sample, 0) && utf8.Valid(sample) {
		if m := mime.TypeByExtension(ext); m != "" && strings.HasPrefix(m, "text/") {
			return "text", m
		}
		return "text", "text/plain; charset=utf-8"
	}

	// 4. 二进制文件 MIME 推断。
	if m := mime.TypeByExtension(ext); m != "" {
		return "binary", m
	}
	if sniffed != "" {
		return "binary", sniffed
	}
	return "binary", "application/octet-stream"
}

// isSafeInlineImage 判断在 /api/files/raw 中是否允许以 inline 方式返回。
// 必须同时满足：安全光栅扩展名 + 字节嗅探命中安全光栅 MIME。
func isSafeInlineImage(name, mimeType string, head []byte) bool {
	ext := strings.ToLower(path.Ext(name))
	if _, ok := safeImageExts[ext]; !ok {
		return false
	}
	if !safeImageMimes[baseMime(mimeType)] {
		return false
	}
	if len(head) == 0 {
		return false
	}
	if len(head) > 512 {
		head = head[:512]
	}
	return safeImageMimes[baseMime(http.DetectContentType(head))]
}

func baseMime(m string) string {
	mediaType, _, err := mime.ParseMediaType(m)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(m))
	}
	return strings.ToLower(mediaType)
}

func classifyByMeta(name, mimeType string) string {
	ext := strings.ToLower(path.Ext(name))
	if _, ok := safeImageExts[ext]; ok && safeImageMimes[baseMime(mimeType)] {
		return "image"
	}
	if _, ok := textExts[ext]; ok && baseMime(mimeType) != "application/octet-stream" {
		return "text"
	}
	bm := baseMime(mimeType)
	if strings.HasPrefix(bm, "text/") || bm == "application/json" || bm == "application/xml" {
		return "text"
	}
	return "binary"
}
