package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func (f *fixture) draftRun(t *testing.T) storage.AgentRunRecord {
	t.Helper()
	_, r, _, err := f.store.StartAgentRun(t.Context(), storage.StartAgentRunInput{
		WorkspaceID: DefaultWorkspaceID, SessionID: f.session.ID, Operator: "zhangsan", Prompt: "草稿",
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *fixture) finishDraft(t *testing.T, r storage.AgentRunRecord) {
	t.Helper()
	res, err := f.store.FinishAgentRun(t.Context(), storage.FinishAgentRunInput{
		WorkspaceID: DefaultWorkspaceID, SessionID: r.SessionID, RunID: r.ID, Status: "completed",
	})
	if err != nil || !res.Updated {
		t.Fatal(res, err)
	}
}

func (f *fixture) pendingInput(t *testing.T) storage.ReviewInput {
	t.Helper()
	snap, err := f.ListChangesets(t.Context(), f.session.ID)
	if err != nil || snap.Pending == nil {
		t.Fatalf("缺少待审草稿 %+v %v", snap, err)
	}
	return storage.ReviewInput{SessionID: f.session.ID, ChangesetID: snap.Pending.ID, Operator: "zhangsan", ExpectedRevision: snap.Pending.Revision}
}

func (f *fixture) commitPending(t *testing.T) storage.CommitResult {
	t.Helper()
	res, err := f.CommitChangeset(t.Context(), f.pendingInput(t))
	if err != nil || res.Pending != nil {
		t.Fatal(res, err)
	}
	return res
}

func (f *fixture) change(t *testing.T, r storage.AgentRunRecord, name string, version int, content ...string) error {
	t.Helper()
	args := map[string]any{"path": name, "expectedVersion": version}
	tool := "delete_file"
	if len(content) != 0 {
		tool, args["content"] = "write_file", content[0]
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.executeTool(t.Context(), r.SessionID, r.ID, r.TriggeredBy, ToolCall{Name: tool, Arguments: string(raw)})
	return err
}

func TestOverlayIsolationAndStaleRead(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	ctx := t.Context()
	fs := f.files.(*filesvc.Service)
	if _, _, err := fs.SaveText(ctx, filesvc.SaveTextInput{Path: "docs/temp.txt", Content: "临时原文"}); err != nil {
		t.Fatal(err)
	}
	other, err := f.CreateSession(ctx, CreateSessionInput{Operator: "lisi"})
	if err != nil {
		t.Fatal(err)
	}
	f.wait(t, f.start(t, "生成多文件变更集和报告，草稿审查"), "completed")
	started := f.hub.matching("agent.run.started")
	if len(started) != 1 || started[0]["session"].(storage.AgentSessionRecord).Revision != 2 {
		t.Fatal(started)
	}
	list, err := f.listFiles(ctx, f.session.ID)
	if err != nil || !strings.Contains(list, "docs/summary.md [草稿: 新增]") ||
		!strings.Contains(list, "README.md [草稿: 已修改]") || strings.Contains(list, "temp.txt") {
		t.Fatal(list, err)
	}
	hits, err := f.searchFiles(ctx, f.session.ID, "协作摘要", 30)
	if err != nil || !strings.Contains(hits, "README.md:") || !strings.Contains(hits, "docs/summary.md:") {
		t.Fatal(hits, err)
	}
	if _, err := f.readFile(ctx, f.session.ID, "docs/temp.txt", 1, 10); !errors.Is(err, storage.ErrDraftAlreadyDeleted) {
		t.Fatal(err)
	}
	others, err := f.listFiles(ctx, other.ID)
	if err != nil || strings.Contains(others, "summary") || !strings.Contains(others, "docs/temp.txt") {
		t.Fatal(others, err)
	}
	updates := f.hub.matching("agent.changeset.updated")
	for idx, frame := range updates {
		a := frame["session"].(storage.AgentSessionRecord)
		if frame["reason"] != "draft_updated" || a.Revision != idx+3 || a.PendingChangeCount != idx+1 {
			t.Fatal(frame)
		}
	}
	if len(f.hub.matching("file.changed")) != 0 || len(updates) != 3 {
		t.Fatal("草稿广播或隔离异常")
	}
	if _, _, err := fs.SaveText(ctx, filesvc.SaveTextInput{
		Path: "README.md", Content: "成员更新", Operator: "lisi", ExpectedVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	read, err := f.readFile(ctx, f.session.ID, "readme.md", 1, 20)
	if err != nil || !strings.HasPrefix(read, "version: v1 (draft; stale, main is v2)\n主目录已更新") {
		t.Fatal(read, err)
	}
	in := f.pendingInput(t)
	d, err := f.ChangesetDiff(ctx, in.SessionID, in.ChangesetID, "ReadMe.md")
	if err != nil || !d.Item.Stale || d.Item.CurrentUpdatedBy != "lisi" || d.AddedLines == 0 || len(d.Hunks) == 0 {
		t.Fatal(d, err)
	}
	in.Paths = []string{"DOCS/TEMP.TXT", "docs/summary.md"}
	res, err := f.CommitChangeset(ctx, in)
	if err != nil || res.Pending == nil || res.Pending.StaleCount != 1 || res.Pending.Revision != in.ExpectedRevision+1 ||
		res.Committed.ID == in.ChangesetID || res.Committed.DeletedCount != 1 || res.Committed.AddedCount != 1 ||
		res.SummaryMessage == nil || res.SummaryMessage.ChangesetCard.ChangesetID != res.Committed.ID {
		t.Fatal(res, err)
	}
	frames := f.hub.matching("agent.changeset.updated")
	if len(frames) != 4 || frames[3]["reason"] != "partial_committed" || len(f.hub.matching("file.changed")) != 2 {
		t.Fatal(frames)
	}
	cards := 0
	for _, frame := range f.hub.matching("message.created") {
		m := frame["message"].(storage.MessageRecord)
		if m.ChangesetCard != nil && m.ChangesetCard.ChangesetID == res.Committed.ID {
			cards++
		}
	}
	if cards != 1 {
		t.Fatal("合入卡片广播数量异常", cards)
	}
	if err := os.Remove(filepath.Join(f.dir, "README.md")); err != nil {
		t.Fatal(err)
	}
	read, err = f.readFile(ctx, f.session.ID, "README.md", 1, 20)
	if err != nil || !strings.Contains(read, "stale, main is v0") || !strings.Contains(read, "协作摘要") {
		t.Fatal(read, err)
	}
	in = f.pendingInput(t)
	if discarded, err := f.DiscardChangeset(ctx, in); err != nil || discarded.Pending != nil || discarded.Session.PendingChangeCount != 0 {
		t.Fatal(discarded, err)
	}
}

func TestDraftReductionAndTombstoneGuards(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	ctx := t.Context()
	if err := os.WriteFile(filepath.Join(f.dir, "data.bin"), []byte("a\x00b"), 0600); err != nil {
		t.Fatal(err)
	}
	r := f.draftRun(t)
	mustChange := func(name string, version int, body ...string) {
		t.Helper()
		if err := f.change(t, r, name, version, body...); err != nil {
			t.Fatal(name, err)
		}
	}
	mustChange("folder/new", 0, "one")
	if err := f.change(t, r, "Folder", 0, "two"); !errors.Is(err, storage.ErrDraftPathConflict) {
		t.Fatal(err)
	}
	mustChange("folder/new", 0)
	mustChange("README.md", 1, "共享资料甲\n第二行")
	if snap, err := f.ListChangesets(ctx, f.session.ID); err != nil || snap.Pending != nil || snap.Session.Revision != 4 {
		t.Fatal(snap, err)
	}
	mustChange("readme.md", 1, "中间稿")
	mustChange("README.md", 1)
	if f.change(t, r, "README.md", 0, "重写") == nil || f.change(t, r, "README.md/sub", 0, "子项") == nil {
		t.Fatal("墓碑版本或父路径未拦截")
	}
	mustChange("README.md", 1, "恢复为修改")
	mustChange("README.md", 1, "共享资料甲\n第二行")
	mustChange("data.bin", 1)
	if err := f.change(t, r, "data.bin", 1, "文本"); !errors.Is(err, filesvc.ErrBinaryFile) {
		t.Fatal(err)
	}
	if f.change(t, r, "data.bin", 1) == nil || f.change(t, r, "missing", 0) == nil {
		t.Fatal("重复删除或删除不存在文件应失败")
	}
	in := f.pendingInput(t)
	d, err := f.ChangesetDiff(ctx, in.SessionID, in.ChangesetID, "data.bin")
	if err != nil || !d.IsBinary || len(d.Hunks) != 0 || d.Item.Action != "delete" {
		t.Fatal(d, err)
	}
	f.finishDraft(t, r)
	if err := f.change(t, r, "late", 0, "迟到"); !errors.Is(err, storage.ErrAgentRunNotFound) {
		t.Fatal(err)
	}
	in.Paths = []string{"data.bin"}
	out, err := f.DiscardChangeset(ctx, in)
	if err != nil || out.Pending != nil || len(out.DiscardedPaths) != 1 {
		t.Fatal(out, err)
	}
	if data, err := os.ReadFile(filepath.Join(f.dir, "data.bin")); err != nil || string(data) != "a\x00b" {
		t.Fatal(data, err)
	}
}

func TestBoundedLineDiff(t *testing.T) {
	old := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\n"
	var d ChangesetDiff
	d.compare(old, "A\nb\nc\nd\ne\nf\ng\nh\ni\nj\nK\n", true)
	if d.AddedLines != 2 || d.DeletedLines != 2 || len(d.Hunks) != 2 ||
		d.Hunks[0].OldLines != 4 || d.Hunks[1].NewStart != 8 || d.Hunks[0].Lines[0].Type != "del" {
		t.Fatal(d)
	}
	for _, n := range []int{1500, 4001} {
		d = ChangesetDiff{}
		next := strings.Repeat("b\n", n)
		if n == 4001 {
			next = ""
		}
		d.compare(strings.Repeat("a\n", n), next, true)
		if !d.Truncated || d.TruncatedReason == "" || len(d.Hunks) != 0 {
			t.Fatal(d)
		}
	}
	s := &Service{}
	if !s.itemDiff(storage.AgentChangesetItem{BaseSizeBytes: filesvc.MaxAgentTextBytes + 1}, true).Truncated {
		t.Fatal("未限制单侧体积")
	}
	d = ChangesetDiff{}
	d.compare("", "one\ntwo\n", true)
	if len(d.Hunks) != 1 || d.Hunks[0].OldStart != 0 || d.Hunks[0].NewStart != 1 || d.AddedLines != 2 {
		t.Fatal(d)
	}
}

func TestChangesetMock(t *testing.T) {
	for _, source := range []string{"共享资料甲\n第二行", "a: b\r\n\r\n2: range: x\r\n", "第一行\n\n", ""} {
		f := setup(t, NewMockClient(), Options{})
		if err := os.WriteFile(filepath.Join(f.dir, "README.md"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		// 先生成笔记，让第二轮走跨轮去重和可见历史回溯。
		f.wait(t, f.start(t, "生成笔记"), "completed")
		r := f.wait(t, f.start(t, "生成变更集"), "completed")
		results := toolResults(t, f, r, true, true, true, true)
		if !strings.Contains(results[1].Content, dedupMessage) {
			t.Fatal(results)
		}
		snap, err := f.ListChangesets(t.Context(), r.SessionID)
		if err != nil || snap.Pending == nil {
			t.Fatal(err)
		}
		found := false
		for _, item := range snap.Pending.Items {
			if item.Path != "README.md" {
				continue
			}
			found = true
			body, err := f.files.AgentSnapshot(item.DraftSHA256, item.DraftSizeBytes)
			if err != nil || string(body) != source+"\n\n[协作摘要](docs/summary.md)\n" {
				t.Fatalf("草稿被污染 %q %v", body, err)
			}
		}
		if !found {
			t.Fatal("缺少 README 草稿")
		}
	}
}

func TestReviewInvalidatesSelectedPaths(t *testing.T) {
	f := setup(t, steps([]ToolCall{writeCall("a.txt", "a", 0), writeCall("b.txt", "b", 0)}), Options{})
	r := f.wait(t, f.start(t, "创建草稿"), "completed")
	has := func(path string) bool {
		f.reads.mu.Lock()
		defer f.reads.mu.Unlock()
		return f.reads.lookup(r.SessionID, path, false) != nil
	}
	if !has("a.txt") || !has("b.txt") {
		t.Fatal("缺少写入证据")
	}
	in := f.pendingInput(t)
	in.Paths = []string{"A.TXT"}
	if _, err := f.CommitChangeset(t.Context(), in); err != nil || has("a.txt") || !has("b.txt") {
		t.Fatal(err)
	}
	if _, err := f.DiscardChangeset(t.Context(), f.pendingInput(t)); err != nil || has("b.txt") {
		t.Fatal(err)
	}
}
