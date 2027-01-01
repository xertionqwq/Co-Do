package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type scriptedModel func(context.Context, ChatRequest, func(StreamDelta)) (ChatResult, error)

func (scriptedModel) ProviderName() string { return "test" }
func (scriptedModel) ModelName() string    { return "script" }
func (m scriptedModel) StreamChat(ctx context.Context, req ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
	return m(ctx, req, emit)
}

func alwaysCall(name string, n int) scriptedModel {
	return func(_ context.Context, req ChatRequest, _ func(StreamDelta)) (ChatResult, error) {
		calls := make([]ToolCall, n)
		for i := range calls {
			calls[i] = ToolCall{ID: fmt.Sprintf("call_%d_%d", len(req.Messages), i), Name: name, Arguments: "{}"}
		}
		return ChatResult{ToolCalls: calls, FinishReason: "tool_calls"}, nil
	}
}

func TestHardLimits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		client  LLMClient
		opts    Options
		reason  string
		steps   int
		results int
	}{
		{"步数", alwaysCall("list_files", 1), Options{MaxSteps: 2}, "步数", 2, 1},
		{"跨步连续失败", alwaysCall("run_shell", 1), Options{}, "熔断", 3, 3},
		{"步内连续失败", alwaysCall("run_shell", 8), Options{}, "熔断", 1, 3},
		{"过量调用", alwaysCall("list_files", 9), Options{}, "8", 1, 0},
		{"单步超时", NewMockClient(), Options{StepTimeout: 50 * time.Millisecond}, "单步", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, tc.client, tc.opts)
			run := f.wait(t, f.start(t, "慢速测试"), "failed")
			if run.StepCount != tc.steps || !strings.Contains(run.ErrorMessage, tc.reason) {
				t.Fatal(run)
			}
			results := 0
			for _, data := range f.hub.matching("agent.event") {
				if data["event"].(storage.AgentEventRecord).Kind == "tool_result" {
					results++
				}
			}
			if results != tc.results {
				t.Fatalf("工具结果数量 %d，期望 %d", results, tc.results)
			}
		})
	}
}

type blockingFiles struct{ FileManager }

func (blockingFiles) ListAgentTree(ctx context.Context) (filesvc.TreeResult, error) {
	<-ctx.Done()
	return filesvc.TreeResult{}, ctx.Err()
}

func TestRunAndToolDeadlines(t *testing.T) {
	f := setup(t, NewMockClient(), Options{RunTimeout: 60 * time.Millisecond})
	r := f.wait(t, f.start(t, "慢速测试"), "failed")
	if r.ErrorCode != "RUN_TIMEOUT" || !strings.Contains(r.ErrorMessage, "总时长") {
		t.Fatal(r)
	}
	g := setup(t, alwaysCall("list_files", 1), Options{ToolTimeout: 30 * time.Millisecond})
	g.files = blockingFiles{g.files}
	r = g.wait(t, g.start(t, "列文件"), "failed")
	if r.ErrorCode != "TOOL_TIMEOUT" || r.StepCount != 1 || !strings.Contains(r.ErrorMessage, "工具调用超时") {
		t.Fatal(r)
	}
}

func TestDeltaBatching(t *testing.T) {
	text := strings.Repeat("甲", 3500)
	client := scriptedModel(func(_ context.Context, _ ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
		for range 3500 {
			emit(StreamDelta{Channel: "content", Delta: "甲"})
		}
		return ChatResult{Content: text}, nil
	})
	f := setup(t, client, Options{DeltaFlushInterval: time.Second})
	run := f.wait(t, f.start(t, "合并"), "completed")
	frames := f.hub.matching("agent.delta")
	if len(frames) != 11 {
		t.Fatalf("收到 %d 帧", len(frames))
	}
	var got strings.Builder
	for _, frame := range frames {
		delta := frame["delta"].(string)
		if frame["runId"] != run.ID || frame["channel"] != "content" || frame["step"] != 1 ||
			len(delta) > 1024 || !utf8.ValidString(delta) {
			t.Fatal(frame)
		}
		got.WriteString(delta)
	}
	if got.String() != text {
		t.Fatal("合并丢失片段")
	}
}

