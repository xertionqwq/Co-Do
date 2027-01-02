package storage

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func sessionChange(a AgentSessionRecord, action SessionAction) SessionChangeInput {
	return SessionChangeInput{WorkspaceID: "default", SessionID: a.ID, Operator: a.ControllerID,
		ExpectedRevision: a.Revision, Action: action, NowUTC: handoffTime}
}

func mustChangeSession(t *testing.T, s *Store, in SessionChangeInput) SessionChange {
	t.Helper()
	out, err := s.ChangeAgentSession(t.Context(), in)
	if err != nil || !out.Changed || out.Revision != in.ExpectedRevision+1 {
		t.Fatal(in, out, err)
	}
	if in.Action != DeleteSession && (out.Session.Revision != out.Revision || out.Session.UpdatedAt != in.NowUTC) {
		t.Fatal(out)
	}
	return out
}

func TestSessionLifecycleMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	var a AgentSessionRecord
	t.Run("旧库", func(t *testing.T) {
		s := openTestStore(t, path)
		a = newTestAgentSession(t, s, "")
		if _, err := s.db.Exec("ALTER TABLE agent_sessions DROP COLUMN archived_at; ALTER TABLE agent_sessions DROP COLUMN deleted_at"); err != nil {
			t.Fatal(err)
		}
	})
	for _, phase := range []string{"迁移", "重复初始化"} {
		t.Run(phase, func(t *testing.T) {
			s := openTestStore(t, path)
			if got, err := s.GetAgentSession(t.Context(), "default", a.ID); err != nil || got != a {
				t.Fatal(got, err)
			}
			if a.ArchivedAt == "" {
				var nulls bool
				if err := s.db.QueryRow("SELECT archived_at IS NULL AND deleted_at IS NULL FROM agent_sessions WHERE id=?", a.ID).Scan(&nulls); err != nil || !nulls {
					t.Fatal(nulls, err)
				}
				a = mustChangeSession(t, s, sessionChange(a, ArchiveSession)).Session
			}
		})
	}
}

func TestSessionLifecycleAndScopes(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	active := newTestAgentSession(t, s, "")
	a := newTestAgentSession(t, s, "general")
	in := sessionChange(a, RenameSession)
	in.Title = a.Title
	if out, err := s.ChangeAgentSession(ctx, in); err != nil || out.Changed || out.Session != a {
		t.Fatal(out, err)
	}
	if got, err := s.GetAgentSession(ctx, "default", a.ID); err != nil || got != a {
		t.Fatal(got, err)
	}
	in.Operator, in.Title = "zhangsan", "新标题"
	a = mustChangeSession(t, s, in).Session
	if a.Title != in.Title || a.ControllerID != "lisi" {
		t.Fatal(a)
	}
	h := requestHandoff(t, s, a.ID, "wangwu")
	a, _ = handoffDetail(t, s, a.ID)
	arch := mustChangeSession(t, s, sessionChange(a, ArchiveSession))
	if arch.Session.ArchivedAt != handoffTime || arch.Session.PendingHandoffCount != 0 ||
		!slices.Equal(arch.SupersededHandoffIDs, []string{h.ID}) || !slices.Equal(arch.SupersededHandoffRequesters, []string{"wangwu"}) {
		t.Fatal(arch)
	}
	a, history := handoffDetail(t, s, a.ID)
	if len(history) != 1 || history[0].Status != "superseded" || history[0].ResolvedBy != "lisi" || history[0].ResolvedAt != handoffTime {
		t.Fatal(history)
	}
	for _, action := range []SessionAction{RenameSession, ArchiveSession} {
		in := sessionChange(a, action)
		in.Title = a.Title
		if _, err := s.ChangeAgentSession(ctx, in); err != ErrAgentSessionArchived {
			t.Fatal(action, err)
		}
	}
	dead := newTestAgentSession(t, s, "")
	h = requestHandoff(t, s, dead.ID, "zhangsan")
	dead, _ = handoffDetail(t, s, dead.ID)
	del := mustChangeSession(t, s, sessionChange(dead, DeleteSession))
	if del.DeletedAt != handoffTime || !slices.Equal(del.SupersededHandoffIDs, []string{h.ID}) || !slices.Equal(del.SupersededHandoffRequesters, []string{"zhangsan"}) {
		t.Fatal(del)
	}
	for scope, want := range map[string][]AgentSessionRecord{"": {active}, "active": {active}, "archived": {a}, "all": {active, a}} {
		got, err := s.ListAgentSessions(ctx, "default", scope)
		if err != nil || len(got) != len(want) {
			t.Fatal(scope, got, err)
		}
		for _, v := range want {
			if !slices.Contains(got, v) {
				t.Fatal(scope, got)
			}
		}
	}
	if _, err := s.ListAgentSessions(ctx, "default", "bad"); err != ErrInvalidSessionScope {
		t.Fatal(err)
	}
	restored := mustChangeSession(t, s, sessionChange(a, RestoreSession)).Session
	var null bool
	if err := s.db.QueryRow("SELECT archived_at IS NULL FROM agent_sessions WHERE id=?", a.ID).Scan(&null); err != nil || !null || restored.ArchivedAt != "" {
		t.Fatal(restored, err)
	}
	if _, err := s.ChangeAgentSession(ctx, sessionChange(restored, RestoreSession)); err != ErrAgentSessionNotArchived {
		t.Fatal(err)
	}
	if _, err := s.ChangeAgentSession(ctx, sessionChange(a, DeleteSession)); err != ErrAgentSnapshotChanged {
		t.Fatal(err)
	}
}

