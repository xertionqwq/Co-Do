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

var toolSchemas = json.RawMessage(`[
	{"type":"function","function":{"name":"list_files","description":"列出工作空间内可访问的文件和目录。","parameters":{
		"type":"object","properties":{},"additionalProperties":false}}},
	{"type":"function","function":{"name":"read_file","description":"读取最新文本和版本号，行号从 1 开始。","parameters":{
		"type":"object","properties":{"path":{"type":"string"},"startLine":{"type":"integer","minimum":1},"maxLines":{"type":"integer","minimum":1}},
		"required":["path"],"additionalProperties":false}}},
	{"type":"function","function":{"name":"search_files","description":"按字面文本搜索工作空间文件。","parameters":{
		"type":"object","properties":{"query":{"type":"string"},"maxResults":{"type":"integer","minimum":1,"maximum":30}},
		"required":["query"],"additionalProperties":false}}},
	{"type":"function","function":{"name":"write_file","description":"将完整文本写入会话草稿。新建传 expectedVersion=0，更新须先 read_file 并传入读到的最新版本号。","parameters":{
		"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"expectedVersion":{"type":"integer","minimum":0},"summary":{"type":"string"}},
		"required":["path","content","expectedVersion"],"additionalProperties":false}}},
	{"type":"function","function":{"name":"delete_file","description":"在会话草稿中标记删除文件，传入原基线版本。","parameters":{
		"type":"object","properties":{"path":{"type":"string"},"expectedVersion":{"type":"integer","minimum":0},"summary":{"type":"string"}},
		"required":["path","expectedVersion"],"additionalProperties":false}}}
]`)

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
