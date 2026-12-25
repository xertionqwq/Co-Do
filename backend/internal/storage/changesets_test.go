package storage

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestDraftLimitRunBindingAndSinglePending(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "agent.db"))
	ctx := t.Context()
	a := newTestAgentSession(t, s, "")
	r, _ := startTestAgentRun(t, s, a)
	in := DraftInput{
		WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", RunID: "forged",
		Path: "a", DraftSHA256: "test", DraftSizeBytes: 4, MimeType: "text/plain",
	}
	if _, err := s.SaveAgentDraft(ctx, in); !errors.Is(err, ErrAgentRunNotFound) {
		t.Fatal(err)
	}
	in.RunID = r.ID
	for n := range MaxDraftItemsPerSession {
		in.Path = fmt.Sprintf("draft/%02d", n)
		out, err := s.SaveAgentDraft(ctx, in)
		if err != nil || out.Pending == nil || out.Pending.Revision != n+1 || out.Session.PendingChangeCount != n+1 {
			t.Fatal(n, out, err)
		}
		in.PendingID, in.PendingRevision = out.Pending.ID, out.Pending.Revision
	}
	in.Path = "another"
	if _, err := s.SaveAgentDraft(ctx, in); !errors.Is(err, ErrDraftLimit) {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO agent_changesets(id,session_id,workspace_id,status,created_by,created_at,updated_at)
		VALUES('dup',?,'default','pending','lisi','','')`, a.ID); err == nil {
		t.Fatal("同一会话允许多个活跃草稿")
	}
	if _, err := s.db.Exec("UPDATE agent_sessions SET status='idle' WHERE id=?", a.ID); err != nil {
		t.Fatal(err)
	}
	req := ReviewInput{WorkspaceID: "default", SessionID: a.ID, ChangesetID: in.PendingID, Operator: "lisi", ExpectedRevision: in.PendingRevision}
	if _, err := s.PrecheckReview(ctx, req); !errors.Is(err, ErrAgentRunInProgress) {
		t.Fatal("漏检实际运行记录", err)
	}
}

func TestSubsetMigrationRollbackAndUniqueCard(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "agent.db"))
	ctx := t.Context()
	a := newTestAgentSession(t, s, "general")
	r, _ := startTestAgentRun(t, s, a)
	in := DraftInput{
		WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Operator: "lisi",
		DraftSHA256: "test", DraftSizeBytes: 4, MimeType: "text/plain",
	}
	for _, name := range []string{"a", "b", "c"} {
		in.Path = name
		res, err := s.SaveAgentDraft(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		in.PendingID, in.PendingRevision = res.Pending.ID, res.Pending.Revision
	}
	if _, err := s.FinishAgentRun(ctx, FinishAgentRunInput{
		WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	req := ReviewInput{
		WorkspaceID: "default", SessionID: a.ID, ChangesetID: in.PendingID,
		Operator: "zhangsan", ExpectedRevision: in.PendingRevision, Paths: []string{"B", "a"},
	}
	plan, err := s.PrecheckReview(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER skip_item BEFORE UPDATE ON agent_changeset_items
		WHEN OLD.path='b' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitAgentBatch(ctx, req, plan); !errors.Is(err, ErrChangesetRevisionMismatch) {
		t.Fatal("迁移行数不符应回滚", err)
	}
	if files, err := s.ListFiles(ctx, "default", true); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	if _, err := s.db.Exec("DROP TRIGGER skip_item"); err != nil {
		t.Fatal(err)
	}
	res, err := s.CommitAgentBatch(ctx, req, plan)
	if err != nil || res.Pending == nil || res.Pending.ID != in.PendingID || res.Pending.Revision != 4 ||
		len(res.Pending.Items) != 1 || res.Pending.Items[0].Path != "c" || res.Committed.ID == in.PendingID ||
		res.Committed.AddedCount != 2 || res.SummaryMessage == nil || res.SummaryMessage.ChangesetCard == nil {
		t.Fatal(res, err)
	}
	if _, err := s.DiscardChangeset(ctx, req); !errors.Is(err, ErrChangesetRevisionMismatch) {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	dup, err := insertChangesetCard(ctx, tx, "default", res.Session, res.Committed)
	if err != nil || dup != nil {
		t.Fatal("卡片不应重复广播", dup, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	cards := 0
	for _, m := range msgs {
		if c := m.ChangesetCard; c != nil {
			cards++
			if c.ChangesetID != res.Committed.ID || c.CommittedBy != "zhangsan" || len(c.FilePaths) != 2 {
				t.Fatal(c)
			}
		}
	}
	if cards != 1 {
		t.Fatal(cards)
	}
	req.ExpectedRevision, req.Paths = 4, nil
	discard, err := s.DiscardChangeset(ctx, req)
	if err != nil || discard.Pending != nil || discard.Session.Revision != res.Session.Revision+1 {
		t.Fatal(discard, err)
	}
}
