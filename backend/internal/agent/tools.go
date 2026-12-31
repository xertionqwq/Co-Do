package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
)

func fileTools() []ToolSpec {
	const pathSchema = `"path":{"type":"string","description":"工作空间根目录下的相对文件路径（如 docs/report.md），使用 / 分隔，不含宿主机前缀。"}`

	return []ToolSpec{
		{
			Name:        "list_files",
			Description: "列出当前会话可见的文件和目录，标注新增及修改草稿，隐藏已标删文件。最多返回 200 项（目录与文件共用额度）；列表截断时未列出不代表不存在。无参数。",
			Parameters:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		{
			Name:        "read_file",
			Description: "读取当前会话视图中的文本文件。首行 version: vN 表示基线版本，正文带展示行号。整个结果上限 16 KiB，可能截断在行内且无截断标记。不可读取正文时可能经错误消息返回文件版本；已标删文件不可读。",
			Parameters: json.RawMessage(`{"type":"object","properties":{
				` + pathSchema + `,
				"startLine":{"type":"integer","minimum":1,"description":"起始行号，从 1 开始，默认 1。疑似截断时从末个返回行号重读并核对重叠内容。"},
				"maxLines":{"type":"integer","minimum":1,"description":"可选，最多返回行数；省略时默认尽量读满 16 KiB（需读全大文件时建议省略以减少分页步数）。仍受整个结果 16 KiB 字节上限约束，无法靠行号读取超长单行剩余部分。"}
			},"required":["path"],"additionalProperties":false}`),
		},
		{
			Name:        "search_files",
			Description: "在可见文本及本会话草稿中逐行搜索区分大小写的字面文本（扫描上限 200 文件、2 MiB 正文），返回路径、行号及命中行前 200 字符。结果可能不完整，未命中不能证明不存在；修改前须先 read_file。",
			Parameters: json.RawMessage(`{"type":"object","properties":{
				"query":{"type":"string","description":"非空字面文本，不支持正则、跨行匹配或按文件名搜索。"},
				"maxResults":{"type":"integer","minimum":1,"maximum":30,"description":"最多返回匹配行数，1~30，默认 30。"}
			},"required":["query"],"additionalProperties":false}`),
		},
		{
			Name:        "write_file",
			Description: "将完整文本写入当前会话隔离草稿，整文件替换目标内容（不支持追加或局部补丁，不改主目录）。写回原基线内容会抵消已有草稿；禁止覆写二进制文件或目录。",
			Parameters: json.RawMessage(`{"type":"object","properties":{
				` + pathSchema + `,
				"content":{"type":"string","description":"完整 UTF-8 文本，上限 256 KiB，不含 NUL；空字符串会清空文件，仅在明确要求时使用。须剥离 read_file 版本头与展示行号，保留原格式且不用占位符省略正文。"},
				"expectedVersion":{"type":"integer","minimum":0,"description":"确认不存在的新文件传 0；已有文件或草稿传首行 version: vN 的基线整数 N（新增草稿续改仍传 0）；已标删文本重写传原基线。"},
				"summary":{"type":"string","description":"可选，简短中文变更说明，供成员在变更集审查时查看。"}
			},"required":["path","content","expectedVersion"],"additionalProperties":false}`),
		},
		{
			Name:        "delete_file",
			Description: "在会话草稿中标记删除已有文件，不改主目录。删除新增草稿会抵消该条新增；不可删除目录、不存在文件或重复标删。",
			Parameters: json.RawMessage(`{"type":"object","properties":{
				` + pathSchema + `,
				"expectedVersion":{"type":"integer","minimum":0,"description":"传入读取结果中的基线版本整数 N；删除新增草稿传 0；明确要求删除不可读文件时，可用读取错误消息返回的文件版本号。"},
				"summary":{"type":"string","description":"可选，简短中文删除原因，供审查查看。"}
			},"required":["path","expectedVersion"],"additionalProperties":false}`),
		},
	}
}

var (
	errArgs      = errors.New("工具参数无效，请按要求提供单个 JSON 对象")
	errSensitive = errors.New("禁止访问敏感文件")
	errPath      = errors.New("路径无效或超出工作空间")
	errFile      = errors.New("工作空间文件操作失败")
)

func normalizedArgs(name, args string) string {
	if name == "list_files" && strings.TrimSpace(args) == "" {
		return "{}"
	}
	return args
}

// 逐个检查键，避免重复字段静默覆盖正文或版本。对象结束后只能有空白。
func validObject(raw string) bool {
	return checkObject(raw, false)
}

// 工具参数没有可空字段。仅在执行阶段拒绝 null，保留历史中的失败观测。
func checkObject(raw string, rejectNull bool) bool {
	if !utf8.ValidString(raw) {
		return false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return false
		}
		name = strings.ToLower(name)
		var value json.RawMessage
		if seen[name] || d.Decode(&value) != nil || (rejectNull && string(value) == "null") {
			return false
		}
		seen[name] = true
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}') && d.Decode(new(json.RawMessage)) == io.EOF
}

func decodeArgs(raw string, dst any) bool {
	if !checkObject(raw, true) {
		return false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst) == nil
}

func checkedPath(raw string) (string, error) {
	p, err := safepath.ValidateUserPath(raw)
	if err != nil {
		return "", errPath
	}
	if safepath.SensitiveAgentPath(p) {
		return "", errSensitive
	}
	return p, nil
}

