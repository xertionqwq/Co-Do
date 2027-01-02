package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func sessionAction(a storage.AgentSessionRecord) SessionActionInput {
	return SessionActionInput{SessionID: a.ID, Operator: a.ControllerID, ExpectedRevision: a.Revision}
}

func TestSessionRenameValidationAndReservationFailures(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := setup(t, NewMockClient(), Options{})
	in := sessionAction(f.session)
	f.reads.lookup(in.SessionID, "x", true)
	before := len(f.hub.snapshot())
	for _, title := range []string{"", "　 ", "\t开头", "末尾\n", "中\x00间", "\u0085标题", "\xff", strings.Repeat("🙂", 65)} {
		if _, err := f.RenameSession(ctx, RenameSessionInput{in, title}); err != ErrInvalidTitle {
			t.Fatal(title, err)
		}
	}
	for _, raw := range []string{`{"title":"\ud800"}`, `{"title":"\udc00"}`, `{"title":"a","title":"b"}`, "{\"title\":\"\xff\"}"} {
		var input RenameSessionInput
		if err := json.Unmarshal([]byte(raw), &input); err == nil {
			t.Fatal(raw)
		}
	}
	for _, tc := range []struct {
		op   string
		rev  int
		want error
	}{
		{"lisi", 1, ErrForbiddenSessionAction}, {"nobody", 1, ErrInvalidOperator}, {"zhangsan", 0, ErrInvalidRevision}, {"zhangsan", 2, ErrSnapshotChanged},
	} {
		if _, err := f.ArchiveSession(ctx, SessionActionInput{in.SessionID, tc.op, tc.rev}); err != tc.want {
			t.Fatal(err)
		}
	}
	out, err := f.RenameSession(ctx, RenameSessionInput{in, "  " + f.session.Title + " "})
	if err != nil || out.Changed || out.Session != f.session || len(f.hub.snapshot()) != before {
		t.Fatal(out, err)
	}
	title := strings.Repeat("🙂", 64)
	out, err = f.RenameSession(ctx, RenameSessionInput{in, "　" + title + " "})
	if err != nil || !out.Changed || out.Session.Title != title || f.reads.lookup(in.SessionID, "x", false) == nil {
		t.Fatal(out, err)
	}
	if len(f.starting) != 0 || len(f.activeRuns) != 0 {
		t.Fatal("占位或运行未释放")
	}
	if err = f.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = f.DeleteSession(ctx, SessionActionInput{}); err != ErrServiceClosing {
		t.Fatal(err)
	}
}

// reserve 等待已有占位时才会读取 Done，借此确认并发请求已进入等待分支。
type reservationWait struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (w *reservationWait) Done() <-chan struct{} {
	w.once.Do(func() { close(w.waiting) })
	return w.Context.Done()
}

func waitLifecycle[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("等待会话同步点超时")
	}
	var zero T
	return zero
}

