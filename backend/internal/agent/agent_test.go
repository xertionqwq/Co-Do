package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/objects"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type recordingHub struct {
	mu       sync.Mutex
	frames   []frame
	finished chan storage.AgentRunRecord
	delta    chan struct{}
}

type frame struct {
	kind string
	data map[string]any
}

func (h *recordingHub) Broadcast(kind string, payload any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	data := payload.(map[string]any)
	h.frames = append(h.frames, frame{kind, data})
	switch kind {
	case "agent.run.finished":
		h.finished <- data["run"].(storage.AgentRunRecord)
	case "agent.delta":
		select {
		case h.delta <- struct{}{}:
		default:
		}
	}
}

func (h *recordingHub) snapshot() []frame {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]frame(nil), h.frames...)
}

func (h *recordingHub) matching(kind string) []map[string]any {
	var result []map[string]any
	for _, f := range h.snapshot() {
		if f.kind == kind {
			result = append(result, f.data)
		}
	}
	return result
}

type fixture struct {
	*Service
	hub     *recordingHub
	dir     string
	session storage.AgentSessionRecord
}

func setup(t *testing.T, client LLMClient, opts Options) *fixture {
	t.Helper()
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "workspace_data", "default")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("共享资料甲\n第二行"), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(filepath.Join(tmp, "data", "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	obj, err := objects.New(filepath.Join(tmp, "data", "objects"))
	if err != nil {
		t.Fatal(err)
	}
	hub := &recordingHub{finished: make(chan storage.AgentRunRecord, 16), delta: make(chan struct{}, 1)}
	s := NewService(store, filesvc.New(dir, store, obj), hub, client, opts)
	t.Cleanup(func() { closeService(t, s) })
	session, err := s.CreateSession(t.Context(), CreateSessionInput{Operator: "zhangsan", ChannelID: "general"})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{Service: s, hub: hub, dir: dir, session: session}
}

func closeService(t *testing.T, s *Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Error(err)
	}
}

func (f *fixture) start(t *testing.T, prompt string) storage.AgentRunRecord {
	t.Helper()
	run, e, err := f.StartRun(t.Context(), StartRunInput{SessionID: f.session.ID, Operator: "zhangsan", Prompt: prompt})
	if err != nil || e.Kind != "user_message" || e.RunID != run.ID {
		t.Fatalf("启动失败：%+v，%+v，%v", run, e, err)
	}
	return run
}

func (f *fixture) wait(t *testing.T, run storage.AgentRunRecord, status string) storage.AgentRunRecord {
	t.Helper()
	select {
	case r := <-f.hub.finished:
		if r.ID != run.ID || r.Status != status {
			t.Fatalf("期望 %s 的状态为 %s，收到 %+v", run.ID, status, r)
		}
		return r
	case <-time.After(8 * time.Second):
		t.Fatal("未收到运行终态")
		return storage.AgentRunRecord{}
	}
}

func TestValidationAndConfiguration(t *testing.T) {
	ctx := t.Context()
	f := setup(t, NewMockClient(), Options{RequireConfigured: true})
	if f.session.Title != "新 Agent 会话" || len(f.hub.matching("agent.session.created")) != 1 {
		t.Fatal("默认标题或会话广播异常")
	}
	if _, err := f.CreateSession(ctx, CreateSessionInput{}); !errors.Is(err, ErrInvalidOperator) {
		t.Fatal(err)
	}
	if _, err := f.CreateSession(ctx, CreateSessionInput{Operator: "lisi", Title: strings.Repeat("字", 65)}); !errors.Is(err, ErrInvalidTitle) {
		t.Fatal(err)
	}
	in := StartRunInput{SessionID: f.session.ID, Operator: "zhangsan", Prompt: "测试"}
	if _, _, err := f.StartRun(ctx, in); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
	f.opts.RequireConfigured = false
	for _, prompt := range []string{"  ", strings.Repeat("字", 4001)} {
		in.Prompt = prompt
		if _, _, err := f.StartRun(ctx, in); !errors.Is(err, ErrInvalidPrompt) {
			t.Fatal(err)
		}
	}
	in.Prompt, in.Operator = "测试", ""
	if _, _, err := f.StartRun(ctx, in); !errors.Is(err, ErrInvalidOperator) {
		t.Fatal(err)
	}
	if _, err := f.CancelRun(ctx, "不存在", ""); !errors.Is(err, ErrInvalidOperator) {
		t.Fatal(err)
	}
	_, runs, events, _, err := f.GetSessionDetail(ctx, f.session.ID, 0, 10)
	if err != nil || len(runs)+len(events) != 0 {
		t.Fatal("校验失败时不应创建运行或事件")
	}
}

