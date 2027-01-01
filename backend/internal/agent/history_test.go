package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWireHistoryPolicy(t *testing.T) {
	req := ChatRequest{RunID: "now"}
	for i, raw := range []string{"dup", "dup", "bad.id", "tc_1", strings.Repeat("x", 65), "dup"} {
		m := ChatMessage{Role: "assistant", Step: i + 1, RunID: "past", Provider: "team", Model: "chat", Reasoning: "思考", ToolCalls: []ToolCall{{ID: raw}}}
		switch i {
		case 1:
			m.RunID = "now"
			m.Step = 1
		case 2:
			m.Provider = "other"
		case 3:
			m.Model = "other"
		}
		req.Messages = append(req.Messages, m, ChatMessage{Role: "tool", RunID: m.RunID, Step: m.Step, ToolCallID: raw})
	}
	req.Messages = append(req.Messages, ChatMessage{Role: "assistant", RunID: "now", Provider: "team", Model: "chat", Reasoning: "结束"})
	for _, mode := range []string{"none", "turn_tools", "history_all"} {
		c := OpenAICompatClient{provider: "team", model: "chat", reasoning: mode}
		out := c.encodeMessages(req)
		if !reflect.DeepEqual(out, c.encodeMessages(req)) {
			t.Fatal("编号不稳定")
		}
		for i, want := range []string{"dup", "tc_2", "tc_3", "tc_1", "tc_4", "tc_5"} {
			a, b := out[i*2], out[i*2+1]
			if a.ToolCalls[0].ID != want || b.ToolCallID != want {
				t.Fatal(i, a, b)
			}
			keep := mode == "history_all" && i != 2 && i != 3 || mode == "turn_tools" && i == 1
			if (a.Reasoning != nil) != keep {
				t.Fatal(mode, i, a)
			}
		}
		if (out[len(out)-1].Reasoning != nil) != (mode == "history_all") {
			t.Fatal(mode)
		}
	}
	if req.Messages[4].ToolCalls[0].ID != "bad.id" || req.Messages[4].Reasoning != "思考" {
		t.Fatal("篡改原文")
	}
}

const replyFrame = `data: {"choices":[{"delta":{"content":"完成"},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":1}}}

` + doneFrame

func TestLockedModelAndHistoricalReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	waiting, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	a := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch requests.Add(1) {
		case 1:
			close(waiting)
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			io.WriteString(w, strings.Replace(toolFrame, "abc", "bad.id", 1))
		case 2:
			io.WriteString(w, replyFrame)
		default:
			t.Error("旧客户端多余调用")
		}
	})
	b := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []wireMessage }
		if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
			t.Error(e)
			return
		}
		m := req.Messages
		if len(m) != 6 || m[2].Reasoning != nil || len(m[2].ToolCalls) != 1 || m[2].ToolCalls[0].ID != "tc_1" || m[3].ToolCallID != "tc_1" {
			t.Errorf("跨轮清洗异常 %+v", m)
		}
		io.WriteString(w, replyFrame)
	})
	b.provider, b.model, b.reasoning = "new", "model", "history_all"
	cat := singleModel(a)
	p := singleModel(b).defaultModel
	cat.profiles = append(cat.profiles, p)
	cat.clients[p.ID] = b
	f := setup(t, nil, Options{Resolver: cat})
	r := f.start(t, "第一轮")
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	updated, e := f.UpdateSessionModel(ctx, f.session.ID, "zhangsan", p.ID)
	close(release)
	if e != nil || updated.EffectiveOn != "next_run" || updated.Session.ActiveRunModel != a.model || updated.Session.ActiveRunProvider != a.provider || updated.Session.Model != b.model {
		t.Fatal(updated, e)
	}
	got := f.wait(t, r, "completed")
	if requests.Load() != 2 || got.Model != a.model || got.CredentialRef != "workspace:deepseek" || got.InputTokens != 19 || got.OutputTokens != 9 || got.CachedTokens != 7 || got.ReasoningTokens != 4 {
		t.Fatal(got)
	}
	next := f.wait(t, f.start(t, "继续"), "completed")
	if next.Model != b.model || next.CredentialRef != "workspace:new" {
		t.Fatal(next)
	}
	d, e := f.SessionDetail(ctx, f.session.ID, 0, 10)
	if e != nil || d.Session.Model != b.model || d.Events[1].Reasoning != "分析" || d.Events[2].ToolCallID != "bad.id" || d.Events[3].ToolCallID != "bad.id" {
		t.Fatal(d, e)
	}
}