func TestSessionChangePriorityAndRollback(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "")
	requestHandoff(t, s, a.ID, "wangwu")
	a, before := handoffDetail(t, s, a.ID)
	for _, action := range []SessionAction{RenameSession, ArchiveSession, RestoreSession, DeleteSession} {
		for _, tc := range []struct {
			id, op   string
			revision int
			want     error
		}{
			{"missing", "unknown", 0, ErrInvalidOperator}, {"missing", "lisi", 0, ErrAgentSessionNotFound},
			{a.ID, "wangwu", 0, ErrForbiddenSessionAction}, {a.ID, "lisi", 0, ErrInvalidRevision},
			{a.ID, "zhangsan", -1, ErrInvalidRevision}, {a.ID, "lisi", 1, ErrAgentSnapshotChanged},
		} {
			in := sessionChange(a, action)
			in.SessionID, in.Operator, in.ExpectedRevision, in.Title = tc.id, tc.op, tc.revision, a.Title
			if _, err := s.ChangeAgentSession(ctx, in); err != tc.want {
				t.Fatal(in, err, tc.want)
			}
		}
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_session BEFORE UPDATE ON agent_sessions
		BEGIN SELECT RAISE(ABORT,'rollback'); END`); err != nil {
		t.Fatal(err)
	}
	for _, action := range []SessionAction{ArchiveSession, DeleteSession} {
		if _, err := s.ChangeAgentSession(ctx, sessionChange(a, action)); err == nil {
			t.Fatal(action)
		}
		got, after := handoffDetail(t, s, a.ID)
		if got != a || !reflect.DeepEqual(before, after) {
			t.Fatal(got, after)
		}
	}
}

func TestFreezeConflictOrder(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "")
	r, _ := startTestAgentRun(t, s, a)
	a, _ = handoffDetail(t, s, a.ID)
	in := sessionChange(a, RenameSession)
	in.Title = "运行中改名"
	a = mustChangeSession(t, s, in).Session
	if a.Status != "running" || a.Title != in.Title {
		t.Fatal(a)
	}
	if _, err := s.db.Exec(`INSERT INTO agent_changesets(id,session_id,workspace_id,status,created_by,created_at,updated_at)
		VALUES('empty',?,'default','pending','lisi','','')`, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DirectHandoff(ctx, DirectHandoffInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Mode: "transfer", TargetMemberID: "wangwu"}); err != nil {
		t.Fatal(err)
	}
	check := func(want error) {
		t.Helper()
		before, h := handoffDetail(t, s, a.ID)
		for _, action := range []SessionAction{ArchiveSession, DeleteSession} {
			if _, err := s.ChangeAgentSession(ctx, sessionChange(before, action)); err != want {
				t.Fatal(action, err, want)
			}
		}
		got, after := handoffDetail(t, s, a.ID)
		if got != before || !reflect.DeepEqual(h, after) || got.PendingChangesetID != "empty" || got.PendingChangeCount != 0 {
			t.Fatal(got, after)
		}
	}
	check(ErrHandoffAlreadyScheduled)
	if _, err := s.db.Exec("UPDATE agent_handoff_requests SET status='superseded'; UPDATE agent_sessions SET status='idle'"); err != nil {
		t.Fatal(err)
	}
	check(ErrAgentRunInProgress)
	if _, err := s.FinishAgentRun(ctx, FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "completed"}); err != nil {
		t.Fatal(err)
	}
	check(ErrAgentPendingChangeset)
}

func TestConcurrentSessionCAS(t *testing.T) {
	s := handoffStore(t)
	a := newTestAgentSession(t, s, "")
	ctx := t.Context()
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, action := range []SessionAction{ArchiveSession, DeleteSession} {
		go func() {
			<-start
			_, err := s.ChangeAgentSession(ctx, sessionChange(a, action))
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	var rev int
	var archived, deleted bool
	if err := s.db.QueryRow("SELECT revision,archived_at IS NOT NULL,deleted_at IS NOT NULL FROM agent_sessions WHERE id=?", a.ID).Scan(&rev, &archived, &deleted); err != nil {
		t.Fatal(err)
	}
	want := ErrAgentSnapshotChanged
	if deleted {
		want = ErrAgentSessionNotFound
	}
	if first != nil || !errors.Is(second, want) || rev != 2 || archived == deleted {
		t.Fatal(first, second, rev, archived, deleted)
	}
}

func TestFrozenSessionGuardsAndHistory(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "general")
	r, e := startTestAgentRun(t, s, a)
	draft, err := s.SaveAgentDraft(ctx, DraftInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", RunID: r.ID, Path: "file.txt", DraftSHA256: "hash", DraftSizeBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.FinishAgentRun(ctx, FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "completed", InputTokens: 8}); err != nil {
		t.Fatal(err)
	}
	review := ReviewInput{WorkspaceID: "default", SessionID: a.ID, ChangesetID: draft.Pending.ID, Operator: "lisi", ExpectedRevision: draft.Pending.Revision}
	plan, err := s.PrecheckReview(ctx, review)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := s.CommitAgentBatch(ctx, review, plan)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
	if err != nil || len(msgs) != 2 {
		t.Fatal(msgs, err)
	}
	a = mustChangeSession(t, s, sessionChange(committed.Session, ArchiveSession)).Session
	d, err := s.AgentSessionDetail(ctx, "default", a.ID, 0, 10)
	if err != nil || d.Session != a || len(d.Runs) != 1 || d.Runs[0].InputTokens != 8 || !slices.Equal(d.Events, []AgentEventRecord{e}) || len(d.ChangesetHistory) != 1 {
		t.Fatal(d, err)
	}
	events, models, err := s.AgentHistory(ctx, "default", a.ID)
	if err != nil || !slices.Equal(events, d.Events) || models[r.ID].Model != r.Model {
		t.Fatal(events, models, err)
	}
	snap, err := s.Changesets(ctx, "default", a.ID, committed.Committed.ID, false)
	if err != nil || len(snap.History) != 1 || snap.History[0].Items[0].DraftSHA256 != "hash" {
		t.Fatal(snap, err)
	}
	if _, _, _, err := s.GetAgentRunController(ctx, "default", "missing"); err != ErrAgentRunNotFound {
		t.Fatal(err)
	}
	check := func(want error) {
		t.Helper()
		assertErr := func(err error) {
			t.Helper()
			if err != want {
				t.Fatalf("期望 %v，得到 %v", want, err)
			}
		}
		start := StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi"}
		_, _, _, err := s.StartAgentRun(ctx, start)
		assertErr(err)
		_, _, err = s.StartAgentCompactionRun(ctx, start)
		assertErr(err)
		_, _, _, err = s.AgentCompactionHistory(ctx, "default", a.ID, "lisi")
		assertErr(err)
		_, _, _, err = s.GetAgentRunController(ctx, "default", r.ID)
		assertErr(err)
		_, err = s.UpdateAgentSessionModel(ctx, UpdateAgentSessionModelInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi"})
		assertErr(err)
		_, _, err = s.CreateHandoffRequest(ctx, CreateHandoffRequestInput{WorkspaceID: "default", SessionID: a.ID, Operator: "wangwu"})
		assertErr(err)
		_, err = s.ResolveHandoffRequest(ctx, ResolveHandoffRequestInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Action: "approve"})
		assertErr(err)
		_, err = s.DirectHandoff(ctx, DirectHandoffInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Mode: "transfer", TargetMemberID: "wangwu"})
		assertErr(err)
		_, err = s.PrecheckReview(ctx, review)
		assertErr(err)
		_, err = s.CommitAgentBatch(ctx, review, plan)
		assertErr(err)
		_, err = s.DiscardChangeset(ctx, review)
		assertErr(err)
	}
	check(ErrAgentSessionArchived)
	del := mustChangeSession(t, s, sessionChange(a, DeleteSession))
	check(ErrAgentSessionNotFound)
	for _, action := range []SessionAction{RenameSession, ArchiveSession, RestoreSession, DeleteSession} {
		if _, err := s.ChangeAgentSession(ctx, sessionChange(a, action)); err != ErrAgentSessionNotFound {
			t.Fatal(action, err)
		}
	}
	if _, err = s.AgentSessionDetail(ctx, "default", a.ID, 0, 10); err != ErrAgentSessionNotFound {
		t.Fatal(err)
	}
	if _, _, err = s.AgentHistory(ctx, "default", a.ID); err != ErrAgentSessionNotFound {
		t.Fatal(err)
	}
	if _, err = s.Changesets(ctx, "default", a.ID, committed.Committed.ID, false); err != ErrAgentSessionNotFound {
		t.Fatal(err)
	}
	after, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
	if err != nil || !reflect.DeepEqual(msgs, after) {
		t.Fatal(after, err)
	}
	var intact bool
	err = s.db.QueryRow(`SELECT s.revision=? AND s.deleted_at=? AND s.updated_at=? AND r.input_tokens=8 AND e.id=?
	FROM agent_sessions s JOIN agent_runs r ON r.session_id=s.id JOIN agent_events e ON e.run_id=r.id WHERE s.id=?`,
		del.Revision, del.DeletedAt, del.DeletedAt, e.ID, a.ID).Scan(&intact)
	if err != nil || !intact {
		t.Fatal(intact, err)
	}
}

func TestFrozenDraftAndRecovery(t *testing.T) {
	for _, column := range []string{"archived_at", "deleted_at"} {
		t.Run(column, func(t *testing.T) {
			s := handoffStore(t)
			ctx := t.Context()
			a := newTestAgentSession(t, s, "general")
			r, _ := startTestAgentRun(t, s, a)
			h, err := s.DirectHandoff(ctx, DirectHandoffInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Mode: "transfer", TargetMemberID: "wangwu"})
			if err != nil || h.Handoff.Status != "scheduled" {
				t.Fatal(h, err)
			}
			if _, err = s.db.Exec("UPDATE agent_sessions SET " + column + "='frozen'"); err != nil {
				t.Fatal(err)
			}
			out, err := s.SaveAgentDraft(ctx, DraftInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", RunID: r.ID, Path: "x", DraftSHA256: "hash", DraftSizeBytes: 4})
			if err != ErrAgentRunNotFound || out.Changed {
				t.Fatal(out, err)
			}
			if _, err := s.AppendAgentEvent(ctx, AppendAgentEventInput{
				WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Step: 1, Kind: "tool_result",
			}); err != ErrAgentRunNotFound {
				t.Fatal(err)
			}
			// 第一次收尾实际运行，第二次复核无运行的孤立预约。
			for _, status := range []string{"running", "idle"} {
				if _, err = s.db.Exec("UPDATE agent_sessions SET status=?", status); err != nil {
					t.Fatal(err)
				}
				results, err := s.RecoverInterruptedAgentRuns(ctx, "default", handoffTime)
				if err != nil || len(results) != 0 {
					t.Fatal(results, err)
				}
				var ok bool
				err = s.db.QueryRow(`SELECT s.status=? AND s.controller_id='lisi' AND s.revision=? AND r.status='failed'
					AND r.error_code='RUN_INTERRUPTED' AND h.status='scheduled'
					AND NOT EXISTS(SELECT 1 FROM agent_changesets) AND NOT EXISTS(SELECT 1 FROM messages)
					FROM agent_sessions s JOIN agent_runs r ON r.session_id=s.id JOIN agent_handoff_requests h ON h.session_id=s.id`,
					status, h.Session.Revision).Scan(&ok)
				if err != nil || !ok {
					t.Fatal(status, ok, err)
				}
			}
		})
	}
}
