package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

const testSummary = "目标与结论。草稿为历史快照。<identifiers>README.md</identifiers>"

type summarySink struct {
	EventSink
	anchors []storage.AgentEventRecord
	fail    bool
	flushes int
}

func (s *summarySink) RecordCompaction(_ context.Context, body, meta string) (storage.AgentEventRecord, error) {
	if s.fail {
		return storage.AgentEventRecord{}, errors.New("写入失败")
	}
	e := storage.AgentEventRecord{ID: 100 + int64(len(s.anchors)), Kind: "compaction_summary", Role: "system", ActorID: "agent", RunID: "now", Content: body, ToolArgsJSON: meta}
	s.anchors = append(s.anchors, e)
	return e, nil
}

func (s *summarySink) FinishStepDelta(_ int, _ bool) { s.flushes++ }
func (*summarySink) RecordAssistantStep(context.Context, int, string, string, []ToolCall) ([]storage.AgentEventRecord, error) {
	return nil, nil
}

type frozenTools struct {
	ToolGateway
	freezes int
	visible visibleEventIDs
}

func (*frozenTools) Specs() []ToolSpec { return fileTools() }
func (g *frozenTools) forStep(ids visibleEventIDs) stepInvoker {
	g.freezes++
	g.visible = ids
	return nil
}

func summaryExecution(model scriptedModel, n int) (*execution, *summarySink, *frozenTools) {
	sink, g := &summarySink{}, &frozenTools{}
	x := &execution{RunSpec: RunSpec{Model: AgentModelProfile{ContextWindow: 12000}, RunID: "now", Tools: g, Client: model, MaxSteps: 4, StepTimeout: time.Second}, sink: sink, tokenScale: 1}
	b := x.budget(ChatMessage{Role: "system", Content: systemPrompt}, fileTools())
	var log eventLog
	for i := range n {
		id := string(rune('a' + i))
		log.user(id, "a", "任务"+id)
		log.answer(id, 1, strings.Repeat(id, b.available*32/10))
	}
	log.user("now", "b", "继续")
	x.History = log
	return x, sink, g
}

func TestAutoCompactionSingleFreezeUsageAndScale(t *testing.T) {
	calls := 0
	client := scriptedModel(func(_ context.Context, r ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
		calls++
		if r.Messages[0].Content != systemPrompt {
			t.Fatal("静态前缀漂移")
		}
		if calls == 1 {
			if r.Purpose != "compaction" || len(r.Tools) != 0 || !strings.Contains(r.Messages[1].Content, "任务a") {
				t.Fatal(r.Purpose)
			}
			emit(StreamDelta{Channel: "content", Delta: "不推流"})
			return ChatResult{Content: testSummary, Usage: Usage{90000, 2, 1, 0}}, nil
		}
		if len(r.Tools) == 0 || r.Purpose != "" || len(r.Messages) != 4 || !strings.Contains(r.Messages[1].Content, testSummary) || unwrapUserInput(r.Messages[3].Content) != "继续" {
			t.Fatal(r.Purpose, len(r.Messages))
		}
		return ChatResult{Content: "完成", Usage: Usage{1, 3, 0, 1}}, nil
	})
	x, s, g := summaryExecution(client, 1)
	if !x.next(t.Context()) || calls != 2 || x.outcome.StepCount != 1 || x.outcome.ErrorCode != "" || x.outcome.Usage != (Usage{90001, 5, 1, 1}) ||
		len(s.anchors) != 1 || s.flushes != 1 || g.freezes != 1 || x.tokenScale != .85 {
		t.Fatal(x.outcome, calls, g.freezes, s.flushes)
	}
	if x.rawEstAtLastReq != x.budget(ChatMessage{Role: "system", Content: systemPrompt}, fileTools()).rawFixed+x.messageTokens(x.replayHistory().messages(false)[1:]...) {
		t.Fatal("原始估算被校准污染")
	}
}

