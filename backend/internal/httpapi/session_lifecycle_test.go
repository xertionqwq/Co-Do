package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/xertionqwq/co-do/backend/internal/agent"
	"github.com/xertionqwq/co-do/backend/internal/realtime"
	"github.com/xertionqwq/co-do/backend/internal/storage"
	"github.com/xertionqwq/co-do/backend/internal/testserver"
)

const sessionsPath = "/api/agent/sessions"

func lifecycleRequest(t *testing.T, h http.Handler, method, path string, body any, status int, code string) map[string]any {
	t.Helper()
	var rec *httptest.ResponseRecorder
	if raw, ok := body.(string); ok {
		req := httptest.NewRequest(method, path, strings.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	} else {
		rec = doJSONReq(t, h, method, path, body)
	}
	var data map[string]any
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &data) != nil {
		t.Fatal(method, path, rec.Code, rec.Body)
	}
	if code != "" {
		failure, ok := data["error"].(map[string]any)
		if !ok || failure["code"] != code {
			t.Fatal(method, path, code, data)
		}
	}
	return data
}

func TestLifecycleParametersAndPriority(t *testing.T) {
	h, svc, _, _ := setupAgentTestHandler(t, agent.Options{})
	a, err := svc.CreateSession(t.Context(), agent.CreateSessionInput{Operator: "lisi"})
	if err != nil {
		t.Fatal(err)
	}
	path := sessionsPath + "/" + a.ID
	for _, q := range []string{"Scope=active", "scope=", "scope=Active", "scope=archived&scope=archived", "scope=%xx", "scope=all;foo", "scope=all&x=1&x=2"} {
		lifecycleRequest(t, h, "GET", sessionsPath+"?"+q, nil, 400, "INVALID_REQUEST")
	}
	for _, q := range []string{"operator=lisi&operator=lisi&expectedRevision=1", "operator=lisi&expectedRevision=1&%65xpectedRevision=2",
		"operator=lisi&expectedRevision=1&x=1&x=2", "operator=%xx", "operator=lisi;expectedRevision=1", "operator=lisi&expectedRevision=1&force=1"} {
		lifecycleRequest(t, h, "DELETE", path+"?"+q, nil, 400, "INVALID_REQUEST")
	}
	for _, q := range []string{"", "expectedRevision=1", "operator=", "operator=%20&expectedRevision=1", "operator=ghost&expectedRevision=1"} {
		lifecycleRequest(t, h, "DELETE", path+"?"+q, nil, 400, "INVALID_OPERATOR")
	}
	for _, suffix := range []string{"", "&expectedRevision=", "&expectedRevision=0", "&expectedRevision=-1", "&expectedRevision=1.0", "&expectedRevision=%2B1", "&expectedRevision=+1", "&expectedRevision=1e2", "&expectedRevision=9223372036854775808", "&expectedRevision=18446744073709551616"} {
		lifecycleRequest(t, h, "DELETE", path+"?operator=lisi"+suffix, nil, 400, "INVALID_REVISION")
	}
	for _, title := range []string{`""`, `"　"`, `"\ud800"`, `"\udc00"`, `"\n标题"`, `"a\u0085"`, "\"\xff\"", strconv.Quote(strings.Repeat("字", 65))} {
		lifecycleRequest(t, h, "PATCH", path, `{"operator":"lisi","expectedRevision":1,"title":`+title+`}`, 400, "INVALID_TITLE")
	}
	for _, raw := range []string{`{"operator":"lisi","expectedRevision":1,"expectedRevision":1}`, `{"operator":"lisi","expectedRevision":1,"force":true}`, `{}{}`} {
		lifecycleRequest(t, h, "POST", path+"/archive", raw, 400, "INVALID_REQUEST")
	}
	for _, raw := range []string{`{"operator":"lisi"}`, `{"operator":"lisi","expectedRevision":0}`, `{"operator":"lisi","expectedRevision":"1"}`, `{"operator":"lisi","expectedRevision":9223372036854775808}`} {
		lifecycleRequest(t, h, "POST", path+"/archive", raw, 400, "INVALID_REVISION")
	}
	lifecycleRequest(t, h, "PATCH", path, `{"operator":"lisi","title":"a"}`, 400, "INVALID_REVISION")
	lifecycleRequest(t, h, "POST", path+"/restore", `{"operator":"lisi"}`, 400, "INVALID_REVISION")
	lifecycleRequest(t, h, "POST", sessionsPath+"/missing/archive", `{"operator":"ghost"}`, 400, "INVALID_OPERATOR")
	lifecycleRequest(t, h, "POST", sessionsPath+"/missing/archive", `{"operator":"lisi"}`, 404, "AGENT_SESSION_NOT_FOUND")
	lifecycleRequest(t, h, "POST", path+"/archive", `{"operator":"wangwu","expectedRevision":0}`, 403, "FORBIDDEN_SESSION_ACTION")
	lifecycleRequest(t, h, "POST", path+"/restore", `{"operator":"lisi","expectedRevision":2}`, 409, "AGENT_SESSION_CHANGED")
	lifecycleRequest(t, h, "POST", path+"/restore", `{"operator":"lisi","expectedRevision":1}`, 409, "AGENT_SESSION_NOT_ARCHIVED")
	out := lifecycleRequest(t, h, "PATCH", path, `{"operator":"lisi","expectedRevision":1,"title":"　\ud83d\ude42 "}`, 200, "")
	if out["session"].(map[string]any)["title"] != "🙂" {
		t.Fatal(out)
	}
}

