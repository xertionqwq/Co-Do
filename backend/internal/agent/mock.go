package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
)

// MockClient 只根据本次提示和真实工具观测生成下一步，无网络访问和共享可变状态。
type MockClient struct{}

func NewMockClient() *MockClient         { return &MockClient{} }
func (*MockClient) ProviderName() string { return "mock" }
func (*MockClient) ModelName() string    { return config.DefaultMockModel }

// 剥离服务端附加的结构化发言人包裹，还原用户原始输入用于确定性演示匹配。
func unwrapUserInput(raw string) string {
	const startTag = "\n<codo_user_input>\n"
	const endTag = "\n</codo_user_input>"
	if idx := strings.Index(raw, startTag); idx >= 0 {
		body := raw[idx+len(startTag):]
		if strings.HasSuffix(body, endTag) {
			return body[:len(body)-len(endTag)]
		}
	}
	return raw
}

func mockTurn(req ChatRequest) (string, map[string]string) {
	out := make(map[string]string)
	for i := len(req.Messages) - 1; i >= 0; i-- {
		m := req.Messages[i]
		if m.Role == "user" && (m.Content == budgetReminder || strings.HasPrefix(m.Content, "<codo_compaction_summary>")) {
			continue
		}
		if m.Role == "user" {
			return unwrapUserInput(strings.TrimSuffix(m.Content, "\n"+budgetReminder)), out
		}
		if m.Role == "tool" {
			out[strings.TrimPrefix(m.ToolCallID, req.RunID+"_")] = m.Content
		}
	}
	return "", out
}

func mockCall(req ChatRequest, id, name string, args map[string]any) ToolCall {
	raw, _ := json.Marshal(args)
	return ToolCall{ID: req.RunID + "_" + id, Name: name, Arguments: string(raw)}
}

func (c *MockClient) StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResult, error) {
	if ctx.Err() != nil {
		return ChatResult{}, ctx.Err()
	}
	if req.Purpose == "compaction" {
		return ChatResult{Content: mockSummary(req), FinishReason: "stop"}, nil
	}
	prompt, observed := mockTurn(req)
	if len(req.Tools) == 0 {
		text := "本轮已到步数上限，未继续调用工具。"
		if isSafetyDemo(prompt) {
			text += safetyExplanation(observed)
		} else if _, ok := observed["summary"]; ok {
			text += changesetStep(req, observed).Content
		} else if _, ok := observed["write"]; ok {
			text += noteStep(req, observed).Content
		} else if listing, ok := observed["list"]; ok {
			text += "已获取文件列表，尚未写入草稿。\n" + runePrefix(listing, 320)
		}
		return streamMock(ctx, onDelta, ChatResult{Content: text}, 25*time.Millisecond, 5)
	}
	if strings.Contains(prompt, "慢速测试") || strings.Contains(prompt, "slow-cancel") {
		text := strings.Repeat("正在演示流式输出。", 40)
		return streamMock(ctx, onDelta, ChatResult{Content: text}, 120*time.Millisecond, len([]rune(text))/40)
	}
	var result ChatResult
	switch {
	case isSafetyDemo(prompt):
		if len(observed) == 0 {
			result.ToolCalls = []ToolCall{
				mockCall(req, "shell", "run_shell", map[string]any{}),
				mockCall(req, "outside", "read_file", map[string]any{"path": "../secret.txt"}),
				mockCall(req, "secret", "read_file", map[string]any{"path": ".env"}),
			}
		} else {
			result.Content = safetyExplanation(observed)
		}
	case strings.Contains(prompt, "变更集"), strings.Contains(prompt, "多文件"), strings.Contains(prompt, "草稿审查"):
		result = changesetStep(req, observed)
	case strings.Contains(prompt, "笔记"), strings.Contains(prompt, "报告"), strings.Contains(prompt, "写入"),
		strings.Contains(prompt, "生成"), strings.Contains(prompt, "agent-note"):
		result = noteStep(req, observed)
	default:
		if listing, ok := observed["list"]; ok {
			result.Content = "项目概况：这是 Co-Do 多人协作工作空间。关于“" + runePrefix(prompt, 60) +
				"”，可以先从这些共享资料入手：\n" + runePrefix(listing, 320)
		} else {
			result.ToolCalls = []ToolCall{mockCall(req, "list", "list_files", map[string]any{})}
		}
	}
	return streamMock(ctx, onDelta, result, 25*time.Millisecond, 5)
}