func TestLifecycleWaitsForModelResolution(t *testing.T) {
	for _, mode := range []string{"启动与归档", "压缩与删除"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			compact := mode == "压缩与删除"
			entered, finish := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(finish) })
			defer unblock()
			client := scriptedModel(func(ctx context.Context, r ChatRequest, _ func(StreamDelta)) (ChatResult, error) {
				if r.Purpose == "compaction" || !compact {
					close(entered)
					select {
					case <-finish:
					case <-ctx.Done():
					}
					return ChatResult{Content: testSummary}, nil
				}
				return ChatResult{Content: "历史回复"}, nil
			})
			f := setup(t, client, Options{})
			if compact {
				f.wait(t, f.start(t, "历史"), "completed")
				f.wg.Wait()
			}
			snapshot, err := f.store.GetAgentSession(ctx, "default", f.session.ID)
			if err != nil {
				t.Fatal(err)
			}
			in := sessionAction(snapshot)
			paused := &oncePaused{ModelResolver: f.resolver, entered: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(paused.release) })
			defer release()
			f.resolver = paused
			started := make(chan error, 1)
			go func() {
				if compact {
					_, err := f.CompactSession(ctx, CompactSessionInput{SessionID: in.SessionID, Operator: in.Operator})
					started <- err
				} else {
					_, _, err := f.StartRun(ctx, StartRunInput{SessionID: in.SessionID, Operator: in.Operator, Prompt: "启动"})
					started <- err
				}
			}()
			waitLifecycle(t, paused.entered)
			op := f.ArchiveSession
			if compact {
				op = f.DeleteSession
			}
			w := &reservationWait{Context: ctx, waiting: make(chan struct{})}
			result := make(chan error, 1)
			go func() { _, e := op(w, in); result <- e }()
			waitLifecycle(t, w.waiting)
			release()
			waitLifecycle(t, entered)
			if err := waitLifecycle(t, result); err != ErrSnapshotChanged {
				t.Fatal(err)
			}
			current, err := f.store.GetAgentSession(ctx, "default", in.SessionID)
			if err != nil || current.Status != "running" || current.ArchivedAt != "" {
				t.Fatal(current, err)
			}
			if _, err = op(ctx, sessionAction(current)); err != ErrRunInProgress {
				t.Fatal(err)
			}
			unblock()
			if err = waitLifecycle(t, started); err != nil {
				t.Fatal(err)
			}
			f.wg.Wait()
			current, err = f.store.GetAgentSession(ctx, "default", in.SessionID)
			if err != nil || current.Status != "idle" || current.ArchivedAt != "" || current.LastRunStatus != "completed" {
				t.Fatal(current, err)
			}
			if len(f.hub.matching("agent.session.updated"))+len(f.hub.matching("agent.session.deleted")) != 0 {
				t.Fatal("冲突请求不应广播")
			}
		})
	}
}

type pausedBroadcast struct {
	*recordingHub
	entered, release chan struct{}
}

func (h pausedBroadcast) Broadcast(kind string, payload any) {
	h.recordingHub.Broadcast(kind, payload)
	close(h.entered)
	<-h.release
}

func TestLifecycleCompetingChanges(t *testing.T) {
	for _, mode := range []string{"归档先提交", "删除先提交", "停机中断等待"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, NewMockClient(), Options{})
			ctx := t.Context()
			in := sessionAction(f.session)
			f.reads.lookup(in.SessionID, "a", true)
			f.reads.lookup("other", "a", true)
			h := pausedBroadcast{f.hub, make(chan struct{}), make(chan struct{})}
			release := sync.OnceFunc(func() { close(h.release) })
			defer release()
			f.broadcaster = h
			first, second, want := f.ArchiveSession, f.DeleteSession, ErrSnapshotChanged
			if mode == "删除先提交" {
				first, second, want = second, first, ErrSessionNotFound
			}
			done := make(chan error, 1)
			go func() { _, err := first(ctx, in); done <- err }()
			waitLifecycle(t, h.entered)
			f.lifecycleMu.Lock()
			reserved := f.starting[in.SessionID] != nil && len(f.activeRuns) == 0
			f.lifecycleMu.Unlock()
			if !reserved || f.reads.lookup(in.SessionID, "a", false) != nil || f.reads.lookup("other", "a", false) == nil {
				t.Fatal("广播时占位或缓存异常")
			}
			got, err := f.store.GetAgentSession(ctx, "default", in.SessionID)
			if mode == "删除先提交" {
				if err != ErrSessionNotFound {
					t.Fatal(got, err)
				}
			} else if err != nil || got.Revision != 2 || got.ArchivedAt == "" {
				t.Fatal(got, err)
			}
			w := &reservationWait{Context: ctx, waiting: make(chan struct{})}
			competing := make(chan error, 1)
			go func() { _, err := second(w, in); competing <- err }()
			waitLifecycle(t, w.waiting)
			if mode == "停机中断等待" {
				closed := make(chan error, 1)
				go func() { closed <- f.Close(ctx) }()
				if err := waitLifecycle(t, competing); err != ErrServiceClosing {
					t.Fatal(err)
				}
				select {
				case <-closed:
					t.Fatal("占位尚未释放就结束停机")
				default:
				}
				release()
				if err := waitLifecycle(t, closed); err != nil {
					t.Fatal(err)
				}
			} else {
				release()
				if err := waitLifecycle(t, competing); err != want {
					t.Fatal(err)
				}
			}
			if err := waitLifecycle(t, done); err != nil {
				t.Fatal(err)
			}
			if len(f.hub.snapshot()) != 2 || len(f.starting) != 0 {
				t.Fatal(f.hub.snapshot())
			}
		})
	}
}

