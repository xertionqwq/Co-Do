package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/agent"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(d time.Time) error { r.deadline = d; return nil }

func TestCompactSessionHTTP(t *testing.T) {
	for _, missing := range []bool{false, true} {
		ctx := t.Context()
		opts := agent.Options{StepTimeout: 65 * time.Second, RequireConfigured: missing}
		handler, svc, store, _ := setupAgentTestHandler(t, opts)
		a, err := svc.CreateSession(ctx, agent.CreateSessionInput{Operator: "lisi", ChannelID: "general"})
		if err != nil {
			t.Fatal(err)
		}
		path := "/api/agent/sessions/" + a.ID + "/compact"
		post := func(raw string, want int, code string) agent.CompactSessionResult {
			t.Helper()
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(raw))
			w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			start := time.Now()
			handler.ServeHTTP(w, r)
			if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(w.Code, w.Body.String())
			}
			var result agent.CompactSessionResult
			if want == 200 {
				if w.deadline.Before(start.Add(opts.StepTimeout+15*time.Second)) || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Session.ID != a.ID || result.Message == "" {
					t.Fatal(w.deadline, w.Body.String())
				}
				if !result.Compacted && (strings.Contains(w.Body.String(), `"run":`) || strings.Contains(w.Body.String(), `"event":`)) {
					t.Fatal(w.Body.String())
				}
			} else {
				var resp struct {
					Error struct{ Code, Message string }
				}
				if json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Error.Code != code || resp.Error.Message == "" {
					t.Fatal(w.Body.String())
				}
			}
			return result
		}
		post(`{}`, 400, "INVALID_OPERATOR")
		post(`{"operator":"zhangsan"}`, 403, "NOT_SESSION_CONTROLLER")
		post(`{"operator":"lisi","focus":"`+strings.Repeat("字", 501)+`"}`, 400, "INVALID_FOCUS")
		post(`{"operator":"lisi","focus":"`+string([]byte{0xff})+`"}`, 400, "INVALID_REQUEST")
		post(`{"operator":"lisi","focus":"\uD800"}`, 400, "INVALID_REQUEST")
		body := `{"operator":"lisi","focus":"` + strings.Repeat("🙂", 500) + `"}`
		if post(body, 200, "").Compacted {
			t.Fatal("空压创建了运行")
		}
		_, r, _, err := store.StartAgentRun(ctx, storage.StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Prompt: "前情"})
		if err != nil {
			t.Fatal(err)
		}
		post(body, 409, "AGENT_RUN_IN_PROGRESS")
		if _, err = store.AppendAssistantStep(ctx, storage.AppendAgentEventInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Step: 1, Content: "第一轮结论"}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err = store.FinishAgentRun(ctx, storage.FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "completed"}); err != nil {
			t.Fatal(err)
		}
		if missing {
			post(body, 503, "AGENT_NOT_CONFIGURED")
			if d, e := svc.SessionDetail(ctx, a.ID, 0, 10); e != nil || len(d.Runs) != 1 || len(d.Events) != 2 {
				t.Fatal(d, e)
			}
			continue
		}
		got := post(body, 200, "")
		if !got.Compacted || got.Session.Status != "idle" || got.Event == nil || got.Run == nil || got.Run.MaxSteps != 0 || got.Run.StepCount != 0 || got.Event.Kind != "compaction_summary" || !strings.Contains(got.Event.Content, "<identifiers>") {
			t.Fatal(got)
		}
		if post(body, 200, "").Compacted {
			t.Fatal("重复压缩")
		}
		msgs, _, err := store.ListMessages(ctx, "default", "general", nil, 10)
		if err != nil || len(msgs) != 1 {
			t.Fatal(msgs, err)
		}
	}
}

func TestCompactionServiceErrorHTTP(t *testing.T) {
	for code, status := range map[string]int{"INTERNAL_ERROR": 500, "RATE_LIMITED": 429, "AUTH_FAILED": 503, "QUOTA_EXHAUSTED": 503, "INVALID_STREAM": 502, "CANCELED": 409, "RUN_TIMEOUT": 504, "STEP_TIMEOUT": 504, "STREAM_IDLE_TIMEOUT": 504, "CONTEXT_TOO_LONG": 413, "SERVICE_SHUTDOWN": 503} {
		w := httptest.NewRecorder()
		writeAgentServiceError(w, &agent.ProviderError{Code: code, Message: "上游原文"})
		if w.Code != status || strings.Contains(w.Body.String(), "上游原文") || !strings.Contains(w.Body.String(), code) {
			t.Fatal(code, w.Code, w.Body.String())
		}
	}
}
