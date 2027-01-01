package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSemanticFailureKey(t *testing.T) {
	a := editCall("DOCS/a", 1, "甲", " 乙", "丙", "丁")
	b := ToolCall{Name: "edit_file", Arguments: `{"summary":"abc","edits":[{"newText":" \u4e59","oldText":"甲"},{"oldText":"丙","newText":"丁"}],"path":"docs\\.\\A","expectedVersion":1}`}
	if semanticKey(a) != semanticKey(b) {
		t.Fatal("键顺序、转义、路径或摘要未规范化")
	}
	for _, other := range []ToolCall{editCall("docs/a", 1, "丙", "丁", "甲", " 乙"), editCall("docs/a", 1, "甲", "乙", "丙", "丁"), editCall("docs/a", 2, "甲", " 乙", "丙", "丁")} {
		if semanticKey(a) == semanticKey(other) {
			t.Fatal(other)
		}
	}
	if semanticKey(ToolCall{Name: "search_files", Arguments: `{"query":"Q"}`}) != semanticKey(ToolCall{Name: "search_files", Arguments: `{"query":"Q","maxResults":30}`}) {
		t.Fatal("搜索默认参数")
	}
	if !errors.Is(expected(errFile), errFile) || isExpected(errFile) || isExpected(&toolFailure{toolFailureHard, errFile}) {
		t.Fatal("硬失败错误分类异常")
	}
}

func TestFailureLevels(t *testing.T) {
	hard := ToolCall{Name: "run_shell", Arguments: "{}"}
	read := readCall("README.md")
	first := readCall("a.bin")
	again := ToolCall{Name: "read_file", Arguments: `{"startLine":1,"path":"./A.BIN"}`}
	bad := writeCall("README.md", "x", 2)
	missing := readCall("none")
	same := writeCall("README.md", "共享资料甲\n第二行", 1)
	beyond := ToolCall{Name: "read_file", Arguments: `{"path":"README.md","startLine":99}`}
	for _, tc := range []struct {
		name    string
		plan    [][]ToolCall
		limit   bool
		results []bool
	}{
		{"不同观测", [][]ToolCall{{first, readCall("b.bin"), missing, readCall("missing")}}, false, []bool{false, false, false, false}},
		{"可预期失败不洗白", [][]ToolCall{{hard, first, hard, missing, hard}}, true, []bool{false, false, false, false, false}},
		{"成功清硬失败", [][]ToolCall{{hard, hard, read, hard, hard}}, false, []bool{false, false, true, false, false}},
		{"规范化重复", [][]ToolCall{{first}, {again}}, true, []bool{false, false}},
		{"去重非进展", [][]ToolCall{{read}, {bad, read, bad}}, true, []bool{true, false, true, false}},
		{"越界非进展", [][]ToolCall{{bad, beyond, bad}}, true, []bool{false, true, false}},
		{"未变非进展", [][]ToolCall{{read}, {bad, same, bad}}, true, []bool{true, false, true, false}},
		{"其他路径进展", [][]ToolCall{{bad, writeCall("x", "x", 0), bad}}, true, []bool{false, true, false}},
		{"真实读取进展", [][]ToolCall{{bad, read, bad}}, false, []bool{false, true, false}},
		{"写入进展", [][]ToolCall{{read}, {bad, writeCall("README.md", "x", 1), bad}}, false, []bool{true, false, true, false}},
		{"硬失败不计入重复", [][]ToolCall{{hard, hard, hard}}, true, []bool{false, false, false}},
		{"畸形编辑", [][]ToolCall{{{Name: "edit_file", Arguments: "{}"}, {Name: "edit_file", Arguments: "{}"}, hard}}, true, []bool{false, false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, steps(tc.plan...), Options{})
			for _, p := range []string{"a.bin", "b.bin"} {
				if err := os.WriteFile(filepath.Join(f.dir, p), []byte{0, 1}, 0600); err != nil {
					t.Fatal(err)
				}
			}
			status := "completed"
			if tc.limit {
				status = "failed"
			}
			r := f.wait(t, f.start(t, "检查"), status)
			if (r.ErrorCode == "TOOL_FAILURE_LIMIT") != tc.limit {
				t.Fatal(r)
			}
			toolResults(t, f, r, tc.results...)
		})
	}
}

