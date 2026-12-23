package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/config"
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
		if m.Role == "user" {
			return unwrapUserInput(m.Content), out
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
	prompt, observed := mockTurn(req)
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
		if strings.HasPrefix(saved, "已写入 ") {
			return ChatResult{Content: "已根据 README.md 整理共享协作笔记。" + saved + "。团队成员可以打开文件查看内容和版本历史。"}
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
	source := observed["readme"]
	if !strings.HasPrefix(source, "version: v") {
		return ChatResult{Content: "没有读到 README.md 的有效正文，未写入笔记。"}
	}
	version := 0
	exists := strings.Contains(strings.ToLower(listing), "\n"+notePath+"\n")
	if exists || strings.Contains(listing, "（列表已截断）") {
		current, ok := observed["note"]
		if !ok {
			return ChatResult{
				Reasoning: "先核对笔记的当前版本，避免覆盖刚提交的改动。",
				ToolCalls: []ToolCall{mockCall(req, "note", "read_file", map[string]any{"path": notePath})},
			}
		}
		if exists || current != "文件不存在" {
			header, _, _ := strings.Cut(current, "\n")
			var err error
			version, err = strconv.Atoi(strings.TrimPrefix(header, "version: v"))
			if err != nil || version <= 0 {
				return ChatResult{Content: "无法确认笔记的最新版本，已停止写入。"}
			}
		}
	}
	content := "# 共享协作笔记\n\n## README.md 摘录\n\n" + runePrefix(source, 1200) +
		"\n\n## 协作建议\n\n请在群聊中确认分工，编辑前先检查文件版本。\n"
	return ChatResult{
		Reasoning: "提取项目说明，附上来源版本和协作建议。",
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

// 三项演示恰好触发默认熔断。只在本地补充第二步说明，保留失败终态，不再调模型或执行工具。
func (x *execution) explainMockDenials(ctx context.Context) {
	if _, ok := x.service.client.(*MockClient); !ok || x.step != 1 {
		return
	}
	req := ChatRequest{RunID: x.run.ID, Messages: buildMessagesWithMembers(x.events, x.run.ID, x.memberNames)}
	prompt, results := mockTurn(req)
	if !isSafetyDemo(prompt) || len(results) != 3 {
		return
	}
	x.step++
	ctx, cancel := context.WithTimeout(ctx, x.service.opts.StepTimeout)
	defer cancel()
	buf := deltaBuffer{task: x, ctx: ctx}
	result, err := streamMock(ctx, buf.add, ChatResult{Content: safetyExplanation(results)}, 25*time.Millisecond, 5)
	buf.close()
	if err == nil {
		_ = x.assistant(ctx, result)
	}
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