func TestLifecycleFrozenRoutesWithoutCredentials(t *testing.T) {
	h, svc, store, _ := setupAgentTestHandler(t, agent.Options{RequireConfigured: true})
	ctx := t.Context()
	a, err := svc.CreateSession(ctx, agent.CreateSessionInput{Operator: "lisi"})
	if err != nil {
		t.Fatal(err)
	}
	path := sessionsPath + "/" + a.ID
	_, model := svc.ListModels()
	modelBody := map[string]string{"operator": "lisi", "modelId": model}
	lifecycleRequest(t, h, "PATCH", path+"/model", modelBody, 503, "AGENT_NOT_CONFIGURED")
	_, run, _, err := store.StartAgentRun(ctx, storage.StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.FinishAgentRun(ctx, storage.FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: run.ID, Status: "completed"}); err != nil {
		t.Fatal(err)
	}
	lifecycleRequest(t, h, "POST", path+"/archive", `{"operator":"lisi","expectedRevision":3}`, 200, "")
	check := func(status int, code string) {
		t.Helper()
		for _, tc := range []struct {
			method, url string
			body        any
		}{
			{"PATCH", path + "/model", modelBody}, {"PATCH", path + "/model", `{"operator":"lisi","modelId":"unknown"}`},
			{"POST", path + "/runs", `{"operator":"lisi","prompt":"测试"}`},
			{"POST", path + "/compact", `{"operator":"lisi"}`},
			{"POST", "/api/agent/runs/" + run.ID + "/cancel", `{"operator":"lisi"}`},
			{"POST", path + "/handoff-requests", `{"operator":"wangwu"}`},
			{"POST", path + "/handoff-requests/none/resolve", `{"operator":"lisi","action":"reject"}`},
			{"POST", path + "/handoff", `{"operator":"lisi","mode":"transfer","targetMemberId":"wangwu"}`},
			{"POST", path + "/changesets/none/commit", `{"operator":"lisi","expectedRevision":1}`},
			{"POST", path + "/changesets/none/discard", `{"operator":"lisi","expectedRevision":1}`},
			{"PATCH", path, `{"operator":"lisi","expectedRevision":4,"title":"改名"}`},
			{"POST", path + "/archive", `{"operator":"lisi","expectedRevision":4}`},
		} {
			lifecycleRequest(t, h, tc.method, tc.url, tc.body, status, code)
		}
	}
	check(409, "AGENT_SESSION_ARCHIVED")
	lifecycleRequest(t, h, "POST", "/api/agent/runs/missing/cancel", `{"operator":"lisi"}`, 404, "AGENT_RUN_NOT_FOUND")
	lifecycleRequest(t, h, "GET", path, nil, 200, "")
	lifecycleRequest(t, h, "GET", path+"/changesets", nil, 200, "")
	lifecycleRequest(t, h, "DELETE", path+"?operator=zhangsan&expectedRevision=4", nil, 200, "")
	check(404, "AGENT_SESSION_NOT_FOUND")
	for _, suffix := range []string{"", "/changesets", "/changesets/none/diff?path=x"} {
		lifecycleRequest(t, h, "GET", path+suffix, nil, 404, "AGENT_SESSION_NOT_FOUND")
	}
	lifecycleRequest(t, h, "DELETE", path+"?operator=lisi&expectedRevision=4", nil, 404, "AGENT_SESSION_NOT_FOUND")
}