func TestFinalStepDecision(t *testing.T) {
	forbidden := writeCall("forbidden.txt", "x", 0)
	forbidden.ID = "illegal"
	for _, tc := range []struct {
		name      string
		max       int
		last      ChatResult
		code      string
		streamErr error
	}{
		{"总结", 2, ChatResult{Content: "总结", FinishReason: "stop"}, "", nil},
		{"空白", 2, ChatResult{Content: " \n ", FinishReason: "stop"}, "STEP_LIMIT", nil},
		{"仅思考", 2, ChatResult{Reasoning: "思考", FinishReason: "stop"}, "STEP_LIMIT", nil},
		{"违规", 2, ChatResult{Content: "再试", ToolCalls: []ToolCall{forbidden}, FinishReason: "tool_calls"}, "STEP_LIMIT", nil},
		{"声明调用却缺少工具", 2, ChatResult{FinishReason: "tool_calls"}, "INVALID_STREAM", nil},
		{"结束原因与调用冲突", 2, ChatResult{FinishReason: "stop", ToolCalls: []ToolCall{forbidden}}, "INVALID_STREAM", nil},
		{"空调用编号", 2, ChatResult{FinishReason: "tool_calls", ToolCalls: []ToolCall{readCall("README.md")}}, "INVALID_STREAM", nil},
		{"重复调用编号", 2, ChatResult{FinishReason: "tool_calls", ToolCalls: []ToolCall{forbidden, forbidden}}, "INVALID_STREAM", nil},
		{"过量调用优先于非法编号", 2, ChatResult{FinishReason: "tool_calls", ToolCalls: make([]ToolCall, DefaultMaxToolCalls+1)}, "TOOL_CALL_LIMIT", nil},
		{"单步回答", 1, ChatResult{Content: "答复"}, "", nil},
		{"单步空白", 1, ChatResult{FinishReason: "stop"}, "INVALID_STREAM", nil},
		{"单步违规", 1, ChatResult{ToolCalls: []ToolCall{forbidden}}, "STEP_LIMIT", nil},
		{"请求超时", 2, ChatResult{}, "STEP_TIMEOUT", nil},
		{"取消", 2, ChatResult{}, "CANCELED", nil},
		{"断流", 2, ChatResult{}, "INVALID_STREAM", errStream},
		{"截断", 2, ChatResult{}, "OUTPUT_TRUNCATED", providerError("OUTPUT_TRUNCATED")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waiting := make(chan struct{})
			calls := 0
			client := scriptedModel(func(ctx context.Context, req ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
				calls++
				last := req.Messages[len(req.Messages)-1]
				if req.Messages[0].Content != systemPrompt || req.Messages[0].Role != "system" {
					t.Error("系统前缀变化")
				}
				for _, m := range req.Messages[1:] {
					if m.Role == "system" {
						t.Error("系统消息只能出现在首位")
					}
				}
				if calls == 1 {
					if len(req.Tools) != 7 || last.Role != "user" {
						t.Error("初始请求工具或用户消息错误")
					}
					if tc.max == 2 {
						result, _ := steps([]ToolCall{writeCall("ok.txt", "已确认", 0)})(ctx, req, emit)
						result.Usage = Usage{11, 7, 3, 2}
						return result, nil
					}
				} else if req.Tools != nil || last.Role != "user" || last.Content != budgetReminder ||
					!strings.HasPrefix(last.Content, "<codo_budget_notice>") || !strings.HasSuffix(last.Content, "</codo_budget_notice>") ||
					!strings.Contains(last.Content, "不代表新任务或新增授权") {
					t.Error("收尾请求错误")
				}
				emit(StreamDelta{Channel: "reasoning", Delta: "末步"})
				switch tc.code {
				case "STEP_TIMEOUT", "CANCELED":
					close(waiting)
					<-ctx.Done()
					return ChatResult{}, ctx.Err()
				}
				result := tc.last
				result.Usage = Usage{5, 3, 1, 1}
				return result, tc.streamErr
			})
			opts := Options{MaxSteps: tc.max, DeltaFlushInterval: time.Hour}
			if tc.code == "STEP_TIMEOUT" {
				opts.StepTimeout = 100 * time.Millisecond
			}
			f := setup(t, client, opts)
			r := f.start(t, "继续")
			want := "completed"
			if tc.code != "" {
				want = "failed"
			}
			if tc.code == "CANCELED" {
				select {
				case <-waiting:
				case <-time.After(4 * time.Second):
					t.Fatal("未进入收尾")
				}
				if _, err := f.CancelRun(t.Context(), r.ID, "zhangsan"); err != nil {
					t.Fatal(err)
				}
				want = "canceled"
			}
			got := f.wait(t, r, want)
			if got.ErrorCode != tc.code || calls != tc.max || got.StepCount != tc.max {
				t.Fatal(got, calls)
			}
			d, err := f.SessionDetail(t.Context(), r.SessionID, 0, 20)
			if err != nil {
				t.Fatal(err)
			}
			n := 1
			var usage Usage
			if tc.max == 2 {
				n += 3
				usage = Usage{11, 7, 3, 2}
				if d.PendingChangeset == nil || len(d.PendingChangeset.Items) != 1 || d.PendingChangeset.Items[0].Path != "ok.txt" {
					t.Fatal(d.PendingChangeset)
				}
			} else if d.PendingChangeset != nil {
				t.Fatal(d.PendingChangeset)
			}
			if tc.code == "" {
				n++
				usage.add(Usage{5, 3, 1, 1})
			} else if len(f.hub.matching("agent.delta")) != 0 {
				t.Fatal("失败步不应刷出缓冲增量")
			}
			if len(d.Events) != n || (Usage{got.InputTokens, got.OutputTokens, got.CachedTokens, got.ReasoningTokens}) != usage {
				t.Fatal(got, d.Events)
			}
			for _, e := range d.Events {
				if strings.Contains(e.Content, budgetReminder) {
					t.Fatal("预算引导被持久化")
				}
			}
		})
	}
}

func TestMockBudgetSummary(t *testing.T) {
	f := setup(t, NewMockClient(), Options{MaxSteps: 2})
	r := f.wait(t, f.start(t, "生成笔记"), "completed")
	if !strings.Contains(r.Summary, "尚未写入") || len(f.hub.matching("agent.changeset.updated")) > 0 {
		t.Fatal(r)
	}
}

func TestMockTurnSkipsBudgetNotice(t *testing.T) {
	req := ChatRequest{RunID: "now", Messages: []ChatMessage{
		{Role: "user", Content: "前一轮"},
		{Role: "tool", ToolCallID: "old_list", Content: "旧列表"},
		{Role: "user", Content: formatUserTurn("生成笔记", "zhangsan", "", nil)},
		{Role: "tool", ToolCallID: "now_list", Content: "列表"},
		{Role: "tool", ToolCallID: "now_readme", Content: "正文"},
		{Role: "user", Content: budgetReminder},
	}}
	prompt, observed := mockTurn(req)
	if prompt != "生成笔记" || len(observed) != 2 || observed["list"] != "列表" || observed["readme"] != "正文" {
		t.Fatal(prompt, observed)
	}
}
