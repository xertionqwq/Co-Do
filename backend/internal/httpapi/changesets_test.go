package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/agent"
	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func reviewFixture(t *testing.T, h http.Handler, svc *agent.Service) (string, storage.ChangesetSnapshot) {
	t.Helper()
	a, err := svc.CreateSession(t.Context(), agent.CreateSessionInput{Operator: "lisi", ChannelID: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.StartRun(t.Context(), agent.StartRunInput{
		SessionID: a.ID, Operator: "lisi", Prompt: "请生成多文件变更集",
	}); err != nil {
		t.Fatal(err)
	}
	base := "/api/agent/sessions/" + a.ID + "/changesets"
	for deadline := time.Now().Add(8*time.Second); time.Now().Before(deadline); {
		r := doJSONReq(t, h, http.MethodGet, base, nil)
		var snap storage.ChangesetSnapshot
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &snap) != nil {
			t.Fatal(r.Code, r.Body.String())
		}
		if snap.Session.Status == "idle" {
			if snap.Pending == nil || snap.Pending.Revision != 2 || snap.Pending.AddedCount != 1 ||
				snap.Pending.ModifiedCount != 1 || snap.History == nil || len(snap.History) != 0 {
				t.Fatal(r.Body.String())
			}
			return base + "/" + snap.Pending.ID, snap
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("演示任务未完成")
	return "", storage.ChangesetSnapshot{}
}

func expectReviewError(t *testing.T, r *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var out struct {
		Error struct{ Code string }
	}
	if r.Code != status || json.Unmarshal(r.Body.Bytes(), &out) != nil || out.Error.Code != code {
		t.Fatalf("期望 %d %s，收到 %d %s", status, code, r.Code, r.Body.String())
	}
}

func TestReviewRoutesAndSelection(t *testing.T) {
	h, svc, store, _ := setupAgentTestHandler(t, agent.Options{})
	base, snap := reviewFixture(t, h, svc)
	for _, suffix := range []string{"/commit", "/discard"} {
		for _, tc := range []struct {
			body   string
			status int
			code   string
		}{
			{`{"expectedRevision":2}`, 400, "INVALID_OPERATOR"},
			{`{"operator":"unknown","expectedRevision":2}`, 400, "INVALID_OPERATOR"},
			{`{"operator":"lisi"}`, 400, "INVALID_REQUEST"},
			{`{"operator":"lisi","expectedRevision":0}`, 400, "INVALID_REQUEST"},
			{`{"operator":"lisi","expectedRevision":2,"paths":null}`, 400, "INVALID_REQUEST"},
			{`{"operator":"lisi","expectedRevision":2,"paths":[]}`, 400, "CHANGESET_EMPTY_SELECTION"},
			{`{"operator":"lisi","expectedRevision":2,"paths":["README.md","./readme.md"]}`, 400, "INVALID_REQUEST"},
			{`{"operator":"lisi","expectedRevision":2,"paths":["../work"]}`, 400, "INVALID_REQUEST"},
			{`{"operator":"lisi","expectedRevision":2,"paths":["docs/.envrc"]}`, 400, "INVALID_REQUEST"},
			{`{"operator":"lisi","expectedRevision":2,"paths":["README.md"],"paths":["other"]}`, 400, "INVALID_REQUEST"},
			{`{"operator":"lisi","expectedRevision":2,"paths":["missing"]}`, 404, "CHANGESET_ITEM_NOT_FOUND"},
			{`{"operator":"wangwu","expectedRevision":2}`, 403, "FORBIDDEN_CHANGESET_ACTION"},
			{`{"operator":"lisi","expectedRevision":1}`, 409, "CHANGESET_REVISION_MISMATCH"},
		} {
			r := httptest.NewRecorder()
			h.ServeHTTP(r, httptest.NewRequest("POST", base+suffix, strings.NewReader(tc.body)))
			expectReviewError(t, r, tc.status, tc.code)
		}
	}
	expectReviewError(t, doJSONReq(t, h, "GET", "/api/agent/sessions/no/changesets", nil), 404, "AGENT_SESSION_NOT_FOUND")
	expectReviewError(t, doJSONReq(t, h, "GET", base+"/diff", nil), 400, "INVALID_REQUEST")
	expectReviewError(t, doJSONReq(t, h, "GET", base+"/diff?path=missing", nil), 404, "CHANGESET_ITEM_NOT_FOUND")
	other, err := svc.CreateSession(t.Context(), agent.CreateSessionInput{Operator: "lisi"})
	if err != nil {
		t.Fatal(err)
	}
	cross := strings.Replace(base, snap.Session.ID, other.ID, 1)
	expectReviewError(t, doJSONReq(t, h, "GET", cross+"/diff?path=README.md", nil), 404, "CHANGESET_NOT_FOUND")
	body := map[string]any{"operator": "lisi", "expectedRevision": 2}
	expectReviewError(t, doJSONReq(t, h, "POST", cross+"/commit", body), 404, "CHANGESET_NOT_FOUND")
	r := doJSONReq(t, h, "GET", base+"/diff?path=README.md", nil)
	var diff agent.ChangesetDiff
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &diff) != nil || diff.ChangesetRevision != 2 ||
		diff.ChangesetStatus != "pending" || diff.AddedLines == 0 || len(diff.Hunks) == 0 {
		t.Fatal(r.Body.String())
	}
	_, run, _, err := store.StartAgentRun(t.Context(), storage.StartAgentRunInput{
		WorkspaceID: "default", SessionID: snap.Session.ID, Operator: "lisi",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"commit", "discard"} {
		expectReviewError(t, doJSONReq(t, h, "POST", base+"/"+action, body), 409, "AGENT_RUN_IN_PROGRESS")
	}
	if _, err := svc.DirectHandoff(t.Context(), agent.DirectHandoffInput{
		SessionID: snap.Session.ID, Operator: "lisi", TargetMemberID: "wangwu", Mode: "transfer",
	}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"commit", "discard"} {
		expectReviewError(t, doJSONReq(t, h, "POST", base+"/"+action, body), 409, "HANDOFF_ALREADY_SCHEDULED")
	}
	if _, err := store.FinishAgentRun(t.Context(), storage.FinishAgentRunInput{
		WorkspaceID: "default", SessionID: snap.Session.ID, RunID: run.ID, Status: "canceled",
	}); err != nil {
		t.Fatal(err)
	}
	body["operator"], body["paths"] = "wangwu", []string{"README.md"}
	r = doJSONReq(t, h, "POST", base+"/discard", body)
	var discard storage.DiscardResult
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &discard) != nil || discard.Pending == nil ||
		discard.Pending.Revision != 3 || len(discard.DiscardedPaths) != 1 || discard.DiscardedPaths[0] != "README.md" {
		t.Fatal(r.Body.String())
	}
	expectReviewError(t, doJSONReq(t, h, "POST", base+"/commit", body), 409, "CHANGESET_REVISION_MISMATCH")
	r = doJSONReq(t, h, "POST", base+"/commit", map[string]any{"operator": "zhangsan", "expectedRevision": 3, "summary": "审查通过"})
	var out storage.CommitResult
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil || out.Pending != nil || out.Committed.ID != snap.Pending.ID ||
		out.Committed.Summary != "审查通过" || len(out.AppliedFiles) != 1 || out.SummaryMessage == nil ||
		out.SummaryMessage.ChangesetCard == nil || out.SummaryMessage.ChangesetCard.CommittedBy != "zhangsan" {
		t.Fatal(r.Body.String())
	}
	r = doJSONReq(t, h, "GET", base+"/diff?path=docs%2Fsummary.md", nil)
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &diff) != nil || diff.ChangesetStatus != "committed" || diff.Item.AppliedVersion != 1 {
		t.Fatal(r.Body.String())
	}
	r = doJSONReq(t, h, "GET", "/api/agent/sessions/"+snap.Session.ID+"?limit=1", nil)
	var detail storage.AgentDetail
	if json.Unmarshal(r.Body.Bytes(), &detail) != nil || !detail.HasMore || len(detail.Events) != 1 ||
		len(detail.Runs) != 2 || len(detail.Handoffs) != 1 || len(detail.ChangesetHistory) != 1 || detail.PendingChangeset != nil {
		t.Fatal(r.Body.String())
	}
}

func TestConcurrentChangesetConflictAndSubsetRetry(t *testing.T) {
	h, svc, store, _ := setupAgentTestHandler(t, agent.Options{})
	a, _ := reviewFixture(t, h, svc)
	b, _ := reviewFixture(t, h, svc)
	type result struct {
		base string
		resp *httptest.ResponseRecorder
	}
	done := make(chan result, 2)
	start := make(chan struct{})
	for _, base := range []string{a, b} {
		go func() {
			<-start
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("POST", base+"/commit", strings.NewReader(
				`{"operator":"lisi","expectedRevision":2,"paths":["README.md"]}`)))
			done <- result{base, rec}
		}()
	}
	close(start)
	won, lost := <-done, <-done
	if won.resp.Code != 200 {
		won, lost = lost, won
	}
	var first storage.CommitResult
	if won.resp.Code != 200 || json.Unmarshal(won.resp.Body.Bytes(), &first) != nil ||
		first.Pending == nil || first.Pending.Revision != 3 || first.Committed.ID == first.Pending.ID {
		t.Fatal(won.resp.Body.String())
	}
	expectReviewError(t, lost.resp, 409, "CHANGESET_CONFLICT")
	full := doJSONReq(t, h, "POST", lost.base+"/commit", map[string]any{"operator": "lisi", "expectedRevision": 2})
	expectReviewError(t, full, 409, "CHANGESET_CONFLICT")
	var out struct{ Conflicts []filesvc.BatchConflictItem }
	if json.Unmarshal(full.Body.Bytes(), &out) != nil || len(out.Conflicts) != 1 ||
		out.Conflicts[0].Reason != "version_mismatch" || out.Conflicts[0].CurrentVersion != 2 {
		t.Fatal(full.Body.String())
	}
	if _, err := store.GetFileByPathKey(t.Context(), "default", "docs/summary.md"); err != storage.ErrFileNotFound {
		t.Fatal("冲突后发生部分合入", err)
	}
	retry := doJSONReq(t, h, "POST", lost.base+"/commit", map[string]any{
		"operator": "lisi", "expectedRevision": 2, "paths": []string{"docs/summary.md"},
	})
	var second storage.CommitResult
	if retry.Code != 200 || json.Unmarshal(retry.Body.Bytes(), &second) != nil ||
		second.Pending == nil || second.Pending.StaleCount != 1 || second.Pending.Revision != 3 {
		t.Fatal(retry.Body.String())
	}
	r := doJSONReq(t, h, "POST", lost.base+"/discard", map[string]any{"operator": "lisi", "expectedRevision": 3})
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"pending":null`) {
		t.Fatal(r.Body.String())
	}
	r = doJSONReq(t, h, "GET", "/api/channels/messages?channelId=general", nil)
	if r.Code != 200 || strings.Count(r.Body.String(), `"changesetCard":`) != 2 {
		t.Fatal(r.Body.String())
	}
}