func TestLifecycleHTTPConflictOrder(t *testing.T) {
	h, svc, s, _ := setupAgentTestHandler(t, agent.Options{})
	ctx := t.Context()
	a, err := svc.CreateSession(ctx, agent.CreateSessionInput{Operator: "lisi"})
	if err != nil {
		t.Fatal(err)
	}
	path := sessionsPath + "/" + a.ID
	check := func(rev int, code string) {
		t.Helper()
		body := map[string]any{"operator": "zhangsan", "expectedRevision": rev}
		lifecycleRequest(t, h, "POST", path+"/archive", body, 409, code)
		lifecycleRequest(t, h, "DELETE", path+"?operator=zhangsan&expectedRevision="+strconv.Itoa(rev), nil, 409, code)
	}
	_, r, _, err := s.StartAgentRun(ctx, storage.StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.SaveAgentDraft(ctx, storage.DraftInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Operator: "lisi", Path: "a", DraftSHA256: "hash"})
	if err != nil {
		t.Fatal(err)
	}
	check(out.Session.Revision, "AGENT_RUN_IN_PROGRESS")
	result, err := svc.DirectHandoff(ctx, agent.DirectHandoffInput{SessionID: a.ID, Operator: "lisi", Mode: "transfer", TargetMemberID: "wangwu"})
	if err != nil {
		t.Fatal(err)
	}
	check(out.Session.Revision, "AGENT_SESSION_CHANGED")
	check(result.Session.Revision, "HANDOFF_ALREADY_SCHEDULED")
	done, err := s.FinishAgentRun(ctx, storage.FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "completed"})
	if err != nil {
		t.Fatal(err)
	}
	check(done.Session.Revision, "AGENT_PENDING_CHANGESET")
}

