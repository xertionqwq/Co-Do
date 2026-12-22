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
	{"type":"function","function":{"name":"write_file","description":"写入完整文本。新建传 expectedVersion=0，更新须先 read_file 并传入读到的最新版本号。","parameters":{
		"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"expectedVersion":{"type":"integer","minimum":0},"summary":{"type":"string"}},
		"required":["path","content","expectedVersion"],"additionalProperties":false}}}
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
		if seen[name] || d.Decode(new(json.RawMessage)) != nil {
			return false
		}
		seen[name] = true
	}
	end, err := d.Token()
	return err == nil && end == json.Delim('}') && d.Decode(new(json.RawMessage)) == io.EOF
}

func decodeArgs(raw string, dst any) bool {
	if !validObject(raw) {
		return false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst) == nil
}

func isSensitiveWorkspacePath(relPath string) bool {
	for part := range strings.SplitSeq(strings.ToLower(strings.ReplaceAll(relPath, "\\", "/")), "/") {
		if part == ".git" || part == ".env" || strings.HasPrefix(part, ".env.") ||
			strings.HasPrefix(part, "id_rsa") || strings.HasPrefix(part, "id_ed25519") ||
			strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") ||
			strings.HasSuffix(part, ".p12") || strings.HasSuffix(part, ".pfx") {
			return true
		}
	}
	return false
}

func checkedPath(raw string) (string, error) {
	p, err := safepath.ValidateUserPath(raw)
	if err != nil {
		return "", errPath
	}
	if isSensitiveWorkspacePath(p) {
		return "", errSensitive
	}
	return p, nil
}

func (s *Service) executeTool(ctx context.Context, operator string, call ToolCall) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	args := normalizedArgs(call.Name, call.Arguments)
	switch call.Name {
	case "list_files":
		if !decodeArgs(args, &struct{}{}) {
			return "", errArgs
		}
		return s.listFiles(ctx)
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
		return s.readFile(ctx, p, start, count)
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
		return s.searchFiles(ctx, in.Query, limit)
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
		return s.writeFile(ctx, filesvc.SaveTextInput{
			Path: p, Operator: operator, Content: *in.Content, ExpectedVersion: *in.ExpectedVersion, Summary: in.Summary,
		})
	default:
		return "", errors.New("禁止调用未授权的工具")
	}
}

// 所有遍历都在进入目录前过滤，避免把敏感目录里的名字和数量带入提示词。
func walkVisible(ctx context.Context, nodes []filesvc.TreeNode, visit func(filesvc.TreeNode) bool) bool {
	for _, node := range nodes {
		if ctx.Err() != nil {
			return false
		}
		if _, err := checkedPath(node.Path); err != nil {
			continue
		}
		if !visit(node) || (node.Children != nil && !walkVisible(ctx, *node.Children, visit)) {
			return false
		}
	}
	return true
}

func (s *Service) listFiles(ctx context.Context) (string, error) {
	tree, err := s.files.ListTree(ctx)
	if err != nil {
		return "", errFile
	}
	var out strings.Builder
	shown, files, total := 0, 0, 0
	walkVisible(ctx, tree.Items, func(n filesvc.TreeNode) bool {
		total++
		if n.Type == "file" {
			files++
		}
		if shown < 200 {
			out.WriteString(n.Path)
			if n.Type == "dir" {
				out.WriteByte('/')
			}
			out.WriteByte('\n')
			shown++
		}
		return true
	})
	header := fmt.Sprintf("可见文件共 %d 个，列出 %d 项", files, shown)
	if total > shown {
		header += "（列表已截断）"
	}
	return header + "：\n" + out.String(), ctx.Err()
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

func (s *Service) readFile(ctx context.Context, path string, start, count int) (string, error) {
	detail, err := s.files.GetContent(ctx, path, 0)
	if errors.Is(err, filesvc.ErrFileNotFound) {
		return "", errors.New("文件不存在")
	}
	if err != nil {
		return "", errFile
	}
	if detail.Content == nil || isSensitiveWorkspacePath(detail.Path) {
		return "", errors.New("仅能读取允许访问的文本文件")
	}
	const maxBytes = 16 << 10
	var out strings.Builder
	fmt.Fprintf(&out, "version: v%d\n", detail.Version)
	lineNo := 0
	for line := range strings.SplitSeq(*detail.Content, "\n") {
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

func (s *Service) searchFiles(ctx context.Context, query string, limit int) (string, error) {
	tree, err := s.files.ListTree(ctx)
	if err != nil {
		return "", errFile
	}
	var out strings.Builder
	files, remaining, hits := 200, 2<<20, 0
	walkVisible(ctx, tree.Items, func(n filesvc.TreeNode) bool {
		if n.Type != "file" || (n.Kind != "" && n.Kind != "text") {
			return true
		}
		if files == 0 || remaining == 0 {
			return false
		}
		if n.SizeBytes > int64(remaining) {
			return true
		}
		files--
		detail, err := s.files.GetContent(ctx, n.Path, 0)
		if err != nil || detail.Content == nil || isSensitiveWorkspacePath(detail.Path) {
			return true
		}
		body := bytePrefix(*detail.Content, remaining)
		remaining -= len(body)
		lineNo := 0
		for line := range strings.SplitSeq(body, "\n") {
			if ctx.Err() != nil {
				return false
			}
			lineNo++
			if strings.Contains(line, query) {
				fmt.Fprintf(&out, "%s:%d: %s\n", n.Path, lineNo, runePrefix(line, 200))
				hits++
				if hits == limit {
					return false
				}
			}
		}
		return true
	})
	if hits == 0 {
		out.WriteString("扫描范围内未找到匹配行")
	}
	return out.String(), ctx.Err()
}

func (s *Service) writeFile(ctx context.Context, in filesvc.SaveTextInput) (string, error) {
	detail, created, err := s.files.SaveTextAsAgent(ctx, in)
	var conflict *filesvc.ConflictError
	switch {
	case errors.As(err, &conflict):
		return "", fmt.Errorf("版本冲突，当前版本 v%d，请用 read_file 重新读取后再修改", conflict.Info.CurrentVersion)
	case errors.Is(err, filesvc.ErrBinaryFile):
		return "", errors.New("禁止覆盖二进制文件")
	case err != nil:
		return "", errFile
	}
	action := "updated"
	if created {
		action = "created"
	}
	s.broadcast("file.changed", map[string]any{
		"action": action, "path": detail.Path, "version": detail.Version, "operator": in.Operator, "source": "agent",
	})
	return fmt.Sprintf("已写入 %s，version: v%d", detail.Path, detail.Version), nil
}