func TestAutoCompactionPrefixAndAttemptLimit(t *testing.T) {
	calls := 0
	client := scriptedModel(func(_ context.Context, r ChatRequest, _ func(StreamDelta)) (ChatResult, error) {
		calls++
		if r.Purpose != "compaction" || len(r.Tools) != 0 {
			t.Fatal(r.Purpose)
		}
		if calls == 1 && (len(r.Messages) != 4 || r.Messages[1].RunID != "a") ||
			calls == 2 && (len(r.Messages) != 6 || !strings.Contains(r.Messages[1].Content, testSummary) || r.Messages[3].RunID != "b") {
			t.Fatal(calls, len(r.Messages))
		}
		return ChatResult{Content: testSummary, Usage: Usage{InputTokens: 123}}, nil
	})
	x, s, g := summaryExecution(client, 3)
	for range 3 {
		if _, err := x.request(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 || len(s.anchors) != 2 || x.tokenScale != 1 || x.outcome.Usage.InputTokens != 246 || x.outcome.StepCount != 0 || g.freezes != 0 || s.flushes != 0 {
		t.Fatal(calls, x.outcome)
	}
	for i, e := range s.anchors {
		var m compactionMeta
		if !decodeArgs(e.ToolArgsJSON, &m) || m.CutoffEventID != int64((i+1)*2) || m.CompactedEvents != 2 || m.Trigger != "auto" {
			t.Fatal(m)
		}
	}
}

func TestAutoCompactionFailureMatrix(t *testing.T) {
	for _, code := range []string{"STEP_TIMEOUT", "STREAM_IDLE_TIMEOUT", "INVALID_STREAM", "OUTPUT_TRUNCATED", "CONTENT_FILTERED", "CONTEXT_TOO_LONG", "空白", "过长", "格式", "工具", "无收益", "自身超时", "AUTH_FAILED", "QUOTA_EXHAUSTED", "RATE_LIMITED", "INTERNAL_ERROR", "CANCELED", "RUN_TIMEOUT"} {
		t.Run(code, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			model := scriptedModel(func(step context.Context, r ChatRequest, _ func(StreamDelta)) (ChatResult, error) {
				calls++
				if r.Purpose != "compaction" {
					t.Fatal("意外推理")
				}
				res := ChatResult{Content: testSummary, Usage: Usage{InputTokens: 10}}
				switch code {
				case "空白":
					res.Content = " "
				case "过长":
					res.Content += strings.Repeat("x", 4001)
				case "格式":
					res.Content = "没有标识符"
				case "工具":
					res.ToolCalls = []ToolCall{writeCall("a", "危险", 0)}
				case "无收益":
					res.Content += strings.Repeat("大", 3800)
				case "自身超时", "RUN_TIMEOUT":
					<-step.Done()
				case "CANCELED":
					cancel()
				case "INTERNAL_ERROR":
				default:
					return res, providerError(code)
				}
				return res, nil
			})
			x, s, g := summaryExecution(model, 2)
			if code == "自身超时" {
				x.StepTimeout = time.Millisecond
			}
			if code == "RUN_TIMEOUT" {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, 30*time.Millisecond)
				defer stop()
			}
			s.fail = code == "INTERNAL_ERROR"
			switch code {
			case "AUTH_FAILED", "QUOTA_EXHAUSTED", "RATE_LIMITED", "INTERNAL_ERROR", "CANCELED", "RUN_TIMEOUT":
				if !x.next(ctx) || x.outcome.ErrorCode != code || calls != 1 || x.outcome.StepCount != 0 {
					t.Fatal(x.outcome, calls)
				}
			default:
				for range 3 {
					req, err := x.request(ctx)
					if err != nil || len(req.Messages) != 4 || req.Messages[1].RunID != "b" {
						t.Fatal(err, len(req.Messages))
					}
				}
				if calls != 2 || x.outcome.Usage.InputTokens != 20 {
					t.Fatal(calls, x.outcome)
				}
			}
			if g.freezes != 0 || s.flushes != 0 || len(s.anchors) != 0 || x.tokenScale != 1 {
				t.Fatal("失败仍冻结证据、推流或落锚点")
			}
		})
	}
}

func TestSummaryHotZoneAndMock(t *testing.T) {
	var l eventLog
	l.user("now", "a", "写笔记")
	end := l.tool("now", 1, readCall("README.md"), strings.Repeat("资料", 400), true)
	l.tool("now", 2, readCall("hot"), "热区", true)
	l.tool("now", 3, readCall("hot"), "热区", true)
	x := execution{RunSpec: RunSpec{History: l, RunID: "now", Model: AgentModelProfile{Model: "mock-co-do"}, Client: NewMockClient(), StepTimeout: time.Second}}
	p := x.planSummary(x.replayHistory(), "auto", "")
	if p.meta.CutoffEventID != end || p.meta.CompactedEvents != 4 || len(p.request.Messages) != 5 {
		t.Fatal(p.meta)
	}
	a, err := x.summarize(t.Context(), p)
	b, err2 := x.summarize(t.Context(), p)
	if err != nil || err2 != nil || a != b || !strings.Contains(a, "README.md") || !strings.Contains(a, "写笔记") || strings.Contains(a, "热区") {
		t.Fatal(a, err, err2)
	}
	encoded, _ := json.Marshal(p.request)
	if strings.Contains(string(encoded), "Purpose") {
		t.Fatal("内部用途被序列化")
	}
	m := append([]ChatMessage{{Role: "user", Content: "真实用户"}}, summaryPair(a)...)
	if got, _ := mockTurn(ChatRequest{Messages: m}); got != "真实用户" {
		t.Fatal(got)
	}
}
