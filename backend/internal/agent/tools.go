package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strconv"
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
			Description: "列出当前会话可见的文件和目录，标注新增及修改草稿，隐藏已标删文件。最多返回 200 项（目录与文件共用额度）；列表截断时未列出不代表不存在。可按 dir 限定子目录，先过滤再截断。",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"dir":{"type":"string","description":"可选，相对目录路径，含草稿虚拟目录；省略时列出整个工作空间。"}},"additionalProperties":false}`),
		},
		{
			Name:        "read_file",
			Description: "读取当前会话视图中的文本文件。首行 version: vN 表示基线版本，正文带展示行号。range 标明范围、总行数、字节数和末尾换行。整个结果上限 16 KiB，按显式截断标记续读。不可读取正文时可能经错误消息返回文件版本；已标删文件不可读。",
			Parameters: json.RawMessage(`{"type":"object","properties":{
				` + pathSchema + `,
				"startLine":{"type":"integer","minimum":1,"description":"起始行号，从 1 开始，默认 1。截断时按提示的 startLine 续读。"},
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
			Name:        "list_drafts",
			Description: "列出本会话待审草稿的路径、动作、基线版本、增删行数、stale 状态和摘要，摘要与清单可能截断。",
			Parameters:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		{
			Name:        "edit_file",
			Description: "先 read_file 取得当前文本（可局部读），再按顺序用严格唯一的字面锚点局部替换。任一失配整批取消。结果须为不含 NUL 的 UTF-8 文本，最多 256 KiB，仅落草稿。",
			Parameters: json.RawMessage(`{"type":"object","properties":{
				` + pathSchema + `,
				"expectedVersion":{"type":"integer","minimum":0,"description":"读取首行的基线版本，新增草稿续改仍传 0。"},
				"edits":{"type":"array","description":"依次应用的替换，每项针对上一项的结果。","minItems":1,"maxItems":20,
					"items":{"type":"object","properties":{
						"oldText":{"type":"string","minLength":1,"description":"非空且仅出现一次的原文，不含展示行号。"},
						"newText":{"type":"string","description":"替换文本，须不同于原文，空串表示局部删除。"}
					},"required":["oldText","newText"],"additionalProperties":false}},
				"summary":{"type":"string","description":"可选，简短中文变更说明。"}
			},"required":["path","expectedVersion","edits"],"additionalProperties":false}`),
		},
		{
			Name:        "write_file",
			Description: "已有文件及新增草稿须先完整读取。将完整文本写入当前会话隔离草稿，整文件替换目标内容（不支持追加或局部补丁，不改主目录）。写回原基线内容会抵消已有草稿；禁止覆写二进制文件或目录。",
			Parameters: json.RawMessage(`{"type":"object","properties":{
				` + pathSchema + `,
				"content":{"type":"string","description":"完整 UTF-8 文本，上限 256 KiB，不含 NUL；空字符串会清空文件，仅在明确要求时使用。须剥离 read_file 版本头、范围、尾注与展示行号，保留原格式且不用占位符省略正文。"},
				"expectedVersion":{"type":"integer","minimum":0,"description":"确认不存在的新文件传 0；已有文件或草稿传首行 version: vN 的基线整数 N（新增草稿续改仍传 0）；已标删文本重写传原基线。"},
				"summary":{"type":"string","description":"可选，简短中文变更说明，供成员在变更集审查时查看。"}
			},"required":["path","content","expectedVersion"],"additionalProperties":false}`),
		},
		{
			Name:        "delete_file",
			Description: "在会话草稿中标记删除已有文件，不改主目录。删除已有新增草稿前须先完整读取（抵消该条新增）；不可删除目录、不存在文件或重复标删。",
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
	errEditMatch = errors.New("请重新 read_file 核对锚点")
	errFile      = errors.New("工作空间文件操作失败")
)

type toolFailureKind int

const (
	toolFailureHard toolFailureKind = iota
	toolFailureExpected
)

type toolFailure struct {
	kind toolFailureKind
	err  error
}

func (e *toolFailure) Error() string { return e.err.Error() }
func (e *toolFailure) Unwrap() error { return e.err }
func expected(err error) error       { return &toolFailure{toolFailureExpected, err} }
func isExpected(err error) bool {
	var f *toolFailure
	return errors.As(err, &f) && f.kind == toolFailureExpected
}

// 仅在合法参数产生业务失败后调用。对象键顺序无关，保留数组顺序、文本和整数精度。
type failureKey struct {
	tool, path string
	digest     [32]byte
}

func semanticKey(call ToolCall) failureKey {
	args := map[string]any{}
	d := json.NewDecoder(strings.NewReader(normalizedArgs(call.Name, call.Arguments)))
	d.UseNumber()
	if d.Decode(&args) != nil {
		return failureKey{tool: call.Name, digest: sha256.Sum256([]byte(call.Arguments))}
	}
	delete(args, "summary")
	key := failureKey{tool: call.Name}
	for _, field := range []string{"path", "dir"} {
		if path, ok := args[field].(string); ok {
			if p, err := checkedPath(path); err == nil {
				key.path = safepath.PathKey(p)
				args[field] = key.path
			}
		}
	}
	if call.Name == "read_file" {
		if args["startLine"] == nil {
			args["startLine"] = 1
		}
		if args["maxLines"] == nil {
			args["maxLines"] = math.MaxInt
		}
	}
	if call.Name == "search_files" && args["maxResults"] == nil {
		args["maxResults"] = 30
	}
	raw, _ := json.Marshal(args)
	key.digest = sha256.Sum256(raw)
	return key
}

func normalizedArgs(name, args string) string {
	if (name == "list_files" || name == "list_drafts") && strings.TrimSpace(args) == "" {
		return "{}"
	}
	return args
}

// 逐个检查键，避免重复字段静默覆盖正文或版本。对象结束后只能有空白。
func validObject(raw string) bool {
	return checkObject(raw, false)
}

// 工具参数没有可空字段。仅在执行阶段拒绝 null，保留历史中的失败观测。
func checkObject(raw string, rejectNull bool, keys ...string) bool {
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
		if err != nil || !ok || (rejectNull && !slices.Contains(keys, name)) {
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
	typ := reflect.TypeOf(dst).Elem()
	keys := make([]string, typ.NumField())
	for i := range keys {
		keys[i] = typ.Field(i).Tag.Get("json")
	}
	if !checkObject(raw, true, keys...) || !validSurrogates(raw) {
		return false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst) == nil
}

// encoding/json 会把未配对的代理项替换为 U+FFFD，执行前检查原始转义。
func validSurrogates(raw string) bool {
	high := false
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) || raw[i+1] != 'u' {
			if high {
				return false
			}
			if raw[i] == '\\' {
				i++
			}
			continue
		}
		if i+6 > len(raw) {
			return false
		}
		n, err := strconv.ParseUint(raw[i+2:i+6], 16, 16)
		if err != nil || high != (n >= 0xdc00 && n <= 0xdfff) {
			return false
		}
		high = n >= 0xd800 && n <= 0xdbff
		i += 5
	}
	return !high
}

type textEdit struct {
	Old string  `json:"oldText"`
	New *string `json:"newText"`
}

func decodeEdits(raw []json.RawMessage) ([]textEdit, error) {
	if len(raw) < 1 || len(raw) > 20 {
		return nil, errArgs
	}
	edits := make([]textEdit, len(raw))
	for i, r := range raw {
		if !decodeArgs(string(r), &edits[i]) || edits[i].Old == "" || edits[i].New == nil {
			return nil, errArgs
		}
	}
	return edits, nil
}

func validText(body string) bool {
	return len(body) <= filesvc.MaxAgentTextBytes && !strings.ContainsRune(body, 0) && utf8.ValidString(body)
}

// applyEdits 在内存副本上顺序应用 1~20 条字面锚点替换，全部通过后才交由草稿事务原子落盘。
// 使用 Index/LastIndex 严格判定唯一匹配（避免 strings.Count 对 "aaa"/"aa" 重叠子串误判），
// 并仅对纯 CRLF 文件执行换行兜底与行尾统一保护，混合行尾文件只接受严格字面匹配。
func applyEdits(cur string, edits []textEdit) (string, error) {
	crlf := strings.Contains(cur, "\r\n") && !strings.Contains(strings.ReplaceAll(cur, "\r\n", ""), "\n")
	for i, edit := range edits {
		old, next := edit.Old, *edit.New
		if old == next {
			return "", expected(fmt.Errorf("第 %d 项新旧文本相同", i+1))
		}
		first := strings.Index(cur, old)
		if crlf && first < 0 && !strings.Contains(old, "\r\n") {
			old = strings.ReplaceAll(old, "\n", "\r\n")
			first = strings.Index(cur, old)
		}
		if first < 0 || first != strings.LastIndex(cur, old) {
			return "", expected(fmt.Errorf("第 %d 项未匹配或匹配不唯一，%w", i+1, errEditMatch))
		}
		end := first + len(old)
		if crlf {
			split := func(pos int) bool { return pos > 0 && pos < len(cur) && cur[pos-1] == '\r' && cur[pos] == '\n' }
			if split(first) || split(end) {
				return "", expected(fmt.Errorf("第 %d 项切开了 CRLF，%w", i+1, errEditMatch))
			}
			next = strings.ReplaceAll(strings.ReplaceAll(next, "\r\n", "\n"), "\n", "\r\n")
		}
		cur = cur[:first] + next + cur[end:]
	}
	if !validText(cur) {
		return "", errArgs
	}
	return cur, nil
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
	return s.execute(ctx, sessionID, runID, operator, call, nil)
}

func (s *Service) execute(ctx context.Context, sessionID, runID, operator string, call ToolCall, trace *toolTrace) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	args := normalizedArgs(call.Name, call.Arguments)
	switch call.Name {
	case "list_files":
		var in struct {
			Dir *string `json:"dir"`
		}
		if !decodeArgs(args, &in) {
			return "", errArgs
		}
		dir := ""
		if in.Dir != nil {
			p, err := checkedPath(*in.Dir)
			if err != nil {
				return "", err
			}
			dir = p
		}
		return s.listDirectory(ctx, sessionID, dir)
	case "list_drafts":
		if !decodeArgs(args, &struct{}{}) {
			return "", errArgs
		}
		return s.listDrafts(ctx, sessionID)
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
		start, count := 1, math.MaxInt
		if in.StartLine != nil {
			start = *in.StartLine
		}
		if in.MaxLines != nil {
			count = *in.MaxLines
		}
		return s.readPage(ctx, sessionID, p, start, count, trace)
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
	case "edit_file":
		var in struct {
			Path            string            `json:"path"`
			ExpectedVersion *int              `json:"expectedVersion"`
			Edits           []json.RawMessage `json:"edits"`
			Summary         string            `json:"summary"`
		}
		if !decodeArgs(args, &in) || in.ExpectedVersion == nil || *in.ExpectedVersion < 0 {
			return "", errArgs
		}
		edits, err := decodeEdits(in.Edits)
		if err != nil {
			return "", err
		}
		p, err := checkedPath(in.Path)
		if err != nil {
			return "", err
		}
		return s.editDraft(ctx, sessionID, runID, false, filesvc.SaveTextInput{Path: p, Operator: operator, ExpectedVersion: *in.ExpectedVersion, Summary: in.Summary}, edits, trace)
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
		}, nil, trace)
	case "write_file":
		var in struct {
			Path            string  `json:"path"`
			Content         *string `json:"content"`
			ExpectedVersion *int    `json:"expectedVersion"`
			Summary         string  `json:"summary"`
		}
		if !decodeArgs(args, &in) || in.Content == nil || in.ExpectedVersion == nil || *in.ExpectedVersion < 0 ||
			!validText(*in.Content) {
			return "", errArgs
		}
		p, err := checkedPath(in.Path)
		if err != nil {
			return "", err
		}
		return s.editDraft(ctx, sessionID, runID, false, filesvc.SaveTextInput{
			Path: p, Operator: operator, Content: *in.Content, ExpectedVersion: *in.ExpectedVersion, Summary: in.Summary,
		}, nil, trace)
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
	return s.readPage(ctx, sessionID, path, start, count, nil)
}