func TestLifecycleHTTPAndWS(t *testing.T) {
	h, svc, _, _ := setupAgentTestHandler(t, agent.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a, err := svc.CreateSession(ctx, agent.CreateSessionInput{Operator: "lisi", Title: "原名"})
	if err != nil {
		t.Fatal(err)
	}
	path := sessionsPath + "/" + a.ID
	srv := testserver.New(t, h)
	defer srv.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+srv.URL[4:]+"/api/ws?memberId=wangwu", &websocket.DialOptions{HTTPClient: srv.Client(), HTTPHeader: http.Header{"Origin": []string{"http://localhost:5173"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	waitEventType(t, conn, "connected")
	// 严格按顺序消费所有会话事件，下一次成功广播也用来排除前面失败请求的多余广播。
	next := func(kind string, want map[string]any) {
		t.Helper()
		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var event realtime.Event
			if err = json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(event.Type, "agent.session.") {
				continue
			}
			if event.Type != kind || !reflect.DeepEqual(event.Payload, want) {
				t.Fatal(event.Type, event.Payload, kind, want)
			}
			return
		}
	}
	checkScopes := func(state string) {
		t.Helper()
		for _, scope := range []string{"", "active", "archived", "all"} {
			url := sessionsPath
			if scope != "" {
				url += "?scope=" + scope
			}
			list := lifecycleRequest(t, h, "GET", url, nil, 200, "")["sessions"].([]any)
			want := 0
			if state != "deleted" && (scope == "all" || scope == state || scope == "" && state == "active") {
				want = 1
			}
			if len(list) != want {
				t.Fatal(state, scope, list)
			}
			if want == 1 {
				session := list[0].(map[string]any)
				_, archived := session["archivedAt"]
				if session["id"] != a.ID || archived != (state == "archived") {
					t.Fatal(session)
				}
			}
		}
	}
	checkScopes("active")
	same := lifecycleRequest(t, h, "PATCH", path, `{"operator":"lisi","title":" 原名 ","expectedRevision":1}`, 200, "")
	original := same["session"].(map[string]any)
	if len(same) != 2 || same["changed"] != false || original["updatedAt"] != a.UpdatedAt || original["revision"] != float64(1) {
		t.Fatal(same)
	}
	lifecycleRequest(t, h, "PATCH", path, `{"operator":"wangwu","title":"原名","expectedRevision":1}`, 403, "FORBIDDEN_SESSION_ACTION")
	rename := lifecycleRequest(t, h, "PATCH", path, `{"operator":"zhangsan","title":" 新名 ","expectedRevision":1}`, 200, "")
	if len(rename) != 2 || rename["changed"] != true || rename["session"].(map[string]any)["title"] != "新名" {
		t.Fatal(rename)
	}
	next("agent.session.updated", map[string]any{"sessionId": a.ID, "session": rename["session"], "reason": "renamed"})
	request := func() (string, int) {
		t.Helper()
		session, req, err := svc.CreateHandoffRequest(ctx, agent.CreateHandoffRequestInput{SessionID: a.ID, Operator: "wangwu"})
		if err != nil {
			t.Fatal(err)
		}
		return req.ID, session.Revision
	}
	handoff, rev := request()
	arch := lifecycleRequest(t, h, "POST", path+"/archive", map[string]any{"operator": "lisi", "expectedRevision": rev}, 200, "")
	frozen := arch["session"].(map[string]any)
	if len(arch) != 3 || frozen["archivedAt"] == nil || frozen["revision"] != float64(4) || frozen["pendingHandoffCount"] != float64(0) ||
		!reflect.DeepEqual(arch["supersededHandoffIds"], []any{handoff}) || !reflect.DeepEqual(arch["supersededHandoffRequesters"], []any{"wangwu"}) {
		t.Fatal(arch)
	}
	arch["sessionId"], arch["reason"] = a.ID, "archived"
	next("agent.session.updated", arch)
	checkScopes("archived")
	lifecycleRequest(t, h, "POST", path+"/archive", `{"operator":"lisi","expectedRevision":3}`, 409, "AGENT_SESSION_CHANGED")
	lifecycleRequest(t, h, "POST", path+"/archive", `{"operator":"lisi","expectedRevision":4}`, 409, "AGENT_SESSION_ARCHIVED")
	restore := lifecycleRequest(t, h, "POST", path+"/restore", `{"operator":"zhangsan","expectedRevision":4}`, 200, "")
	if len(restore) != 1 || restore["session"].(map[string]any)["archivedAt"] != nil {
		t.Fatal(restore)
	}
	next("agent.session.updated", map[string]any{"sessionId": a.ID, "session": restore["session"], "reason": "restored"})
	checkScopes("active")
	lifecycleRequest(t, h, "DELETE", path+"?operator=lisi&expectedRevision=4", nil, 409, "AGENT_SESSION_CHANGED")
	_, model := svc.ListModels()
	updated := lifecycleRequest(t, h, "PATCH", path+"/model", map[string]string{"operator": "lisi", "modelId": model}, 200, "")
	next("agent.session.updated", map[string]any{"sessionId": a.ID, "session": updated["session"], "effectiveOn": "immediate"})
	handoff, rev = request()
	del := lifecycleRequest(t, h, "DELETE", path+"?operator=zhangsan&expectedRevision="+strconv.Itoa(rev), nil, 200, "")
	if len(del) != 6 || del["deleted"] != true || del["sessionId"] != a.ID || del["revision"] != float64(rev+1) || del["deletedAt"] == nil ||
		!reflect.DeepEqual(del["supersededHandoffIds"], []any{handoff}) || !reflect.DeepEqual(del["supersededHandoffRequesters"], []any{"wangwu"}) {
		t.Fatal(del)
	}
	delete(del, "deleted")
	del["deletedBy"] = "zhangsan"
	next("agent.session.deleted", del)
	checkScopes("deleted")
	lifecycleRequest(t, h, "POST", path+"/restore", `{"operator":"lisi","expectedRevision":8}`, 404, "AGENT_SESSION_NOT_FOUND")
	created := lifecycleRequest(t, h, "POST", sessionsPath, `{"operator":"lisi"}`, 201, "")
	next("agent.session.created", created)
}
