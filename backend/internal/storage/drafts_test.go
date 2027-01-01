package storage

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestDraftSnapshotGuards(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t, filepath.Join(t.TempDir(), "agent.db"))
	a := newTestAgentSession(t, s, "")
	r, _ := startTestAgentRun(t, s, a)
	base, _, err := s.CommitFileVersion(ctx, CommitVersionInput{WorkspaceID: "default", Path: "a", PathKey: "a", Operator: "lisi", SHA256: "base", SizeBytes: 4})
	if err != nil {
		t.Fatal(err)
	}
	in := DraftInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Operator: "lisi", Path: "a", Base: base, ExpectedVersion: 1, DraftSHA256: "first", DraftSizeBytes: 5}
	res, err := s.SaveAgentDraft(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.PendingID, in.PendingRevision = res.Pending.ID, res.Pending.Revision
	in.DraftSHA256 = "other"
	check := func(input DraftInput, want error) {
		t.Helper()
		if res, err := s.SaveAgentDraft(ctx, input); res.Changed || !errors.Is(err, want) {
			t.Fatal(res, err, want)
		}
	}
	in.ExpectedDraftSHA256 = "wrong"
	check(in, ErrChangesetRevisionMismatch)
	in.ExpectedDraftSHA256 = "first"
	in.PendingRevision++
	check(in, ErrChangesetRevisionMismatch)
	in.PendingRevision--
	for _, stmt := range []string{"size_bytes=9", "size_bytes=4,sha256='other'", "sha256='base',current_version=2", "current_version=1,deleted_at='now'"} {
		if _, err := s.db.Exec("UPDATE files SET " + stmt + " WHERE path_key='a'"); err != nil {
			t.Fatal(err)
		}
		for _, in.Delete = range []bool{false, true} {
			check(in, ErrDraftStale)
		}
	}
	snap, err := s.Changesets(ctx, "default", a.ID, "", false)
	if err != nil || snap.Pending.Revision != in.PendingRevision || snap.Pending.Items[0].DraftSHA256 != "first" {
		t.Fatal(snap, err)
	}
}