func TestConcurrentStartAndCancel(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	ctx, cancelRequest := context.WithCancel(t.Context())
	defer cancelRequest()
	in := StartRunInput{SessionID: f.session.ID, Operator: "zhangsan", Prompt: "slow-cancel"}
	type startResult struct {
		run storage.AgentRunRecord
		err error
	}
	results := make(chan startResult, 2)
	for range 2 {
		go func() {
			r, _, err := f.StartRun(ctx, in)
			results <- startResult{r, err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || !errors.Is(b.err, ErrRunInProgress) {
		t.Fatalf("并发启动缺少冲突：%v，%v", a.err, b.err)
	}
	cancelRequest()
	select {
	case <-f.hub.delta:
	case <-time.After(3 * time.Second):
		t.Fatal("请求结束后后台任务没有继续流式输出")
	}
	in.Operator = "lisi"
	if _, _, err := f.StartRun(t.Context(), in); !errors.Is(err, ErrNotSessionController) {
		t.Fatal(err)
	}
	if _, err := f.CancelRun(t.Context(), a.run.ID, "lisi"); !errors.Is(err, ErrNotSessionController) {
		t.Fatal(err)
	}
	if status, err := f.CancelRun(t.Context(), a.run.ID, "zhangsan"); err != nil || status != "running" {
		t.Fatal(status, err)
	}
	f.wait(t, a.run, "canceled")
	if status, err := f.CancelRun(t.Context(), a.run.ID, "zhangsan"); err != nil || status != "canceled" {
		t.Fatal(status, err)
	}
	closeService(t, f.Service)
	if len(f.hub.matching("message.created")) != 1 || len(f.hub.matching("agent.run.finished")) != 1 {
		t.Fatal("终态或群聊摘要数量异常")
	}
}

func TestCloseAndRecovery(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	ctx := t.Context()
	_, abandoned, _, err := f.store.StartAgentRun(ctx, storage.StartAgentRunInput{
		WorkspaceID: DefaultWorkspaceID, SessionID: f.session.ID, Operator: "zhangsan", Prompt: "上次任务",
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.RecoverInterruptedRuns(ctx); err != nil {
			t.Fatal(err)
		}
	}
	f.wait(t, abandoned, "failed")
	run := f.start(t, "慢速测试")
	closeService(t, f.Service)
	f.wait(t, run, "canceled")
	if _, _, err := f.StartRun(ctx, StartRunInput{SessionID: f.session.ID, Operator: "zhangsan", Prompt: "继续"}); !errors.Is(err, ErrServiceClosing) {
		t.Fatal(err)
	}
	session, runs, _, _, err := f.GetSessionDetail(ctx, f.session.ID, 0, 2)
	if err != nil || session.Status != "idle" || len(runs) != 2 || runs[1].Status != "canceled" ||
		len(f.hub.matching("message.created")) != 2 || len(f.hub.matching("agent.run.finished")) != 2 {
		t.Fatalf("停机未回收：%+v，%v", runs, err)
	}
}

func TestToolGuards(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	run := f.draftRun(t)
	call := func(name, raw string) (string, error) {
		return f.executeTool(t.Context(), f.session.ID, run.ID, "zhangsan", ToolCall{Name: name, Arguments: raw})
	}
	for _, path := range []string{".env", ".ENV.local", "keys/.envrc/private", ".EnVSecret", "a/secret.PEM", "a/b.key", "a.p12", "b.pfx",
		"keys/id_rsa.pub", "ID_ED25519.bak", ".Git/config", "a\\.env", "../secret.txt", "a/../README.md", "C:\\secret"} {
		for _, name := range []string{"read_file", "write_file", "delete_file"} {
			args := map[string]any{"path": path}
			if name == "delete_file" {
				args["expectedVersion"] = 1
			}
			if name == "write_file" {
				args["content"], args["expectedVersion"] = "不应写入", 0
			}
			raw, _ := json.Marshal(args)
			if _, err := call(name, string(raw)); err == nil {
				t.Fatalf("未拦截 %s %s", name, path)
			}
		}
	}
	if _, err := call("run_shell", "{}"); err == nil {
		t.Fatal("未拒绝未知工具")
	}
	for _, raw := range []string{"", "null", "[]", "{", "{}{}", `{"path":"a.txt","content":"x","expectedVersion":0} true`,
		`{"path":"a.txt","expectedVersion":0}`, `{"path":"a.txt","content":"x"}`,
		`{"path":"a.txt","content":null,"expectedVersion":0}`, `{"path":"a.txt","content":"","expectedVersion":null}`,
		`{"path":"a.txt","content":"x","content":"","expectedVersion":0}`, `{"path":"a.txt","content":"x","expectedVersion":-1}`,
		`{"path":"a.txt","content":"\u0000","expectedVersion":0}`, `{"path":"a.txt","content":"","expectedVersion":0,"extra":1}`} {
		if _, err := call("write_file", raw); !errors.Is(err, errArgs) {
			t.Fatalf("畸形参数未拒绝：%s，%v", raw, err)
		}
	}
	for _, raw := range []string{
		`{"path":"a.txt"}`, `{"path":"a.txt","expectedVersion":null}`,
		`{"path":"a.txt","expectedVersion":1,"summary":null}`,
		`{"path":"a.txt","expectedVersion":1,"runId":"伪造"}`,
		`{"path":"a.txt","expectedVersion":1,"sessionId":"伪造"}`,
	} {
		if _, err := call("delete_file", raw); !errors.Is(err, errArgs) {
			t.Fatalf("删除参数未被拦截 %s %v", raw, err)
		}
	}
	for path, content := range map[string]string{".env": "共享资料密钥", "key.pem": "共享资料私钥", "bad.bin": "a\x00b"} {
		if err := os.WriteFile(filepath.Join(f.dir, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []ToolCall{{Name: "list_files"}, {Name: "search_files", Arguments: `{"query":"共享资料"}`}} {
		got, err := call(c.Name, c.Arguments)
		if err != nil || strings.Contains(got, ".env") || strings.Contains(got, "key.pem") || !strings.Contains(got, "README.md") {
			t.Fatal(got, err)
		}
	}
	if _, err := call("read_file", `{"path":"bad.bin"}`); err == nil {
		t.Fatal("不应读二进制")
	}
	if _, err := call("write_file", `{"path":"bad.bin","expectedVersion":1,"content":"x"}`); err == nil {
		t.Fatal("不应覆盖二进制")
	}
	got, err := call("read_file", `{"path":"README.md","startLine":2,"maxLines":1}`)
	if err != nil || got != "version: v1\nrange: lines 2-2 / total 2 (25 bytes, trailing_newline=false)\n2: 第二行\n" {
		t.Fatal(got, err)
	}
	if len(f.hub.matching("file.changed")) != 0 {
		t.Fatal("失败写入不应广播")
	}
}

func TestVersionConflictAndBroadcast(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	run := f.draftRun(t)
	write := func(version int, text string) error {
		args := fmt.Sprintf(`{"path":"docs/test.md","content":%q,"expectedVersion":%d}`, text, version)
		_, err := f.executeTool(t.Context(), f.session.ID, run.ID, "zhangsan", ToolCall{Name: "write_file", Arguments: args})
		return err
	}
	if err := write(0, ""); err != nil {
		t.Fatal(err)
	}
	if err := write(1, "第二版"); err == nil || !strings.Contains(err.Error(), "v0") {
		t.Fatal("新增草稿应保持 v0", err)
	}
	if err := write(0, "第二版"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.files.GetContent(t.Context(), "docs/test.md", 0); !errors.Is(err, filesvc.ErrFileNotFound) ||
		len(f.hub.matching("file.changed")) != 0 || len(f.hub.matching("agent.changeset.updated")) != 2 {
		t.Fatal("草稿写入影响了主目录或广播异常", err)
	}
	f.finishDraft(t, run)
	f.commitPending(t)
	run = f.draftRun(t)
	if err := write(1, "正式更新"); err != nil {
		t.Fatal(err)
	}
	f.finishDraft(t, run)
	f.commitPending(t)
	run = f.draftRun(t)
	_, _, err := f.files.(*filesvc.Service).SaveText(t.Context(), filesvc.SaveTextInput{
		Path: "docs/test.md", Content: "成员的新内容", ExpectedVersion: 2, Operator: "lisi",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := write(2, "过期内容"); err == nil || !strings.Contains(err.Error(), "v3") {
		t.Fatal("未返回当前冲突版本", err)
	}
	detail, err := f.files.GetContent(t.Context(), "docs/test.md", 0)
	if err != nil || detail.Version != 3 || detail.Content == nil || *detail.Content != "成员的新内容" {
		t.Fatal("冲突导致成员内容丢失", err)
	}
	changes := f.hub.matching("file.changed")
	if len(changes) != 2 {
		t.Fatalf("错误的变更次数 %d", len(changes))
	}
	for i, action := range []string{"created", "updated"} {
		c := changes[i]
		if c["action"] != action || c["path"] != "docs/test.md" || c["version"] != i+1 ||
			c["source"] != "agent" || c["operator"] != "zhangsan" {
			t.Fatal(c)
		}
	}
}

func TestMockNotesAndDenials(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	for version := 1; version <= 2; version++ {
		run := f.wait(t, f.start(t, "生成笔记"), "completed")
		note, err := f.readFile(t.Context(), f.session.ID, notePath, 1, 100)
		if err != nil || !strings.Contains(note, "version: v0 (draft)") || !strings.Contains(note, "共享资料甲") ||
			run.StepCount != 2+version {
			t.Fatalf("笔记草稿异常：%s，%+v，%v", note, run, err)
		}
	}
	f.commitPending(t)
	note, err := f.files.GetContent(t.Context(), notePath, 0)
	if err != nil || note.Version != 1 || note.Content == nil || !strings.Contains(*note.Content, "共享资料甲") {
		t.Fatal(note, err)
	}
	r := f.wait(t, f.start(t, "越权测试"), "failed")
	_, _, events, _, err := f.GetSessionDetail(t.Context(), f.session.ID, 0, 200)
	if err != nil || len(events) == 0 {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if last.RunID != r.ID || last.Step != 2 || !strings.Contains(last.Content, "禁止访问敏感文件") {
		t.Fatal(last)
	}
}

func TestReadSearchLimits(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	line := strings.Repeat("字", 300)
	if err := os.WriteFile(filepath.Join(f.dir, "long.txt"), []byte(strings.Repeat(line+"\n", 50)), 0600); err != nil {
		t.Fatal(err)
	}
	read, err := f.executeTool(t.Context(), f.session.ID, "", "lisi", ToolCall{Name: "read_file", Arguments: `{"path":"long.txt"}`})
	if err != nil || len(read) > 16<<10 || len(read) < 16000 || !utf8.ValidString(read) {
		t.Fatal(len(read), err)
	}
	hits, err := f.executeTool(t.Context(), f.session.ID, "", "lisi", ToolCall{Name: "search_files", Arguments: `{"query":"字","maxResults":50}`})
	if err != nil || strings.Count(hits, "\n") != 30 || strings.Count(hits, "字") != 30*200 {
		t.Fatal(len(hits), err)
	}
}

func TestMockTruncatedExcerpt(t *testing.T) {
	for _, body := range []string{"第一行\n第二行", strings.Repeat("首", 7000)} {
		out, _ := formatPage("version: v1\n", body, 1, 1, 1+strings.Count(body, "\n"))
		if _, ok := mockBody(out, true); ok {
			t.Fatal("不完整正文不能整篇回写")
		}
		excerpt, ok := mockBody(out, false)
		if !ok || !strings.HasPrefix(body, excerpt) || excerpt == "" {
			t.Fatal("摘录包含元数据或尾注")
		}
	}
}