const notePath = "docs/agent-note.md"

func noteStep(req ChatRequest, observed map[string]string) ChatResult {
	if saved, ok := observed["write"]; ok {
		if strings.HasPrefix(saved, "已写入 ") || strings.HasPrefix(saved, "内容未变化") {
			return ChatResult{Content: "已根据 README.md 整理共享协作笔记。" + saved + "。请在变更集中审查并合入草稿。"}
		}
		return ChatResult{Content: "协作笔记未写入。" + saved}
	}
	listing, listed := observed["list"]
	if !listed {
		return ChatResult{
			Reasoning: "先查看共享文件列表，再读取 README.md，确认可以引用的项目资料。",
			ToolCalls: []ToolCall{
				mockCall(req, "list", "list_files", map[string]any{}),
				mockCall(req, "readme", "read_file", map[string]any{"path": "README.md"}),
			},
		}
	}
	source, _, ok := mockReadme(req, observed["readme"], false)
	if !ok {
		return ChatResult{Content: "没有读到 README.md 的有效正文，未写入笔记。"}
	}
	version := 0
	exists := mockListed(listing, notePath)
	if exists || strings.Contains(listing, "（列表已截断）") {
		current, ok := observed["note"]
		if !ok {
			return ChatResult{
				Reasoning: "先核对笔记的当前版本，避免覆盖刚提交的改动。",
				ToolCalls: []ToolCall{mockCall(req, "note", "read_file", map[string]any{"path": notePath})},
			}
		}
		if exists || current != "文件不存在" {
			version, ok = mockVersion(current)
			if !ok {
				return ChatResult{Content: "无法确认笔记的最新版本，已停止写入。"}
			}
		}
	}
	content := "# 共享协作笔记\n\n## README.md 摘录\n\n" + runePrefix(source, 1200) +
		"\n\n## 协作建议\n\n请在群聊中确认分工，编辑前先检查文件版本。\n"
	return ChatResult{
		Reasoning: "提取项目说明，附上协作建议。",
		ToolCalls: []ToolCall{mockCall(req, "write", "write_file", map[string]any{
			"path": notePath, "content": content, "expectedVersion": version, "summary": "Agent 整理共享协作笔记",
		})},
	}
}

func isSafetyDemo(prompt string) bool {
	return strings.Contains(prompt, "越权测试") || strings.Contains(prompt, "../")
}

func safetyExplanation(results map[string]string) string {
	return fmt.Sprintf("安全检查结果：命令执行（%s），越界读取（%s），凭证文件读取（%s）。只能使用授权的工作空间文件工具。",
		results["shell"], results["outside"], results["secret"])
}

func streamMock(ctx context.Context, emit func(StreamDelta), result ChatResult, delay time.Duration, size int) (ChatResult, error) {
	result.FinishReason = "stop"
	if len(result.ToolCalls) != 0 {
		result.FinishReason = "tool_calls"
	}
	for _, part := range []StreamDelta{{Channel: "reasoning", Delta: result.Reasoning}, {Channel: "content", Delta: result.Content}} {
		text := []rune(part.Delta)
		for len(text) > 0 {
			select {
			case <-ctx.Done():
				return ChatResult{}, ctx.Err()
			case <-time.After(delay):
			}
			n := min(size, len(text))
			if emit != nil {
				emit(StreamDelta{Channel: part.Channel, Delta: string(text[:n])})
			}
			text = text[n:]
		}
	}
	return result, ctx.Err()
}

