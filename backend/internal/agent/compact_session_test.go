package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func TestCompactSessionValidationAndReplay(t *testing.T) {
	ctx := t.Context()
	calls := 0
	model := scriptedModel(func(_ context.Context, r ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
		calls++
		switch calls {
		case 1:
			return ChatResult{Content: "第一轮回复"}, nil
		case 2:
			if r.Purpose != "compaction" || len(r.Tools) > 0 || !strings.Contains(r.Messages[len(r.Messages)-1].Content, "保留契约") {
				t.Error("缺失摘要重点")
			}
			emit(StreamDelta{Channel: "content", Delta: "禁止广播"})
			return ChatResult{Content: testSummary, Usage: Usage{7, 8, 2, 3}}, nil
		case 3:
			if len(r.Messages) != 4 || r.Messages[0].Content != systemPrompt || !strings.Contains(r.Messages[1].Content, testSummary) || !strings.Contains(r.Messages[3].Content, `speaker_changed_from="张三"`) {
				t.Error("换人后未回放摘要")
			}
			return ChatResult{Content: "接管后回复"}, nil
		default:
			t.Error("多余调用")
			return ChatResult{}, errStream
		}
	})
	f := setup(t, model, Options{})
	in := CompactSessionInput{SessionID: f.session.ID, Operator: "zhangsan", Focus: "保留契约"}
	for _, tc := range []struct {
		op, focus string
		err       error
	}{
		{" ", "", ErrInvalidOperator}, {"unknown", "", ErrInvalidOperator}, {"lisi", "", ErrNotSessionController}, {"zhangsan", string([]byte{255}), ErrInvalidFocus}, {"zhangsan", strings.Repeat("🙂", 501), ErrInvalidFocus},
	} {
		if _, err := f.CompactSession(ctx, CompactSessionInput{SessionID: in.SessionID, Operator: tc.op, Focus: tc.focus}); !errors.Is(err, tc.err) {
			t.Fatal(err)
		}
	}
	checkEmpty := func() {
		t.Helper()
		n := len(f.hub.snapshot())
		out, err := f.CompactSession(ctx, in)
		if err != nil || out.Compacted || out.Run != nil || out.Event != nil || out.Session.ID != in.SessionID || out.Message == "" || len(f.hub.snapshot()) != n {
			t.Fatal(out, err)
		}
	}
	checkEmpty()
	f.wait(t, f.start(t, "第一轮"), "completed")
	// 普通运行的群聊通知在 finished 之后广播，等完整收尾后再检查压缩独立的广播顺序。
	f.wg.Wait()
	before := len(f.hub.snapshot())
	out, err := f.CompactSession(ctx, in)
	if err != nil || !out.Compacted || out.Event == nil || out.Run == nil || out.Session.Status != "idle" || out.Run.MaxSteps != 0 || out.Run.StepCount != 0 || out.Run.InputTokens != 7 || out.Run.OutputTokens != 8 || out.Run.CachedTokens != 2 || out.Run.ReasoningTokens != 3 || out.Run.CredentialRef != "workspace:test" {
		t.Fatal(out, err)
	}
	f.wait(t, *out.Run, "completed")
	frames := f.hub.snapshot()[before:]
	if len(frames) != 3 || frames[0].kind != "agent.run.started" || frames[1].kind != "agent.event" || frames[2].kind != "agent.run.finished" || frames[1].data["event"] != *out.Event {
		t.Fatal(frames)
	}
	d, err := f.SessionDetail(ctx, in.SessionID, 0, 10)
	var m compactionMeta
	if err != nil || len(d.Events) != 3 || len(d.Runs) != 2 || d.Events[2] != *out.Event || !decodeArgs(out.Event.ToolArgsJSON, &m) || m.Focus != in.Focus || m.Trigger != "manual" || m.CompactedEvents != 2 || m.CutoffEventID != d.Events[1].ID {
		t.Fatal(d, err)
	}
	checkEmpty()
	if _, err = f.DirectHandoff(ctx, DirectHandoffInput{SessionID: in.SessionID, Operator: "zhangsan", Mode: "transfer", TargetMemberID: "lisi"}); err != nil {
		t.Fatal(err)
	}
	r, _, err := f.StartRun(ctx, StartRunInput{SessionID: in.SessionID, Operator: "lisi", Prompt: "续跑"})
	if err != nil {
		t.Fatal(err)
	}
	f.wait(t, r, "completed")
	if calls != 3 {
		t.Fatal(calls)
	}
}

