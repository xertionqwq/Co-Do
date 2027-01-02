package storage

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestCompactionRunLifecycleAndHandoff(t *testing.T) {
	for _, status := range []string{"completed", "failed", "canceled", "interrupted"} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			s := openTestStore(t, filepath.Join(t.TempDir(), "compact.db"))
			a := newTestAgentSession(t, s, "general")
			in := StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Prompt: "不得落库", MaxSteps: 99, ExpectedProvider: a.Provider, ExpectedModel: a.Model, ExpectedRevision: a.Revision + 1, CredentialRef: "workspace:test"}
			if _, _, err := s.StartAgentCompactionRun(ctx, in); !errors.Is(err, ErrAgentSnapshotChanged) {
				t.Fatal(err)
			}
			in.ExpectedRevision = a.Revision
			sess, r, err := s.StartAgentCompactionRun(ctx, in)
			if err != nil || r.MaxSteps != 0 || r.StepCount != 0 || sess.Revision != a.Revision+1 || sess.LastRunID != r.ID || sess.Status != "running" || r.CredentialRef != in.CredentialRef {
				t.Fatal(sess, r, err)
			}
			if _, _, _, err = s.StartAgentRun(ctx, in); !errors.Is(err, ErrAgentRunInProgress) {
				t.Fatal(err)
			}
			if _, _, err = s.StartAgentCompactionRun(ctx, in); !errors.Is(err, ErrAgentRunInProgress) {
				t.Fatal(err)
			}
			if events, e := s.ListAgentSessionEvents(ctx, "default", a.ID); e != nil || len(events) != 0 {
				t.Fatal(events, e)
			}
			h, err := s.DirectHandoff(ctx, DirectHandoffInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Mode: "transfer", TargetMemberID: "wangwu"})
			if err != nil || h.Handoff.ScheduledRunID != r.ID {
				t.Fatal(h, err)
			}
			if _, _, _, err = s.AgentCompactionHistory(ctx, "default", a.ID, "lisi"); !errors.Is(err, ErrHandoffAlreadyScheduled) {
				t.Fatal(err)
			}
			if _, _, err = s.StartAgentCompactionRun(ctx, in); !errors.Is(err, ErrHandoffAlreadyScheduled) {
				t.Fatal(err)
			}
			anchor := AppendAgentEventInput{SessionID: a.ID, WorkspaceID: "default", RunID: r.ID, Step: 9, Kind: "compaction_summary", Content: "摘要", ToolArgsJSON: `{"version":1,"cutoffEventId":1,"trigger":"manual","compactedEvents":2,"focus":""}`}
			if _, err = s.AppendAgentEvent(ctx, anchor); !errors.Is(err, ErrAgentRunNotFound) {
				t.Fatal("手动锚点只能随终态提交", err)
			}
			finish := FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, StepCount: 9, Status: status, CompactionEvent: &anchor, InputTokens: 7}
			var res FinishAgentRunResult
			if status == "interrupted" {
				rows, e := s.RecoverInterruptedAgentRuns(ctx, "default", "")
				if e != nil || len(rows) != 1 || rows[0].Run.ErrorCode != "RUN_INTERRUPTED" {
					t.Fatal(rows, e)
				}
				res = rows[0]
			} else {
				res, err = s.FinishAgentRun(ctx, finish)
				if err != nil || res.Run.InputTokens != 7 {
					t.Fatal(err, res)
				}
			}
			if !res.Updated || res.Run.StepCount != 0 || res.SummaryMsg != nil || res.Session == nil || res.Session.ControllerID != "wangwu" || res.Session.Status != "idle" || res.HandoffSummaryMsg == nil || res.AppliedHandoff == nil {
				t.Fatal(res)
			}
			events, err := s.ListAgentSessionEvents(ctx, "default", a.ID)
			if err != nil {
				t.Fatal(err)
			}
			if status == "completed" {
				if len(events) != 1 || res.CompactionEvent == nil || *res.CompactionEvent != events[0] || events[0].ActorID != "agent" || events[0].Role != "system" || events[0].Step != 0 || events[0].ToolArgsJSON != anchor.ToolArgsJSON {
					t.Fatal(events)
				}
			} else if len(events) > 0 || res.CompactionEvent != nil {
				t.Fatal("非成功终态残留锚点")
			}
			if late, e := s.FinishAgentRun(ctx, finish); e != nil || late.Updated || late.CompactionEvent != nil {
				t.Fatal(late, e)
			}
			msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
			if err != nil || len(msgs) != 1 || msgs[0].ID != res.HandoffSummaryMsg.ID || msgs[0].AgentCard != nil {
				t.Fatal(msgs, err)
			}
		})
	}
}

func TestManualAnchorTransactionRollback(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, filepath.Join(t.TempDir(), "rollback.db"))
	a := newTestAgentSession(t, s, "general")
	_, r, err := s.StartAgentCompactionRun(ctx, StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`CREATE TEMP TRIGGER reject_anchor BEFORE INSERT ON agent_events WHEN NEW.kind='compaction_summary' BEGIN SELECT RAISE(ABORT,'reject'); END`); err != nil {
		t.Fatal(err)
	}
	finish := FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "completed", CompactionEvent: &AppendAgentEventInput{Content: "摘要"}}
	if _, err = s.FinishAgentRun(ctx, finish); err == nil {
		t.Fatal("预期事务回滚")
	}
	d, err := s.AgentSessionDetail(ctx, "default", a.ID, 0, 10)
	if err != nil || d.Session.Status != "running" || d.Runs[0].Status != "running" || len(d.Events) != 0 {
		t.Fatal(d, err)
	}
	finish.Status = "failed"
	if res, e := s.FinishAgentRun(ctx, finish); e != nil || !res.Updated || res.CompactionEvent != nil || res.SummaryMsg != nil {
		t.Fatal(res, e)
	}
}
