package filesvc

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func batchFixture(t *testing.T) (*Service, string, storage.ReviewInput) {
	t.Helper()
	s, dir, store := setupTestService(t)
	ctx := t.Context()
	for p, content := range map[string]string{"b.txt": "original", "c.bin": "\x00raw"} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := store.CreateAgentSession(ctx, storage.CreateAgentSessionInput{
		WorkspaceID: "default", Operator: "lisi", ChannelID: "general",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, r, _, err := store.StartAgentRun(ctx, storage.StartAgentRunInput{
		WorkspaceID: "default", SessionID: a.ID, Operator: "lisi",
	})
	if err != nil {
		t.Fatal(err)
	}
	in := storage.DraftInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Operator: "lisi"}
	for _, name := range []string{"a/deep/one.md", "B.txt", "c.bin", "d.txt"} {
		base, err := s.InspectForAgent(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if name == "B.txt" && base.Path != "b.txt" {
			t.Fatal("未取得真实磁盘拼写", base)
		}
		in.Path, in.Base, in.ExpectedVersion = base.Path, base, base.CurrentVersion
		in.Delete = name == "c.bin"
		in.DraftSHA256, in.MimeType, in.DraftSizeBytes = "", "", 0
		if !in.Delete {
			in.DraftSHA256, in.MimeType, err = s.PutAgentText(name, "new")
			if err != nil {
				t.Fatal(err)
			}
			in.DraftSizeBytes = 3
		}
		res, err := store.SaveAgentDraft(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		in.PendingID, in.PendingRevision = res.Pending.ID, res.Pending.Revision
	}
	if _, err := store.FinishAgentRun(ctx, storage.FinishAgentRunInput{
		WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	return s, dir, storage.ReviewInput{
		WorkspaceID: "default", SessionID: a.ID, Operator: "lisi",
		ChangesetID: in.PendingID, ExpectedRevision: in.PendingRevision,
	}
}

func assertBatchFilesRestored(t *testing.T, s *Service, dir string) {
	t.Helper()
	for _, p := range []string{"a", "d.txt"} {
		if _, err := os.Stat(filepath.Join(dir, p)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("本批新文件或空目录残留", p, err)
		}
	}
	for p, original := range map[string]string{"b.txt": "original", "c.bin": "\x00raw"} {
		if data, err := os.ReadFile(filepath.Join(dir, p)); err != nil || string(data) != original {
			t.Fatal("原文未恢复", p, data, err)
		}
		rec, err := s.store.GetFileByPathKey(t.Context(), "default", p)
		if err != nil || rec.CurrentVersion != 1 || rec.DeletedAt != "" {
			t.Fatal(rec, err)
		}
	}
	msgs, _, err := s.store.ListMessages(t.Context(), "default", "general", nil, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.ChangesetCard != nil {
			t.Fatal(m)
		}
	}
}

func assertRestored(t *testing.T, s *Service, dir string, in storage.ReviewInput) {
	t.Helper()
	assertBatchFilesRestored(t, s, dir)
	snap, err := s.store.Changesets(t.Context(), "default", in.SessionID, "", true)
	if err != nil || snap.Pending == nil || snap.Pending.Revision != 4 || snap.Session.PendingChangeCount != 4 || len(snap.History) != 0 {
		t.Fatal(snap, err)
	}
}

func TestBatchFailureAtEveryWrite(t *testing.T) {
	for step := 1; step <= 4; step++ {
		t.Run(fmt.Sprintf("disk%d", step), func(t *testing.T) {
			s, dir, in := batchFixture(t)
			injected := errors.New("模拟磁盘故障")
			_, err := s.applyAgentBatch(t.Context(), in, func(n int) error {
				if n == step {
					return injected
				}
				return nil
			})
			if !errors.Is(err, injected) {
				t.Fatal(err)
			}
			assertRestored(t, s, dir, in)
		})
	}
	for n, event := range []string{
		"INSERT ON files WHEN NEW.path_key='a/deep/one.md'",
		"INSERT ON file_versions WHEN NEW.version=2",
		"UPDATE ON files WHEN NEW.deleted_at IS NOT NULL",
		"INSERT ON files WHEN NEW.path_key='d.txt'",
		"UPDATE ON agent_changeset_items",
		"INSERT ON messages WHEN NEW.changeset_id IS NOT NULL",
	} {
		t.Run(fmt.Sprintf("db%d", n), func(t *testing.T) {
			s, dir, in := batchFixture(t)
			db, err := sql.Open("sqlite", filepath.Join(filepath.Dir(filepath.Dir(dir)), "data", "codo.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec("CREATE TRIGGER stop_write BEFORE " + event + " BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
				t.Fatal(err)
			}
			steps := 0
			_, err = s.applyAgentBatch(t.Context(), in, func(n int) error { steps = n; return nil })
			if err == nil || steps != 4 {
				t.Fatal("预期最终事务失败", steps, err)
			}
			assertRestored(t, s, dir, in)
		})
	}
}

func TestBatchConcurrentHandoffRollsBack(t *testing.T) {
	for _, operator := range []string{"lisi", "zhangsan"} {
		t.Run(operator, func(t *testing.T) {
			s, dir, in := batchFixture(t)
			ctx := t.Context()
			in.Operator = operator
			want := storage.ErrForbiddenChangesetAction
			if operator == "zhangsan" {
				want = storage.ErrChangesetRevisionMismatch // owner 仍有权限，但会话版本已经变化
			}
			_, err := s.applyAgentBatch(ctx, in, func(step int) error {
				if step != 4 {
					return nil
				}
				done := make(chan error, 1)
				go func() {
					_, err := s.store.DirectHandoff(ctx, storage.DirectHandoffInput{
						WorkspaceID: "default", SessionID: in.SessionID, Operator: "lisi", Mode: "transfer", TargetMemberID: "wangwu",
					})
					done <- err
				}()
				return <-done
			})
			if !errors.Is(err, want) {
				t.Fatal(err)
			}
			assertRestored(t, s, dir, in)
		})
	}
}

func TestBatchConflictCollectsAllAndArchivesExternalEdit(t *testing.T) {
	s, dir, in := batchFixture(t)
	for name, content := range map[string]string{"a": "blocked", "b.txt": "external", "d.txt": "occupied"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(dir, "c.bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "c.bin"), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := s.ApplyAgentBatch(t.Context(), in)
	var conflict *BatchConflictError
	if !errors.As(err, &conflict) || len(conflict.Conflicts) != 4 {
		t.Fatal(conflict, err)
	}
	for n, reason := range []string{"path_conflict", "version_mismatch", "path_conflict", "already_exists"} {
		if conflict.Conflicts[n].Reason != reason {
			t.Fatal(conflict.Conflicts)
		}
	}
	versions, err := s.ListVersions(t.Context(), "b.txt")
	if err != nil || versions.CurrentVersion != 2 || versions.Versions[0].Source != "external" {
		t.Fatal(versions, err)
	}
	snap, err := s.store.Changesets(t.Context(), "default", in.SessionID, "", true)
	if err != nil || len(snap.History) != 0 || snap.Session.PendingChangeCount != 4 {
		t.Fatal(snap, err)
	}
}

func TestBatchSuccessAndHistory(t *testing.T) {
	s, dir, in := batchFixture(t)
	res, err := s.ApplyAgentBatch(t.Context(), in)
	if err != nil || res.Pending != nil || res.Committed.ID != in.ChangesetID || len(res.AppliedFiles) != 4 {
		t.Fatal(res, err)
	}
	for n, action := range []string{"created", "updated", "deleted", "created"} {
		f := res.AppliedFiles[n]
		if f.Action != action || f.Version != res.Committed.Items[n].AppliedVersion {
			t.Fatal(f)
		}
		if action == "deleted" {
			if _, err := os.Stat(filepath.Join(dir, f.Path)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			rec, v, err := s.store.GetFileVersion(t.Context(), "default", f.Path, 1)
			if err != nil || rec.DeletedAt == "" || v.SHA256 == "" || f.Version != 1 {
				t.Fatal(rec, v, err)
			}
			continue
		}
		versions, err := s.ListVersions(t.Context(), f.Path)
		if err != nil || versions.Versions[0].Source != "agent" || versions.Versions[0].CreatedBy != "lisi" {
			t.Fatal(versions, err)
		}
	}
	if _, err := s.ApplyAgentBatch(t.Context(), in); !errors.Is(err, storage.ErrChangesetNotPending) {
		t.Fatal(err)
	}
}

func TestBatchRollbackPreservesExternalReplacement(t *testing.T) {
	s, dir, in := batchFixture(t)
	target := filepath.Join(dir, "b.txt")
	_, err := s.applyAgentBatch(t.Context(), in, func(step int) error {
		if step == 2 {
			if err := os.WriteFile(target, []byte("external"), 0600); err != nil {
				return err
			}
			return errors.New("模拟失败")
		}
		return nil
	})
	if err == nil {
		t.Fatal("期望失败")
	}
	if body, err := os.ReadFile(target); err != nil || string(body) != "external" {
		t.Fatal(body, err)
	}
}
func TestBatchCorruptSnapshotAndRealWriteFailure(t *testing.T) {
	for _, source := range []string{"draft", "base"} {
		t.Run(source, func(t *testing.T) {
			s, dir, in := batchFixture(t)
			plan, err := s.store.PrecheckReview(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			digest := plan.Items[0].DraftSHA256
			if source == "base" {
				digest = plan.Items[2].BaseSHA256
			}
			obj := filepath.Join(filepath.Dir(filepath.Dir(dir)), "data", "objects", "default", digest[:2], digest)
			if err := os.WriteFile(obj, []byte("bad"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err = s.applyAgentBatch(t.Context(), in, func(int) error {
				t.Fatal("快照预验失败时不应落盘")
				return nil
			})
			if !errors.Is(err, errSnapshot) {
				t.Fatal(err)
			}
			assertRestored(t, s, dir, in)
		})
	}
	t.Run("末项被外部抢先创建", func(t *testing.T) {
		s, dir, in := batchFixture(t)
		target := filepath.Join(dir, "d.txt")
		_, err := s.applyAgentBatch(t.Context(), in, func(step int) error {
			if step == 3 {
				return os.WriteFile(target, []byte("external"), 0600)
			}
			return nil
		})
		if !errors.Is(err, os.ErrExist) {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(target); err != nil || string(data) != "external" {
			t.Fatal(data, err)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		assertRestored(t, s, dir, in)
	})
}

func TestBatchConcurrentDiscardAndDelete(t *testing.T) {
	s, dir, in := batchFixture(t)
	ctx := t.Context()
	var deleted bool
	_, err := s.applyAgentBatch(ctx, in, func(step int) error {
		if step != 4 {
			return nil
		}
		// 四个文件已落盘，在最终事务前让另一名操作者丢弃全部草稿并软删。
		done := make(chan error, 1)
		go func() {
			review := in
			review.Operator = "zhangsan"
			discard, err := s.store.DiscardChangeset(ctx, review)
			if err == nil {
				_, err = s.store.ChangeAgentSession(ctx, storage.SessionChangeInput{
					WorkspaceID: in.WorkspaceID, SessionID: in.SessionID, Operator: review.Operator,
					ExpectedRevision: discard.Session.Revision, Action: storage.DeleteSession,
				})
			}
			done <- err
		}()
		err := <-done
		deleted = err == nil
		return err
	})
	if !deleted || !errors.Is(err, storage.ErrAgentSessionNotFound) {
		t.Fatal(deleted, err)
	}
	assertBatchFilesRestored(t, s, dir)
	if _, err = s.store.GetAgentSession(ctx, "default", in.SessionID); err != storage.ErrAgentSessionNotFound {
		t.Fatal(err)
	}
	for _, key := range []string{"a/deep/one.md", "d.txt"} {
		if _, err := s.store.GetFileByPathKey(ctx, "default", key); err != storage.ErrFileNotFound {
			t.Fatal(key, err)
		}
	}
}