// 单独验证硬裁剪，禁用自动摘要以保证不会把旧轮的证据混入新请求。
func croppedHistory(t *testing.T, events []storage.AgentEventRecord, current string, names map[string]string, window int) []ChatMessage {
	t.Helper()
	x := execution{RunSpec: RunSpec{History: events, RunID: current, MemberNames: names, Model: AgentModelProfile{ContextWindow: window}}, usedTools: true, compactionAttempts: 2}
	h := x.replayHistory()
	b := x.budget(ChatMessage{Role: "system", Content: systemPrompt}, nil)
	m, err := x.trim(h, b, x.microCompact(h, b, false), false)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestHistoryRoundBudget(t *testing.T) {
	events := []storage.AgentEventRecord{
		{Kind: "user_message", RunID: "old", Content: "旧问题"},
		{Kind: "assistant_message", RunID: "old", Step: 1, Content: strings.Repeat("a", 16000)},
		{Kind: "user_message", RunID: "recent", Content: "近期问题"},
		{Kind: "assistant_message", RunID: "recent", Step: 1, Content: "近期回答"},
		{Kind: "user_message", RunID: "now", Content: "本轮"},
		{Kind: "assistant_message", RunID: "now", Step: 1, Reasoning: "思考"},
		{Kind: "tool_call", RunID: "now", Step: 1, ToolCallID: "a", ToolName: "list_files"},
		{Kind: "tool_call", RunID: "now", Step: 1, ToolCallID: "b", ToolName: "list_files"},
		{Kind: "tool_result", RunID: "now", Step: 1, ToolCallID: "b", Content: "第二个"},
		{Kind: "tool_result", RunID: "now", Step: 1, ToolCallID: "a", Content: "第一个"},
	}
	events[8].ID, events[9].ID = 8, 9
	m := croppedHistory(t, events, "now", nil, 4096)
	ids := visibleResults(m)
	if len(ids) != 2 || !ids[8] || !ids[9] {
		t.Fatal(ids)
	}
	if len(m) != 7 || m[0].Content != systemPrompt || m[1].Content != "近期问题" || m[4].Reasoning != "思考" ||
		m[5].ToolCallID != "a" || m[6].ToolCallID != "b" {
		t.Fatal("整轮裁剪或结果配对异常")
	}
	x := execution{}
	x.Model.ContextWindow = 4096
	b := x.budget(m[0], nil)
	events[9].Content = strings.Repeat("a", (b.available-x.messageTokens(m[3:]...))*7/2)
	m = croppedHistory(t, events, "now", nil, 4096)
	if len(m) != 5 || m[1].Content != "本轮" || m[3].Content != events[9].Content {
		t.Fatal("当前运行被裁剪")
	}
	events[9].ToolCallID = "b"
	m = croppedHistory(t, events, "now", nil, 4096)
	ids = visibleResults(m)
	if len(ids) != 0 {
		t.Fatal("残缺步骤不应留下证据", ids)
	}
	if len(m) != 4 || m[3].Role != "user" {
		t.Fatal("重复结果不应发送")
	}
}

type pausedModel struct {
	ModelResolver
	entered chan struct{}
	release chan struct{}
}

func (m *pausedModel) Resolve(provider, model string) (ResolvedModel, error) {
	close(m.entered)
	<-m.release
	return m.ModelResolver.Resolve(provider, model)
}

func TestCloseDuringRegistration(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	m := &pausedModel{f.resolver, make(chan struct{}), make(chan struct{})}
	f.resolver = m
	started := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go func() {
		_, _, err := f.StartRun(ctx, StartRunInput{SessionID: f.session.ID, Operator: "zhangsan", Prompt: "慢速测试"})
		started <- err
	}()
	// 此时已经占位，还没有获得数据库分配的运行编号。
	select {
	case <-m.entered:
	case <-ctx.Done():
		close(m.release)
		t.Fatal("未进入登记窗口")
	}
	closed := make(chan error, 1)
	go func() { closed <- f.Close(ctx) }()
	select {
	case <-f.serviceCtx.Done():
	case <-ctx.Done():
		close(m.release)
		t.Fatal("停机未取消服务上下文")
	}
	select {
	case <-closed:
		close(m.release)
		t.Fatal("停机未等待已占位的运行")
	default:
		close(m.release)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	session, runs, _, _, err := f.GetSessionDetail(ctx, f.session.ID, 0, 10)
	if err != nil || session.Status != "idle" || len(runs) != 1 || runs[0].Status != "canceled" {
		t.Fatal(runs, err)
	}
}

type searchCorpus struct {
	FileManager
	text  string
	reads int
}

func (c *searchCorpus) ListAgentTree(context.Context) (filesvc.TreeResult, error) {
	var tree filesvc.TreeResult
	for i := range 220 {
		tree.Items = append(tree.Items, filesvc.TreeNode{
			Type: "file", Kind: "text", Path: fmt.Sprintf("file%d.txt", i), SizeBytes: int64(len(c.text)),
		})
	}
	return tree, nil
}

func (c *searchCorpus) GetContent(_ context.Context, path string, _ int) (filesvc.FileDetail, error) {
	c.reads++
	return filesvc.FileDetail{Path: path, Content: &c.text}, nil
}

func TestSearchBudgets(t *testing.T) {
	for size, want := range map[int]int{1: 200, 1 << 20: 2} {
		corpus := &searchCorpus{text: strings.Repeat("x", size)}
		s := &Service{files: corpus}
		if _, err := s.searchFiles(t.Context(), "", "无匹配", 30); err != nil || corpus.reads != want {
			t.Fatalf("每个文件 %d 字节时读取了 %d 个：%v", size, corpus.reads, err)
		}
	}
}

type timedListFiles struct {
	FileManager
	budgets []time.Duration
}

func (f *timedListFiles) ListAgentTree(ctx context.Context) (filesvc.TreeResult, error) {
	deadline, _ := ctx.Deadline()
	f.budgets = append(f.budgets, time.Until(deadline))
	select {
	case <-time.After(600 * time.Millisecond):
		return f.FileManager.ListAgentTree(ctx)
	case <-ctx.Done():
		return filesvc.TreeResult{}, ctx.Err()
	}
}

func TestIndependentToolBudgets(t *testing.T) {
	for _, tc := range []struct {
		name         string
		runBudget    time.Duration
		status, code string
	}{
		{"慢模型后连续工具", 4 * time.Second, "completed", ""},
		{"第二个工具中耗尽总预算", 1800 * time.Millisecond, "failed", "RUN_TIMEOUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				steps := 0
				client := scriptedModel(func(ctx context.Context, req ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
					steps++
					if req.StreamIdleTimeout != 50*time.Millisecond || req.StreamKeepAliveMax != 150*time.Millisecond {
						t.Error("空闲预算丢失")
					}
					if steps == 1 {
						<-time.After(950 * time.Millisecond)
						return alwaysCall("list_files", 3)(ctx, req, emit)
					}
					return ChatResult{Content: "完成"}, nil
				})
				f := setup(t, client, Options{RunTimeout: tc.runBudget, StepTimeout: time.Second, ToolTimeout: 800 * time.Millisecond,
					StreamIdleTimeout: 50 * time.Millisecond, StreamKeepAliveMax: 150 * time.Millisecond})
				files := &timedListFiles{FileManager: f.files}
				f.files = files
				got := f.wait(t, f.start(t, "列目录"), tc.status)
				if got.ErrorCode != tc.code {
					t.Fatal(got)
				}
				if tc.code == "" {
					if steps != 2 || len(files.budgets) != 3 || len(f.hub.matching("agent.event")) != 9 {
						t.Fatal(got, files.budgets)
					}
					for _, budget := range files.budgets {
						if budget != 800*time.Millisecond {
							t.Fatal(files.budgets)
						}
					}
				} else if steps != 1 || len(files.budgets) != 2 || files.budgets[1] != 250*time.Millisecond || len(f.hub.matching("agent.event")) != 6 {
					t.Fatal(got, files.budgets)
				}
			})
		})
	}
}

