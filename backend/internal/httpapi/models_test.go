package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/xertionqwq/co-do/backend/internal/agent"
	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/storage"
	"github.com/xertionqwq/co-do/backend/internal/testserver"
)

type waitingRunner struct{ entered chan struct{} }

func (r waitingRunner) Run(ctx context.Context, s agent.RunSpec, sink agent.EventSink) agent.RunOutcome {
	close(r.entered)
	<-ctx.Done()
	return agent.RunOutcome{Usage: agent.Usage{InputTokens: 8, OutputTokens: 4, CachedTokens: 3, ReasoningTokens: 2}}
}

func TestModelDirectorySwitchAndWS(t *testing.T) {
	a := config.AgentModelProfile{ID: "team:a", Provider: "team", Model: "a", Label: "甲", Protocol: "openai-compat", ReasoningMode: "none", CredentialRef: "workspace:team", Configured: true, IsDefault: true}
	b := a
	b.ID, b.Model, b.Label, b.IsDefault, b.IncludeUsage, b.ReasoningMode, b.ContextWindow = "team:b", "b", "乙", false, true, "history_all", 4096
	missing := b
	missing.ID, missing.Model, missing.CredentialRef, missing.Configured = "team:c", "c", "workspace:none", false
	cfg := config.Config{AgentProviderMode: "auto", Models: []config.AgentModelProfile{a, b, missing}}
	sec := config.Secrets{APIKeys: map[string]string{"workspace:team": "secret-value"}, BaseURLs: map[string]string{a.ID: "https://hidden.example", b.ID: "https://hidden.example"}}
	resolver, e := agent.NewModelResolver(cfg, sec)
	if e != nil {
		t.Fatal(e)
	}
	cfg.Models[0].Model = "修改输入"
	copyOfModels, _ := resolver.ListModels()
	copyOfModels[0].Label = "修改返回值"
	entered := make(chan struct{})
	handler, svc, _, _ := setupAgentTestHandler(t, agent.Options{Resolver: resolver, Runner: waitingRunner{entered}})
	rec := doJSONReq(t, handler, http.MethodGet, "/api/agent/models", nil)
	var directory struct {
		Models         []config.AgentModelProfile
		DefaultModelID string `json:"defaultModelId"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &directory) != nil || directory.DefaultModelID != a.ID || !reflect.DeepEqual(directory.Models, []config.AgentModelProfile{a, b, missing}) {
		t.Fatal(rec.Body)
	}
	for _, bad := range []string{"secret-value", "hidden.example", "apiKeyEnv", "baseURL", "API_KEY"} {
		if strings.Contains(rec.Body.String(), bad) {
			t.Fatal("目录泄露内部配置")
		}
	}
	var fields map[string]any
	if json.Unmarshal(rec.Body.Bytes(), &fields) != nil || len(fields) != 2 {
		t.Fatal(rec.Body)
	}
	models := fields["models"].([]any)
	if len(models[0].(map[string]any)) != 10 || len(models[1].(map[string]any)) != 11 {
		t.Fatal(rec.Body)
	}
	session, e := svc.CreateSession(t.Context(), agent.CreateSessionInput{Operator: "lisi"})
	if e != nil || session.Model != "a" {
		t.Fatal(session, e)
	}
	path := "/api/agent/sessions/" + session.ID
	srv := testserver.New(t, handler)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	conn, _, e := websocket.Dial(ctx, "ws"+srv.URL[4:]+"/api/ws?memberId=wangwu", &websocket.DialOptions{HTTPClient: srv.Client(), HTTPHeader: http.Header{"Origin": []string{"http://localhost:5173"}}})
	if e != nil {
		t.Fatal(e)
	}
	defer conn.CloseNow()
	waitEventType(t, conn, "connected")
	revision := session.Revision
	patch := func(operator, id string, status int, want string) {
		t.Helper()
		rec := doJSONReq(t, handler, http.MethodPatch, path+"/model", map[string]string{"operator": operator, "modelId": id})
		if rec.Code != status {
			t.Fatal(operator, id, rec.Code, rec.Body)
		}
		if status != 200 {
			var failure struct{ Error struct{ Code string } }
			if json.Unmarshal(rec.Body.Bytes(), &failure) != nil || failure.Error.Code != want {
				t.Fatal(rec.Body)
			}
			return
		}
		revision++
		var response map[string]any
		if json.Unmarshal(rec.Body.Bytes(), &response) != nil || len(response) != 2 || response["effectiveOn"] != want {
			t.Fatal(rec.Body)
		}
		s := response["session"].(map[string]any)
		if s["revision"] != float64(revision) || s["provider"] != "team" || s["model"] != id[5:] {
			t.Fatal(s)
		}
		if want == "next_run" {
			if s["activeRunModel"] != "a" || s["activeRunProvider"] != "team" {
				t.Fatal(s)
			}
		} else if s["activeRunModel"] != nil || s["activeRunProvider"] != nil {
			t.Fatal(s)
		}
		event := waitEventType(t, conn, "agent.session.updated")
		response["sessionId"] = session.ID
		if !reflect.DeepEqual(response, event.Payload) {
			t.Fatal(event.Payload, response)
		}
	}
	invalid := func() {
		patch("", b.ID, 400, "INVALID_OPERATOR")
		patch("ghost", b.ID, 400, "INVALID_OPERATOR")
		patch("wangwu", b.ID, 403, "FORBIDDEN_MODEL_CHANGE")
	}
	invalid()
	patch("lisi", "no", 400, "INVALID_MODEL")
	patch("lisi", missing.ID, 503, "AGENT_NOT_CONFIGURED")
	validPath := path
	path = "/api/agent/sessions/missing"
	patch("lisi", b.ID, 404, "AGENT_SESSION_NOT_FOUND")
	path = validPath
	patch("lisi", b.ID, 200, "immediate")
	patch("zhangsan", a.ID, 200, "immediate")
	run, _, e := svc.StartRun(ctx, agent.StartRunInput{SessionID: session.ID, Operator: "lisi", Prompt: "切换"})
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	revision++
	invalid()
	patch("zhangsan", b.ID, 200, "next_run")
	patch("lisi", a.ID, 200, "next_run")
	patch("lisi", b.ID, 200, "next_run")
	_, e = svc.DirectHandoff(ctx, agent.DirectHandoffInput{SessionID: session.ID, Operator: "lisi", Mode: "transfer", TargetMemberID: "wangwu"})
	if e != nil {
		t.Fatal(e)
	}
	invalid()
	patch("lisi", a.ID, 409, "HANDOFF_ALREADY_SCHEDULED")
	patch("zhangsan", a.ID, 409, "HANDOFF_ALREADY_SCHEDULED")
	if _, e = svc.CancelRun(ctx, run.ID, "lisi"); e != nil {
		t.Fatal(e)
	}
	payload := waitEventType(t, conn, "agent.run.finished").Payload.(map[string]any)
	r := payload["run"].(map[string]any)
	for field, want := range map[string]any{"model": "a", "credentialRef": a.CredentialRef, "errorCode": "CANCELED", "inputTokens": float64(8), "outputTokens": float64(4), "cachedTokens": float64(3), "reasoningTokens": float64(2)} {
		if r[field] != want {
			t.Fatal(field, r)
		}
	}
	s := payload["session"].(map[string]any)
	if len(payload) != 3 || s["model"] != "b" || s["controllerId"] != "wangwu" || s["activeRunModel"] != nil || s["revision"] != float64(revision+2) {
		t.Fatal(s)
	}
}

func TestUnconfiguredDeepSeekSession(t *testing.T) {
	p := config.AgentModelProfile{Provider: "deepseek", Model: "chat", ID: "deepseek:chat", Protocol: "openai-compat", IsDefault: true, CredentialRef: "workspace:deepseek"}
	resolver, e := agent.NewModelResolver(config.Config{AgentProviderMode: "deepseek", Models: []config.AgentModelProfile{p}}, config.Secrets{})
	if e != nil {
		t.Fatal(e)
	}
	handler, svc, _, _ := setupAgentTestHandler(t, agent.Options{Resolver: resolver})
	rec := doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions", map[string]string{"operator": "lisi"})
	var body struct{ Session storage.AgentSessionRecord }
	if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Session.Model != p.Model || body.Session.Provider != "deepseek" {
		t.Fatal(rec.Body)
	}
	rec = doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions/"+body.Session.ID+"/runs", map[string]string{"operator": "lisi", "prompt": "测试"})
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "AGENT_NOT_CONFIGURED") || strings.Contains(rec.Body.String(), "API_KEY") {
		t.Fatal(rec.Body)
	}
	d, e := svc.SessionDetail(t.Context(), body.Session.ID, 0, 10)
	if e != nil || len(d.Runs)+len(d.Events) != 0 {
		t.Fatal(d, e)
	}
}

func TestModelPatchTrimsIdentifiers(t *testing.T) {
	handler, svc, _, _ := setupAgentTestHandler(t, agent.Options{})
	session, e := svc.CreateSession(t.Context(), agent.CreateSessionInput{Operator: "lisi"})
	if e != nil {
		t.Fatal(e)
	}
	body := map[string]string{"operator": " lisi ", "modelId": " \tmock:mock-co-do\n"}
	rec := doJSONReq(t, handler, http.MethodPatch, "/api/agent/sessions/%20"+session.ID+"%20/model", body)
	var updated storage.UpdateAgentSessionModelResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &updated) != nil || updated.Session.ID != session.ID || updated.EffectiveOn != "immediate" {
		t.Fatal(rec.Code, rec.Body)
	}
	rec = doJSONReq(t, handler, http.MethodPatch, "/api/agent/sessions/%20%20/model", nil)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "AGENT_SESSION_NOT_FOUND") {
		t.Fatal(rec.Code, rec.Body)
	}
}