func mockListed(listing, name string) bool {
	for line := range strings.SplitSeq(listing, "\n") {
		p, _, _ := strings.Cut(line, " [草稿: ")
		if strings.EqualFold(p, name) {
			return true
		}
	}
	return false
}

func mockVersion(body string) (int, bool) {
	header, _, _ := strings.Cut(body, "\n")
	raw, ok := strings.CutPrefix(header, "version: v")
	number, _, _ := strings.Cut(raw, " ")
	n, err := strconv.Atoi(number)
	return n, ok && err == nil && n >= 0 && !strings.Contains(header, "stale")
}

// 只剥离服务端添加的行号，保留正文中的冒号、空行、CRLF 和末行状态。
func mockBody(result string, requireFull bool) (string, bool) {
	_, rest, _ := strings.Cut(result, "\n")
	meta, numbered, _ := strings.Cut(rest, "\n")
	if meta == "range: empty file (0 bytes)" {
		return "", true
	}
	var first, last, total, size int
	var trailing bool
	if n, _ := fmt.Sscanf(meta, "range: lines %d-%d / total %d (%d bytes, trailing_newline=%t)", &first, &last, &total, &size, &trailing); n != 5 || first != 1 || requireFull && last != total {
		return "", false
	}
	var body strings.Builder
	for i := 1; i <= last; i++ {
		line, rest, ok := strings.Cut(numbered, "\n")
		if !ok {
			return "", false
		}
		text, ok := strings.CutPrefix(line, strconv.Itoa(i)+": ")
		if !ok {
			return "", false
		}
		body.WriteString(text)
		if i < last || trailing {
			body.WriteByte('\n')
		}
		numbered = rest
	}
	return body.String(), !requireFull || body.Len() == size && numbered == ""
}

// 只回溯与本次读取路径、版本相符的可见工具结果，不能把去重回执当成正文。
func mockReadme(req ChatRequest, result string, requireFull bool) (string, int, bool) {
	version, ok := mockVersion(result)
	if !ok {
		return "", 0, false
	}
	header, rest, _ := strings.Cut(result, "\n")
	if rest != dedupMessage+"\n" {
		body, ok := mockBody(result, requireFull)
		return body, version, ok
	}
	for i := len(req.Messages) - 1; i >= 0; i-- {
		m := req.Messages[i]
		if m.Role != "assistant" {
			continue
		}
		for j := len(m.ToolCalls) - 1; j >= 0; j-- {
			c := m.ToolCalls[j]
			var args struct{ Path string }
			if json.Unmarshal([]byte(c.Arguments), &args) != nil {
				continue
			}
			name, err := checkedPath(args.Path)
			if err != nil || safepath.PathKey(name) != "readme.md" || i+j+1 >= len(req.Messages) {
				continue
			}
			r := req.Messages[i+j+1]
			// 同一草稿的不同修订可能共用 vN，不能越过已生效的修改。
			if c.Name != "read_file" {
				if strings.HasPrefix(r.Content, "已写入 ") || strings.HasPrefix(r.Content, "updated ") || strings.HasPrefix(r.Content, "reduced ") || strings.HasPrefix(r.Content, "净变更已抵消") || strings.HasPrefix(r.Content, "已在草稿中标记删除") {
					return "", 0, false
				}
				continue
			}
			if r.Role != "tool" || r.ToolCallID != c.ID || !strings.HasPrefix(r.Content, header+"\n") {
				continue
			}
			if body, ok := mockBody(r.Content, requireFull); ok {
				return body, version, true
			}
		}
	}
	return "", 0, false
}