func TestArchivedReplayDiffAndRestore(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	ctx := t.Context()
	r := f.draftRun(t)
	if err := f.change(t, r, "new.txt", 0, "保留正文"); err != nil {
		t.Fatal(err)
	}
	f.finishDraft(t, r)
	c := f.commitPending(t)
	id := c.Session.ID
	arch, err := f.ArchiveSession(ctx, sessionAction(c.Session))
	if err != nil {
		t.Fatal(err)
	}
	diff, err := f.ChangesetDiff(ctx, id, c.Committed.ID, "new.txt")
	if err != nil || len(diff.Hunks) == 0 || diff.ChangesetStatus != "committed" {
		t.Fatal(diff, err)
	}
	if _, err = f.CancelRun(ctx, r.ID, "zhangsan"); err != ErrSessionArchived {
		t.Fatal(err)
	}
	if _, err = f.CompactSession(ctx, CompactSessionInput{SessionID: id, Operator: "zhangsan"}); err != ErrSessionArchived {
		t.Fatal(err)
	}
	old := sessionAction(arch.Session)
	f.reads.lookup(id, "x", true)
	restored, err := f.RestoreSession(ctx, old)
	if err != nil || restored.Session.ArchivedAt != "" || f.reads.lookup(id, "x", false) == nil {
		t.Fatal(restored, err)
	}
	if _, err = f.DeleteSession(ctx, old); err != ErrSnapshotChanged || len(f.hub.matching("agent.session.deleted")) != 0 {
		t.Fatal(err)
	}
	if _, err = f.DeleteSession(ctx, sessionAction(restored.Session)); err != nil {
		t.Fatal(err)
	}
	if _, err = f.ChangesetDiff(ctx, id, c.Committed.ID, "new.txt"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatal(err)
	}
	item := c.Committed.Items[0]
	if data, err := f.files.AgentSnapshot(item.DraftSHA256, item.DraftSizeBytes); err != nil || string(data) != "保留正文" {
		t.Fatal(string(data), err)
	}
}

func TestLifecycleEmptyCompactionAndCanceledWait(t *testing.T) {
	f := setup(t, NewMockClient(), Options{RequireConfigured: true})
	ctx := t.Context()
	in := sessionAction(f.session)
	if err := f.reserve(ctx, in.SessionID); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := f.DeleteSession(canceled, in)
	f.releaseStarting(in.SessionID)
	f.wg.Done()
	if err != context.Canceled {
		t.Fatal(err)
	}
	out, err := f.ArchiveSession(ctx, in)
	if err != nil || out.SupersededHandoffIDs == nil || out.SupersededHandoffRequesters == nil {
		t.Fatal(out, err)
	}
	compact := CompactSessionInput{SessionID: in.SessionID, Operator: in.Operator}
	if _, err := f.CompactSession(ctx, compact); err != ErrSessionArchived {
		t.Fatal(err)
	}
	if _, err := f.DeleteSession(ctx, sessionAction(out.Session)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.CompactSession(ctx, compact); err != ErrSessionNotFound {
		t.Fatal(err)
	}
	closeService(t, f.Service)
}