const maxReadBytes = 16 << 10
const dedupMessage = "已读取该范围，内容未变化（去重），请使用上下文中的原文"

func (fp fileFingerprint) header() string {
	if fp.Stale {
		return fmt.Sprintf("version: v%d (draft; stale, main is v%d)\n主目录已更新，请先由成员撤销该条草稿后再重读主目录\n", fp.BaseVersion, fp.CurrentVersion)
	}
	if fp.IsDraft {
		return fmt.Sprintf("version: v%d (draft)\n", fp.BaseVersion)
	}
	return fmt.Sprintf("version: v%d\n", fp.BaseVersion)
}

func (s *Service) readPage(ctx context.Context, sessionID, path string, start, count int, trace *toolTrace) (string, error) {
	view, err := s.buildOverlaySnapshot(ctx, sessionID)
	if err != nil {
		return "", err
	}
	body, fp, err := view.read(ctx, s.files, path)
	if err != nil {
		return "", err
	}
	total := strings.Count(body, "\n")
	if body != "" && !strings.HasSuffix(body, "\n") {
		total++
	}
	header := fp.header()
	if start > max(total, 1) {
		return fmt.Sprintf("%srange: startLine=%d 越界 / total %d (%d bytes, trailing_newline=%t)\n", header, start, total, len(body), strings.HasSuffix(body, "\n")), nil
	}
	// 空文件用 [1,1] 记录已展示的空内容，输出仍为零行。
	end := start - 1 + min(count, max(total, 1)-start+1)
	key := safepath.PathKey(path)
	if trace != nil && !fp.Stale && trace.evidence(key, fp, start, end).dedup {
		return header + dedupMessage + "\n", nil
	}
	result, complete := formatPage(header, body, start, end, total)
	if trace != nil {
		trace.recordRead(key, fp, start, complete, max(total, 1))
	}
	return result, ctx.Err()
}