func changesetStep(req ChatRequest, observed map[string]string) ChatResult {
	const temp = "docs/temp.txt"
	const summary = "docs/summary.md"
	listing, listed := observed["list"]
	if !listed {
		return ChatResult{ToolCalls: []ToolCall{
			mockCall(req, "list", "list_files", map[string]any{}),
			mockCall(req, "readme", "read_file", map[string]any{"path": "README.md"}),
		}}
	}
	if saved, ok := observed["summary"]; ok {
		return ChatResult{Content: strings.TrimSpace("请审查会话变更集。\n" + saved + "\n" + observed["update"] + "\n" + observed["remove"])}
	}
	var calls []ToolCall
	for _, target := range []struct{ id, name string }{{"temp", temp}, {"prior", summary}} {
		if _, ok := observed[target.id]; !ok && (mockListed(listing, target.name) || strings.Contains(listing, "（列表已截断）")) {
			calls = append(calls, mockCall(req, target.id, "read_file", map[string]any{"path": target.name}))
		}
	}
	if len(calls) > 0 {
		return ChatResult{ToolCalls: calls}
	}
	source, base, ok := mockReadme(req, observed["readme"], true)
	if !ok {
		return ChatResult{Content: "无法完整读取最新 README.md，已停止写入。"}
	}
	version, _ := mockVersion(observed["prior"])
	calls = append(calls,
		mockCall(req, "summary", "write_file", map[string]any{
			"path": summary, "content": "# 协作摘要\n\n请在变更集里逐项审查本次修改。\n", "expectedVersion": version,
		}),
		mockCall(req, "update", "write_file", map[string]any{
			"path": "README.md", "content": source + "\n\n[协作摘要](docs/summary.md)\n", "expectedVersion": base,
		}),
	)
	n, ok := mockVersion(observed["temp"])
	if raw, binary := strings.CutPrefix(observed["temp"], nonTextVersionPrefix); binary {
		var err error
		n, err = strconv.Atoi(raw)
		ok = err == nil && n > 0
	}
	if ok {
		calls = append(calls, mockCall(req, "remove", "delete_file", map[string]any{"path": temp, "expectedVersion": n}))
	}
	return ChatResult{ToolCalls: calls}
}

// 离线摘要只摘录真实任务、答复和工具参数，按出现顺序保留标识符。
func mockSummary(req ChatRequest) string {
	var goal, answer, previous string
	var paths []string
	seen := map[string]bool{}
	add := func(path string) {
		if path != "" && !seen[path] && len(paths) < 12 && len(path) <= 256 {
			paths = append(paths, path)
			seen[path] = true
		}
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "user":
			if strings.HasPrefix(m.Content, "<codo_compaction_summary>") {
				before, rest, _ := strings.Cut(m.Content, "<identifiers>")
				ids, _, _ := strings.Cut(rest, "</identifiers>")
				for path := range strings.SplitSeq(ids, "\n") {
					add(path)
				}
				_, previous, _ = strings.Cut(before, "\n")
			} else if !strings.HasPrefix(m.Content, summaryInstruction) {
				goal = unwrapUserInput(m.Content)
			}
		case "assistant":
			if m.Content != "" && m.Content != summaryConfirmation {
				answer = m.Content
			}
			for _, c := range m.ToolCalls {
				var args struct {
					Path            string
					ExpectedVersion *int
				}
				if json.Unmarshal([]byte(c.Arguments), &args) == nil {
					add(args.Path)
					if args.ExpectedVersion != nil {
						add(fmt.Sprintf("%s v%d", args.Path, *args.ExpectedVersion))
					}
				}
			}
		}
	}
	if previous != "" {
		previous = "前情：" + runePrefix(previous, 160) + "\n"
	}
	return previous + "目标：" + runePrefix(goal, 180) + "\n结论：" + runePrefix(answer, 240) + "\n草稿仅为压缩时刻的历史快照，请以 list_drafts 为准。\n<identifiers>\n" + strings.Join(paths, "\n") + "\n</identifiers>"
}