func TestUsageRetainedAfterFailureAndCancellation(t *testing.T) {
	for _, abort := range []bool{true, false} {
		var count atomic.Int32
		waiting := make(chan struct{})
		c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
			if count.Add(1) == 1 {
				io.WriteString(w, toolFrame)
				return
			}
			if abort {
				_, _ = io.Copy(io.Discard, r.Body)
				close(waiting)
				select {
				case <-r.Context().Done():
				case <-time.After(4 * time.Second):
				}
				return
			}
			w.WriteHeader(http.StatusPaymentRequired)
		})
		f := setup(t, c, Options{})
		run := f.start(t, "统计")
		status, code := "failed", "QUOTA_EXHAUSTED"
		if abort {
			select {
			case <-waiting:
			case <-time.After(4 * time.Second):
				t.Fatal("第二步未开始")
			}
			if _, err := f.CancelRun(t.Context(), run.ID, "zhangsan"); err != nil {
				t.Fatal(err)
			}
			status, code = "canceled", "CANCELED"
		}
		got := f.wait(t, run, status)
		if got.ErrorCode != code || count.Load() != 2 || got.InputTokens != 12 || got.OutputTokens != 5 || got.CachedTokens != 4 || got.ReasoningTokens != 3 {
			t.Fatal(got)
		}
		d, e := f.SessionDetail(t.Context(), f.session.ID, 0, 10)
		if e != nil || len(d.Runs) != 1 || d.Runs[0] != got || len(d.Events) != 4 {
			t.Fatal(d, e)
		}
	}
}

func TestEmptyReasoningOmittedFromWire(t *testing.T) {
	req := ChatRequest{RunID: "current", Messages: []ChatMessage{{
		Role: "assistant", RunID: "current", Provider: "deepseek", Model: "deepseek-chat",
		ToolCalls: []ToolCall{{ID: "list", Name: "list_files", Arguments: "{}"}},
	}}}
	for _, mode := range []string{"none", "turn_tools", "history_all"} {
		c := OpenAICompatClient{provider: "deepseek", model: "deepseek-chat", reasoning: mode}
		raw, err := json.Marshal(c.encodeMessages(req))
		if err != nil || strings.Contains(string(raw), `"reasoning_content"`) {
			t.Fatal(mode, string(raw), err)
		}
	}
}

func TestBudgetReasoningReplay(t *testing.T) {
	for _, mode := range []string{"none", "turn_tools", "history_all"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			c := localClient(t, func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Messages []wireMessage
					Tools    []json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				m := req.Messages
				if len(m) < 2 || m[0].Role != "system" || m[0].Content != systemPrompt {
					t.Error("提示词漂移")
					return
				}
				for _, msg := range m[1:] {
					if msg.Role == "system" {
						t.Error("模型请求中出现多条系统消息")
					}
				}
				switch calls.Add(1) {
				case 1:
					io.WriteString(w, toolFrame)
				case 2:
					if len(m) != 5 || req.Tools != nil || m[3].Role != "tool" || m[4].Role != "user" || m[4].Content != budgetReminder ||
						(m[2].Reasoning != nil) != (mode != "none") {
						t.Error("收尾编码错误", mode)
					}
					io.WriteString(w, strings.Replace(replyFrame, `"content":"完成"`, `"content":"完成","reasoning_content":"汇总"`, 1))
				case 3:
					if len(m) != 6 || len(req.Tools) != 7 || m[4].Content != "完成" || m[5].Role != "user" ||
						(m[2].Reasoning != nil) != (mode == "history_all") || (m[4].Reasoning != nil) != (mode == "history_all") {
						t.Error("收尾续轮回放错误", mode)
					}
					io.WriteString(w, replyFrame)
				default:
					t.Error("重复请求")
				}
			})
			c.reasoning = mode
			f := setup(t, c, Options{MaxSteps: 2})
			f.wait(t, f.start(t, "列目录"), "completed")
			f.wait(t, f.start(t, "继续"), "completed")
			if calls.Load() != 3 {
				t.Fatal(calls.Load())
			}
		})
	}
}