func TestCompactSessionInterruption(t *testing.T) {
	for _, mode := range []string{"client", "cancel", "close", "timeout", "failure", "tool"} {
		t.Run(mode, func(t *testing.T) {
			entered := make(chan string, 1)
			model := scriptedModel(func(ctx context.Context, r ChatRequest, _ func(StreamDelta)) (ChatResult, error) {
				if r.Purpose == "" {
					return ChatResult{Content: "前情"}, nil
				}
				entered <- r.RunID
				switch mode {
				case "failure":
					return ChatResult{}, &ProviderError{Code: "AUTH_FAILED", Message: testSecret}
				case "tool":
					return ChatResult{Content: testSummary, ToolCalls: []ToolCall{writeCall("a", "b", 0)}}, nil
				}
				<-ctx.Done()
				return ChatResult{Content: testSummary, Usage: Usage{InputTokens: 9}}, nil
			})
			opts := Options{}
			if mode == "timeout" {
				opts.StepTimeout = 70 * time.Millisecond
			}
			f := setup(t, model, opts)
			f.wait(t, f.start(t, "任务"), "completed")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			in := CompactSessionInput{SessionID: f.session.ID, Operator: "zhangsan"}
			done := make(chan error, 1)
			go func() { _, err := f.CompactSession(ctx, in); done <- err }()
			var id string
			select {
			case id = <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("没有启动压缩")
			}
			bounded, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			code, status := "CANCELED", "canceled"
			switch mode {
			case "failure":
				code, status = "AUTH_FAILED", "failed"
			case "tool":
				code, status = "INVALID_STREAM", "failed"
			case "timeout":
				code, status = "STEP_TIMEOUT", "failed"
			default:
				if _, err := f.CompactSession(bounded, in); !errors.Is(err, ErrRunInProgress) {
					t.Fatal(err)
				}
				if _, _, err := f.StartRun(bounded, StartRunInput{SessionID: in.SessionID, Operator: in.Operator, Prompt: "冲突"}); !errors.Is(err, ErrRunInProgress) {
					t.Fatal(err)
				}
				switch mode {
				case "cancel":
					if _, err := f.CancelRun(bounded, id, "zhangsan"); err != nil {
						t.Fatal(err)
					}
				case "client":
					cancel()
				case "close":
					closeService(t, f.Service)
					code = "SERVICE_SHUTDOWN"
					if _, err := f.CompactSession(bounded, CompactSessionInput{}); !errors.Is(err, ErrServiceClosing) {
						t.Fatal(err)
					}
				}
			}
			select {
			case err := <-done:
				if errorCode(err) != code || strings.Contains(err.Error(), testSecret) {
					t.Fatal(err)
				}
			case <-bounded.Done():
				t.Fatal("取消未回收")
			}
			d, err := f.SessionDetail(t.Context(), in.SessionID, 0, 20)
			if err != nil || d.Session.Status != "idle" || len(d.Events) != 2 || len(d.Runs) != 2 || d.Runs[1].ID != id || d.Runs[1].Status != status || d.Runs[1].ErrorCode != code || d.Runs[1].StepCount != 0 || len(f.hub.matching("message.created")) != 1 || d.PendingChangeset != nil {
				t.Fatal(d, err)
			}
		})
	}
}

// 在模型解析和启动复核之间模拟另一事务完成新轮，验证第二次必须重读历史。
func TestCompactSessionSnapshotRetry(t *testing.T) {
	for _, twice := range []bool{false, true} {
		ctx := t.Context()
		calls := 0
		model := scriptedModel(func(_ context.Context, r ChatRequest, _ func(StreamDelta)) (ChatResult, error) {
			if r.Purpose == "" {
				return ChatResult{Content: "原始内容"}, nil
			}
			calls++
			if len(r.Messages) != 6 || r.Messages[4].Content != "更新内容" {
				t.Error("未重读历史")
			}
			return ChatResult{Content: testSummary}, nil
		})
		f := setup(t, model, Options{})
		f.wait(t, f.start(t, "原任务"), "completed")
		in := CompactSessionInput{SessionID: f.session.ID, Operator: "zhangsan"}
		n := 0
		f.resolver = changingResolver{ModelResolver: f.resolver, before: func() {
			n++
			if n > 1 && !twice {
				return
			}
			_, r, _, err := f.store.StartAgentRun(ctx, storage.StartAgentRunInput{WorkspaceID: DefaultWorkspaceID, SessionID: in.SessionID, Operator: in.Operator, Prompt: "新任务"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.store.AppendAssistantStep(ctx, storage.AppendAgentEventInput{WorkspaceID: DefaultWorkspaceID, SessionID: in.SessionID, RunID: r.ID, Step: 1, Content: "更新内容"}, nil); err != nil {
				t.Fatal(err)
			}
			if _, err = f.store.FinishAgentRun(ctx, storage.FinishAgentRunInput{WorkspaceID: DefaultWorkspaceID, SessionID: in.SessionID, RunID: r.ID, Status: "failed"}); err != nil {
				t.Fatal(err)
			}
		}}
		out, err := f.CompactSession(ctx, in)
		if n != 2 || twice && (!errors.Is(err, ErrSnapshotChanged) || calls != 0) || !twice && (err != nil || !out.Compacted || calls != 1) {
			t.Fatal(out, err, calls, n)
		}
	}
}

func TestAutomaticAnchorCommitAndBroadcast(t *testing.T) {
	var count int
	client := scriptedModel(func(_ context.Context, r ChatRequest, emit func(StreamDelta)) (ChatResult, error) {
		count++
		switch count {
		case 1:
			return ChatResult{Content: strings.Repeat("x", 15000)}, nil
		case 2:
			if r.Purpose != "compaction" {
				t.Error("未进入 L2")
			}
			emit(StreamDelta{Channel: "content", Delta: "摘要"})
			return ChatResult{Content: testSummary, Usage: Usage{11, 5, 2, 3}}, nil
		default:
			return ChatResult{Content: "收到", Usage: Usage{10, 2, 0, 0}}, nil
		}
	})
	c := singleModel(client)
	c.profiles[0].ContextWindow = 12000
	f := setup(t, client, Options{Resolver: c})
	f.wait(t, f.start(t, "原任务"), "completed")
	r := f.wait(t, f.start(t, "续跑"), "completed")
	d, err := f.SessionDetail(t.Context(), r.SessionID, 0, 20)
	if err != nil || count != 3 || r.StepCount != 1 || r.InputTokens != 21 || r.OutputTokens != 7 || len(d.Events) != 5 || len(f.hub.matching("agent.delta")) != 0 {
		t.Fatal(r, count, err, len(d.Events))
	}
	e := d.Events[3]
	if e.Kind != "compaction_summary" || e.Step != 0 || e.Role != "system" || e.ActorID != "agent" || e.RunID != r.ID || e != f.hub.matching("agent.event")[3]["event"] {
		t.Fatal(e)
	}
}