func (s *Service) executeTool(ctx context.Context, sessionID, runID, operator string, call ToolCall) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	args := normalizedArgs(call.Name, call.Arguments)
	switch call.Name {
	case "list_files":
		if !decodeArgs(args, &struct{}{}) {
			return "", errArgs
		}
		return s.listFiles(ctx, sessionID)
	case "read_file":
		var in struct {
			Path      string `json:"path"`
			StartLine *int   `json:"startLine"`
			MaxLines  *int   `json:"maxLines"`
		}
		if !decodeArgs(args, &in) || (in.StartLine != nil && *in.StartLine < 1) || (in.MaxLines != nil && *in.MaxLines < 1) {
			return "", errArgs
		}
		p, err := checkedPath(in.Path)
		if err != nil {
			return "", err
		}
		start, count := 1, 16<<10
		if in.StartLine != nil {
			start = *in.StartLine
		}
		if in.MaxLines != nil {
			count = *in.MaxLines
		}
		return s.readFile(ctx, sessionID, p, start, count)
	case "search_files":
		var in struct {
			Query      string `json:"query"`
			MaxResults *int   `json:"maxResults"`
		}
		if !decodeArgs(args, &in) || strings.TrimSpace(in.Query) == "" {
			return "", errArgs
		}
		limit := 30
		if in.MaxResults != nil {
			limit = min(limit, *in.MaxResults)
		}
		if limit < 1 {
			return "", errArgs
		}
		return s.searchFiles(ctx, sessionID, in.Query, limit)
	case "delete_file":
		var in struct {
			Path            string `json:"path"`
			ExpectedVersion *int   `json:"expectedVersion"`
			Summary         string `json:"summary"`
		}
		if !decodeArgs(args, &in) || in.ExpectedVersion == nil || *in.ExpectedVersion < 0 {
			return "", errArgs
		}
		p, err := checkedPath(in.Path)
		if err != nil {
			return "", err
		}
		return s.editDraft(ctx, sessionID, runID, true, filesvc.SaveTextInput{
			Path: p, Operator: operator, ExpectedVersion: *in.ExpectedVersion, Summary: in.Summary,
		})
	case "write_file":
		var in struct {
			Path            string  `json:"path"`
			Content         *string `json:"content"`
			ExpectedVersion *int    `json:"expectedVersion"`
			Summary         string  `json:"summary"`
		}
		if !decodeArgs(args, &in) || in.Content == nil || in.ExpectedVersion == nil || *in.ExpectedVersion < 0 ||
			len(*in.Content) > filesvc.MaxAgentTextBytes || strings.ContainsRune(*in.Content, 0) || !utf8.ValidString(*in.Content) {
			return "", errArgs
		}
		p, err := checkedPath(in.Path)
		if err != nil {
			return "", err
		}
		return s.editDraft(ctx, sessionID, runID, false, filesvc.SaveTextInput{
			Path: p, Operator: operator, Content: *in.Content, ExpectedVersion: *in.ExpectedVersion, Summary: in.Summary,
		})
	default:
		return "", errors.New("禁止调用未授权的工具")
	}
}

func bytePrefix(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func runePrefix(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

func (s *Service) readFile(ctx context.Context, sessionID, path string, start, count int) (string, error) {
	view, err := s.buildOverlaySnapshot(ctx, sessionID)
	if err != nil {
		return "", err
	}
	body, header, err := view.read(ctx, s.files, path)
	if err != nil {
		return "", err
	}
	const maxBytes = 16 << 10
	var out strings.Builder
	out.WriteString(header)
	lineNo := 0
	for line := range strings.SplitSeq(body, "\n") {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		lineNo++
		if lineNo < start {
			continue
		}
		prefix := fmt.Sprintf("%d: ", lineNo)
		if out.Len()+len(prefix) >= maxBytes {
			break
		}
		out.WriteString(prefix)
		left := maxBytes - out.Len()
		out.WriteString(bytePrefix(line, left))
		if len(line) >= left {
			break
		}
		out.WriteByte('\n')
		count--
		if count == 0 {
			break
		}
	}
	return out.String(), nil
}

func (s *Service) searchFiles(ctx context.Context, sessionID, query string, limit int) (string, error) {
	view, err := s.buildOverlaySnapshot(ctx, sessionID)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	files, remaining, hits := 200, 2<<20, 0
	for _, n := range view.nodes {
		if n.Type != "file" || (n.Kind != "" && n.Kind != "text") || n.SizeBytes > int64(remaining) {
			continue
		}
		if files == 0 || remaining == 0 {
			break
		}
		files--
		body, _, err := view.read(ctx, s.files, n.Path)
		if err != nil {
			continue
		}
		body = bytePrefix(body, remaining)
		remaining -= len(body)
		lineNo := 0
		for line := range strings.SplitSeq(body, "\n") {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			lineNo++
			if strings.Contains(line, query) {
				fmt.Fprintf(&out, "%s:%d: %s\n", n.Path, lineNo, runePrefix(line, 200))
				hits++
				if hits == limit {
					return out.String(), ctx.Err()
				}
			}
		}
	}
	if hits == 0 {
		out.WriteString("扫描范围内未找到匹配行")
	}
	return out.String(), ctx.Err()
}
