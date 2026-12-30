package storage

import (
	"path/filepath"
	"testing"
)

func TestRunLedgerMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	var a AgentSessionRecord
	t.Run("旧库", func(t *testing.T) {
		s := openTestStore(t, path)
		a = newTestAgentSession(t, s, "")
		startTestAgentRun(t, s, a)
		for _, name := range []string{"credential_ref", "input_tokens", "output_tokens", "cached_tokens", "reasoning_tokens", "error_code"} {
			if _, e := s.db.Exec("ALTER TABLE agent_runs DROP COLUMN " + name); e != nil {
				t.Fatal(e)
			}
		}
	})
	for i := range 2 {
		t.Run("重新打开", func(t *testing.T) {
			s := openTestStore(t, path)
			_, runs, _, _, e := s.GetAgentSessionDetail(t.Context(), "default", a.ID, 0, 10)
			if e != nil || len(runs) != 1 || runs[0].Model != "demo" || runs[0].InputTokens != 0 || runs[0].CredentialRef != "" {
				t.Fatal(runs, e)
			}
			if i == 0 {
				if _, e = s.db.Exec("UPDATE agent_runs SET credential_ref='workspace:old'"); e != nil {
					t.Fatal(e)
				}
				res, e := s.RecoverInterruptedAgentRuns(t.Context(), "default", "")
				if e != nil || len(res) != 1 || res[0].Run.ErrorCode != "RUN_INTERRUPTED" || res[0].Run.CredentialRef != "workspace:old" {
					t.Fatal(res, e)
				}
				if _, e = s.db.Exec("ALTER TABLE agent_runs DROP COLUMN credential_ref"); e != nil {
					t.Fatal(e)
				}
			} else if runs[0].ErrorCode != "RUN_INTERRUPTED" {
				t.Fatal(runs)
			}
		})
	}
}

func TestModelTransactions(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, filepath.Join(t.TempDir(), "models.db"))
	a := newTestAgentSession(t, s, "")
	patch := UpdateAgentSessionModelInput{WorkspaceID: "default", SessionID: a.ID, Provider: "test", Model: "A"}
	for op, want := range map[string]error{"": ErrInvalidOperator, "unknown": ErrInvalidOperator, "wangwu": ErrForbiddenModelChange} {
		patch.Operator = op
		if _, err := s.UpdateAgentSessionModel(ctx, patch); err != want {
			t.Fatal(op, err)
		}
	}
	patch.Operator = "zhangsan"
	updated, e := s.UpdateAgentSessionModel(ctx, patch)
	if e != nil || updated.EffectiveOn != "immediate" || updated.Session.Revision != 2 {
		t.Fatal(updated, e)
	}
	in := StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", ExpectedRevision: 1, ExpectedProvider: "test", ExpectedModel: "A", CredentialRef: "team"}
	if _, _, _, e = s.StartAgentRun(ctx, in); e != ErrAgentSnapshotChanged {
		t.Fatal(e)
	}
	in.ExpectedRevision = 2
	started, r, _, e := s.StartAgentRun(ctx, in)
	if e != nil || started.Revision != 3 || started.ActiveRunModel != "A" || r.CredentialRef != "team" {
		t.Fatal(started, r, e)
	}
	_, e = s.db.Exec("CREATE TRIGGER abort_step BEFORE INSERT ON agent_events WHEN NEW.tool_call_id='second' BEGIN SELECT RAISE(ABORT,'abort'); END")
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.AppendAssistantStep(ctx, AppendAgentEventInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Step: 1}, []AgentToolCall{{ID: "first"}, {ID: "second"}})
	if e == nil {
		t.Fatal("故障未触发")
	}
	events, e := s.ListAgentSessionEvents(ctx, "default", a.ID)
	if e != nil || len(events) != 1 {
		t.Fatal(events, e)
	}
	patch.Operator, patch.Model = "lisi", "B"
	updated, e = s.UpdateAgentSessionModel(ctx, patch)
	if e != nil || updated.EffectiveOn != "next_run" || updated.Session.ActiveRunModel != "A" || updated.Session.Model != "B" {
		t.Fatal(updated, e)
	}
	finish := FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "failed", ErrorCode: "AUTH_FAILED", InputTokens: 7, OutputTokens: 5, CachedTokens: 3, ReasoningTokens: 2}
	start := make(chan struct{})
	done := make(chan error)
	patch.Model = "C"
	go func() { <-start; _, e := s.UpdateAgentSessionModel(ctx, patch); done <- e }()
	close(start)
	res, e := s.FinishAgentRun(ctx, finish)
	if e != nil || !res.Updated || res.Run.CredentialRef != "team" {
		t.Fatal(res, e)
	}
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	finish.ErrorCode, finish.InputTokens = "", 0
	if late, e := s.FinishAgentRun(ctx, finish); e != nil || late.Updated {
		t.Fatal(late, e)
	}
	got, runs, _, _, e := s.GetAgentSessionDetail(ctx, "default", a.ID, 0, 10)
	if e != nil || got.Model != "C" || got.ActiveRunModel != "" || got.Revision != 6 || len(runs) != 1 || runs[0] != res.Run || runs[0].InputTokens != 7 || runs[0].OutputTokens != 5 || runs[0].CachedTokens != 3 || runs[0].ReasoningTokens != 2 || runs[0].ErrorCode != "AUTH_FAILED" {
		t.Fatal(got, runs, e)
	}
}

func TestModelPatchRacesStart(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "race.db"))
	ctx := t.Context()
	a := newTestAgentSession(t, s, "")
	gate := make(chan struct{})
	done := make(chan error)
	go func() {
		<-gate
		_, _, _, err := s.StartAgentRun(ctx, StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", ExpectedRevision: a.Revision, ExpectedProvider: a.Provider, ExpectedModel: a.Model, CredentialRef: "old"})
		done <- err
	}()
	close(gate)
	result, e := s.UpdateAgentSessionModel(ctx, UpdateAgentSessionModelInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Provider: "new", Model: "B"})
	if e != nil {
		t.Fatal(e)
	}
	startErr := <-done
	got, runs, events, _, e := s.GetAgentSessionDetail(ctx, "default", a.ID, 0, 10)
	if e != nil || got.Model != "B" || got != result.Session {
		t.Fatal(got, result, e)
	}
	if startErr == ErrAgentSnapshotChanged {
		if result.EffectiveOn != "immediate" || len(runs)+len(events) != 0 {
			t.Fatal(result, runs, events)
		}
	} else if startErr != nil || result.EffectiveOn != "next_run" || len(runs) != 1 || runs[0].Provider != a.Provider || runs[0].CredentialRef != "old" {
		t.Fatal(startErr, result, runs)
	}
}