// 先尝试完整返回请求区间。超限时从最后一条完整行回退，给实际尾注留足空间。
func formatPage(header, body string, start, end, total int) (string, int) {
	if total == 0 {
		return header + "range: empty file (0 bytes)\n", 1
	}
	meta := func(last int) string {
		return fmt.Sprintf("%srange: lines %d-%d / total %d (%d bytes, trailing_newline=%t)\n", header, start, last, total, len(body), strings.HasSuffix(body, "\n"))
	}
	var out strings.Builder
	offsets := []int{0}
	n := 0
	for line := range strings.Lines(body) {
		n++
		if n < start {
			continue
		}
		fmt.Fprintf(&out, "%d: ", n)
		line = strings.TrimSuffix(line, "\n")
		out.WriteString(bytePrefix(line, maxReadBytes))
		out.WriteByte('\n')
		if out.Len() > maxReadBytes {
			break
		}
		offsets = append(offsets, out.Len())
		if n == end {
			break
		}
	}
	data := out.String()
	last := start + len(offsets) - 2
	if last == end {
		tail := ""
		if end < total {
			tail = fmt.Sprintf("[maxLines 截断，剩余 %d 行，请用 startLine=%d 续读]\n", total-end, end+1)
		}
		if h := meta(end); len(h)+len(data)+len(tail) <= maxReadBytes {
			return h + data + tail, end
		}
	}
	for last = min(last, end-1); last >= start; last-- {
		finish := offsets[last-start+1]
		h := meta(last + 1)
		tail := fmt.Sprintf("\n[16 KiB 截断，第 %d 行未完整返回，请用 startLine=%d 续读]\n", last+1, last+1)
		space := maxReadBytes - len(h) - len(tail)
		if piece := bytePrefix(data, space); len(piece) > finish+len(strconv.Itoa(last+1))+2 {
			return h + piece + tail, last
		}
		h = meta(last)
		tail = fmt.Sprintf("[16 KiB 行间截断，请用 startLine=%d 续读]\n", last+1)
		if len(h)+finish+len(tail) <= maxReadBytes {
			return h + data[:finish] + tail, last
		}
	}
	h := meta(start)
	const note = "\n[单行超过 16 KiB 返回上限，已截断，无法按行完整读取]\n"
	return h + bytePrefix(data, maxReadBytes-len(h)-len(note)) + note, start - 1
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
			if !isExpected(err) {
				return "", err
			}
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