func TestLateModelResultRejected(t *testing.T) {
	for _, mode := range []string{"迟到成功", "超期同时空闲", "非法工具"} {
		t.Run(mode, func(t *testing.T) {
			client := scriptedModel(func(ctx context.Context, req ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
				emit(StreamDelta{"content", "未确认"})
				result := ChatResult{Usage: Usage{1, 2, 3, 4}, FinishReason: "tool_calls",
					ToolCalls: []ToolCall{{ID: "call", Name: "write_file", Arguments: `{"path":"late.txt","expectedVersion":0,"content":"迟到"}`}}}
				if mode == "非法工具" {
					result.ToolCalls[0].ID = ""
					return result, nil
				}
				<-ctx.Done()
				if mode == "超期同时空闲" {
					return result, providerError("STREAM_IDLE_TIMEOUT")
				}
				return result, nil
			})
			f := setup(t, client, Options{StepTimeout: 50 * time.Millisecond, DeltaFlushInterval: time.Hour})
			got := f.wait(t, f.start(t, "写入"), "failed")
			code := "STEP_TIMEOUT"
			if mode == "非法工具" {
				code = "INVALID_STREAM"
			}
			d, err := f.SessionDetail(t.Context(), got.SessionID, 0, 10)
			if err != nil || got.ErrorCode != code || got.InputTokens+got.OutputTokens+got.CachedTokens+got.ReasoningTokens != 0 ||
				len(d.Events) != 1 || d.PendingChangeset != nil || len(f.hub.matching("agent.delta")) != 0 {
				t.Fatal(got, d, err)
			}
		})
	}
}
