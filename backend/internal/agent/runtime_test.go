package agent

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type runnerFunc func(context.Context, RunSpec, EventSink) RunOutcome

func (f runnerFunc) Run(ctx context.Context, s RunSpec, e EventSink) RunOutcome { return f(ctx, s, e) }

func TestStartRevalidatesModel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	a := singleModel(NewMockClient())
	b := singleModel(scriptedModel(func(context.Context, ChatRequest, func(StreamDelta)) (ChatResult, error) {
		return ChatResult{Content: "新模型"}, nil
	}))
	a.profiles = append(a.profiles, b.defaultModel)
	a.clients[b.defaultModel.ID] = b.clients[b.defaultModel.ID]
	m := &oncePaused{ModelResolver: a, entered: make(chan struct{}), release: make(chan struct{})}
	f := setup(t, nil, Options{Resolver: m})
	started := make(chan error, 1)
	go func() {
		_, _, e := f.StartRun(ctx, StartRunInput{SessionID: f.session.ID, Operator: "zhangsan", Prompt: "开始"})
		started <- e
	}()
	select {
	case <-m.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, err := f.UpdateSessionModel(ctx, f.session.ID, "zhangsan", b.defaultModel.ID)
	close(m.release)
	if err != nil {
		t.Fatal(err)
	}
	if err = <-started; err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-f.hub.finished:
		if r.Model != "script" || r.Provider != "test" || r.CredentialRef != "workspace:test" || r.Summary != "新模型" || m.count != 2 {
			t.Fatal(r, m.count)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

type oncePaused struct {
	ModelResolver
	count            int
	entered, release chan struct{}
}

func (m *oncePaused) Resolve(p, n string) (ResolvedModel, error) {
	m.count++
	if m.count == 1 {
		close(m.entered)
		<-m.release
	}
	return m.ModelResolver.Resolve(p, n)
}

type changingResolver struct {
	ModelResolver
	before func()
}

func (m changingResolver) Resolve(p, n string) (ResolvedModel, error) {
	m.before()
	return m.ModelResolver.Resolve(p, n)
}

func TestStartFailureReleasesReservation(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	r := f.resolver
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	in := StartRunInput{SessionID: f.session.ID, Operator: "zhangsan", Prompt: "测试"}
	f.resolver = singleModel(nil)
	if _, _, e := f.StartRun(ctx, in); !errors.Is(e, ErrNotConfigured) {
		t.Fatal(e)
	}
	n := 0
	f.resolver = changingResolver{r, func() {
		n++
		_, e := f.UpdateSessionModel(ctx, f.session.ID, in.Operator, r.DefaultModel().ID)
		if e != nil {
			t.Fatal(e)
		}
	}}
	if _, _, e := f.StartRun(ctx, in); !errors.Is(e, ErrSnapshotChanged) || n != 2 {
		t.Fatal(n, e)
	}
	if len(f.starting) != 0 {
		t.Fatal("启动占位未释放")
	}
	f.resolver = r
	_, runs, events, _, e := f.GetSessionDetail(ctx, f.session.ID, 0, 10)
	if e != nil || len(runs)+len(events) != 0 {
		t.Fatal(runs, events, e)
	}
	f.wait(t, f.start(t, "测试"), "completed")
}

type handles struct {
	tools ToolGateway
	sink  EventSink
}

func TestRunCapabilitiesRevoked(t *testing.T) {
	for _, mode := range []string{"cancel", "close", "return"} {
		t.Run(mode, func(t *testing.T) {
			ready := make(chan handles, 1)
			release := make(chan struct{})
			closed := make(chan error, 1)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			runner := runnerFunc(func(_ context.Context, s RunSpec, sink EventSink) RunOutcome {
				ready <- handles{s.Tools, sink}
				select {
				case <-release:
				case <-ctx.Done():
				}
				return RunOutcome{Summary: "结束"}
			})
			f := setup(t, NewMockClient(), Options{Runner: runner, DeltaFlushInterval: time.Hour})
			r := f.start(t, "测试")
			var h handles
			select {
			case h = <-ready:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			specs := h.tools.Specs()
			specs[0].Name = "shell"
			specs[0].Parameters[0] = '!'
			if next := h.tools.Specs(); next[0].Name != "list_files" || next[0].Parameters[0] != '{' {
				t.Fatal("工具定义被修改")
			}
			if _, e := h.tools.Invoke(ctx, "shell", "{}"); e == nil {
				t.Fatal("未拦截未授权工具")
			}
			h.sink.EmitDelta(ctx, 1, StreamDelta{"content", "尚未刷新"})
			switch mode {
			case "cancel":
				if _, e := f.CancelRun(ctx, r.ID, "zhangsan"); e != nil {
					t.Fatal(e)
				}
			case "close":
				go func() { closed <- f.Close(ctx) }()
				select {
				case <-f.serviceCtx.Done():
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			case "return":
				close(release)
				f.wait(t, r, "completed")
			}
			if mode != "return" {
				_, _, status, e := f.store.GetAgentRunController(ctx, DefaultWorkspaceID, r.ID)
				if e != nil || status != "running" {
					t.Fatal(status, e)
				}
			}
			bg := context.Background()
			if _, e := h.tools.Invoke(bg, "write_file", `{"path":"late.txt","expectedVersion":0,"content":"x"}`); !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
			if _, e := h.tools.Invoke(bg, "list_files", "{}"); !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
			h.sink.EmitDelta(ctx, 1, StreamDelta{"content", strings.Repeat("x", 1024)})
			h.sink.FinishStepDelta(1, true)
			if _, e := h.sink.RecordAssistantStep(bg, 1, "迟到", "", nil); !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
			if _, e := h.sink.RecordCompaction(bg, "迟到", "{}"); !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
			if _, e := h.sink.RecordToolResult(bg, 1, ToolCall{ID: "a"}, "迟到", true); !errors.Is(e, context.Canceled) {
				t.Fatal(e)
			}
			if mode != "return" {
				close(release)
				got := f.wait(t, r, "canceled")
				if mode == "close" {
					if e := <-closed; e != nil || got.ErrorCode != "SERVICE_SHUTDOWN" {
						t.Fatal(got, e)
					}
				} else if got.ErrorCode != "CANCELED" {
					t.Fatal(got)
				}
			}
			if len(f.hub.matching("agent.delta")) != 0 || len(f.hub.matching("agent.event")) != 1 {
				t.Fatal("撤销后仍广播")
			}
			d, e := f.SessionDetail(ctx, f.session.ID, 0, 10)
			if e != nil || d.PendingChangeset != nil || len(d.Events) != 1 {
				t.Fatal(d, e)
			}
		})
	}
}

type slotContext struct {
	context.Context
	waiting chan struct{}
}

func (c slotContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestCancelWaitingDeltaSlot(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wait := slotContext{ctx, make(chan struct{}, 1)}
	f.nextWindow = time.Now().Add(time.Hour)
	b := deltaBuffer{ctx: wait, access: &runAccess{service: f.Service, run: storage.AgentRunRecord{}, runCtx: ctx}}
	b.content.WriteString("迟到")
	done := make(chan struct{})
	go func() { b.close(true); close(done) }()
	<-wait.waiting
	cancel()
	<-done
	if len(f.hub.matching("agent.delta")) != 0 {
		t.Fatal("等待后未复核取消状态")
	}
}

type pausedWrite struct {
	FileManager
	inspected chan struct{}
	resume    chan struct{}
	writes    int
}

func (p *pausedWrite) InspectForAgent(ctx context.Context, name string) (storage.FileRecord, error) {
	info, err := p.FileManager.InspectForAgent(ctx, name)
	close(p.inspected)
	<-p.resume
	return info, err
}

func (p *pausedWrite) PutAgentText(name, body string) (string, string, error) {
	p.writes++
	return p.FileManager.PutAgentText(name, body)
}

func TestCancelBetweenInspectionAndDraftWrite(t *testing.T) {
	invoked := make(chan error, 1)
	runner := runnerFunc(func(_ context.Context, s RunSpec, _ EventSink) RunOutcome {
		_, err := s.Tools.Invoke(context.Background(), "write_file", `{"path":"late.txt","expectedVersion":0,"content":"迟到"}`)
		invoked <- err
		return RunOutcome{}
	})
	f := setup(t, NewMockClient(), Options{Runner: runner})
	p := &pausedWrite{FileManager: f.files, inspected: make(chan struct{}), resume: make(chan struct{})}
	f.files = p
	r := f.start(t, "写入")
	select {
	case <-p.inspected:
	case <-time.After(3 * time.Second):
		close(p.resume)
		t.Fatal("未到达文件检查点")
	}
	_, err := f.CancelRun(t.Context(), r.ID, "zhangsan")
	close(p.resume)
	if err != nil {
		t.Fatal(err)
	}
	f.wait(t, r, "canceled")
	if err := <-invoked; !errors.Is(err, context.Canceled) || p.writes != 0 {
		t.Fatal(err, p.writes)
	}
}

func TestToolSubset(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	tools := runTools{access: &runAccess{service: f.Service, runCtx: t.Context()}, specs: fileTools()[:1]}
	if _, err := tools.Invoke(t.Context(), "read_file", `{"path":"README.md"}`); err == nil || !strings.Contains(err.Error(), "未授权") {
		t.Fatal(err)
	}
}

func TestResolverFrozenAndMockIsolation(t *testing.T) {
	profile := AgentModelProfile{ID: "team:a", Provider: "team", Model: "a", CredentialRef: "workspace:team", Configured: true, Protocol: "openai-compat", ReasoningMode: "history_all", IsDefault: true}
	cfg := config.Config{AgentProviderMode: "auto", Models: []AgentModelProfile{profile}}
	sec := config.Secrets{APIKeys: map[string]string{profile.CredentialRef: "old-key"}, BaseURLs: map[string]string{profile.ID: "https://example.org"}}
	resolver, e := NewModelResolver(cfg, sec)
	if e != nil {
		t.Fatal(e)
	}
	cfg.Models[0].Model = "changed"
	sec.APIKeys[profile.CredentialRef] = "new-key"
	resolved, e := resolver.Resolve(profile.Provider, profile.Model)
	if e != nil || resolved.Profile != profile || resolved.Client.(*OpenAICompatClient).key != "old-key" {
		t.Fatal("目录没有冻结")
	}
	offline := singleModel(NewMockClient())
	f := setup(t, nil, Options{Resolver: offline})
	old, e := f.store.CreateAgentSession(t.Context(), storage.CreateAgentSessionInput{WorkspaceID: DefaultWorkspaceID, Provider: "team", Model: "a", Operator: "zhangsan"})
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = f.StartRun(t.Context(), StartRunInput{SessionID: old.ID, Operator: "zhangsan", Prompt: "历史"}); !errors.Is(e, ErrNotConfigured) {
		t.Fatal(e)
	}
	d, e := f.SessionDetail(t.Context(), old.ID, 0, 10)
	if e != nil || len(d.Runs)+len(d.Events) != 0 {
		t.Fatal(d, e)
	}
}

type broadcastFunc func(string, any)

func (f broadcastFunc) Broadcast(kind string, payload any) { f(kind, payload) }

func TestCancelAfterAssistantCommitBroadcastsWholeStep(t *testing.T) {
	f := setup(t, alwaysCall("list_files", 2), Options{})
	// 第一条助手消息开始广播时，整批调用已经提交。此时同步取消，剩余事件仍须送达。
	f.broadcaster = broadcastFunc(func(kind string, payload any) {
		f.hub.Broadcast(kind, payload)
		if kind != "agent.event" {
			return
		}
		e := payload.(map[string]any)["event"].(storage.AgentEventRecord)
		if e.Kind == "assistant_message" {
			if _, err := f.CancelRun(t.Context(), e.RunID, "zhangsan"); err != nil {
				t.Error(err)
			}
		}
	})
	r := f.wait(t, f.start(t, "取消"), "canceled")
	events, err := f.store.ListAgentSessionEvents(t.Context(), DefaultWorkspaceID, r.SessionID)
	frames := f.hub.matching("agent.event")
	if err != nil || len(events) != 4 || len(frames) != len(events) {
		t.Fatalf("落库 %d 条，广播 %d 条，%v", len(events), len(frames), err)
	}
	for i, kind := range []string{"user_message", "assistant_message", "tool_call", "tool_call"} {
		if events[i].Kind != kind || frames[i]["event"] != events[i] {
			t.Fatal(events[i], frames[i])
		}
	}
}

func TestLocalStorageFailuresAreInternal(t *testing.T) {
	// 仅在各自的临时库注入故障。历史读取时制造不可解析的步号，写入时中止对应事务。
	for _, tc := range []struct {
		name, trigger string
		step, events  int
	}{
		{"历史读取", `AFTER INSERT ON agent_events WHEN NEW.kind='user_message'
 BEGIN UPDATE agent_events SET step='invalid' WHERE id=NEW.id; END`, 0, 1},
		{"助手步写入", `BEFORE INSERT ON agent_events WHEN NEW.kind='tool_call'
 BEGIN SELECT RAISE(ABORT,'private failure'); END`, 1, 1},
		{"工具结果写入", `BEFORE INSERT ON agent_events WHEN NEW.kind='tool_result'
 BEGIN SELECT RAISE(ABORT,'private failure'); END`, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, alwaysCall("list_files", 1), Options{})
			db, err := sql.Open("sqlite", filepath.Join(f.dir, "..", "..", "data", "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec("CREATE TRIGGER inject_failure " + tc.trigger); err != nil {
				t.Fatal(err)
			}
			r := f.wait(t, f.start(t, "测试"), "failed")
			if r.ErrorCode != "INTERNAL_ERROR" || r.ErrorMessage != "保存或读取会话记录失败" || r.Summary != r.ErrorMessage ||
				r.StepCount != tc.step || len(f.hub.matching("agent.event")) != tc.events {
				t.Fatal(r)
			}
		})
	}
}

func TestAutoRestartPreservesExistingMockSession(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	old := f.session
	closeService(t, f.Service)
	// 使用独立配置根目录加载新增的密钥，复用原数据库模拟重启。
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "backend"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"AGENTS.md", "backend/go.mod"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODO_REPO_ROOT", root)
	t.Setenv("CODO_PORT", "8080")
	t.Setenv("CODO_DB_PATH", "data/test.db")
	t.Setenv("CODO_WORKSPACE_DIR", "workspace_data/default")
	t.Setenv("CODO_OBJECTS_DIR", "")
	t.Setenv("CODO_AGENT_PROVIDER", "auto")
	t.Setenv("DEEPSEEK_API_KEY", "test-restart-key")
	t.Setenv("DEEPSEEK_MODEL", "deepseek-chat")
	t.Setenv("DEEPSEEK_BASE_URL", "https://example.org")
	t.Setenv("OPENAI_MODEL", "")
	t.Setenv("CODO_AGENT_MODELS_JSON", "")
	cfg, sec, err := config.LoadWithSecrets()
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewModelResolver(cfg, sec)
	if err != nil {
		t.Fatal(err)
	}
	real, err := resolver.Resolve("deepseek", "deepseek-chat")
	if err != nil {
		t.Fatal(err)
	}
	// 用本地 401 响应验证真实模型失败不会切回 Mock。
	client := localClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	upstream := real.Client.(*OpenAICompatClient)
	upstream.http, upstream.endpoint = client.http, client.endpoint
	f.Service = NewService(f.store, f.files, f.hub, nil, Options{Resolver: resolver})
	t.Cleanup(func() { closeService(t, f.Service) })
	if r := f.wait(t, f.start(t, "继续"), "completed"); r.Provider != "mock" || r.Model != config.DefaultMockModel {
		t.Fatal(r)
	}
	fresh, err := f.CreateSession(t.Context(), CreateSessionInput{Operator: "zhangsan"})
	if err != nil || fresh.Provider != "deepseek" || fresh.Model != "deepseek-chat" {
		t.Fatal(fresh, err)
	}
	updated, err := f.UpdateSessionModel(t.Context(), old.ID, "zhangsan", real.Profile.ID)
	if err != nil || updated.Session.Provider != "deepseek" || updated.EffectiveOn != "immediate" {
		t.Fatal(updated, err)
	}
	if r := f.wait(t, f.start(t, "继续"), "failed"); r.Provider != "deepseek" || r.ErrorCode != "AUTH_FAILED" {
		t.Fatal(r)
	}
}

// 首个正文帧在第 9 秒到达。限速窗口直到第 31 秒才开放，等待期间空闲计时应暂停。
func TestModelDeltaBackpressure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    int
		step    time.Duration
		code    string
		elapsed time.Duration
	}{
		{"同步推流暂停空闲计时", 1100, 60 * time.Second, "", 37 * time.Second},
		{"模型超时打断等待", 1100, 20 * time.Second, "STEP_TIMEOUT", 20 * time.Second},
		{"主动取消打断等待", 1100, 60 * time.Second, "CANCELED", 10 * time.Second},
		{"成功后尾帧沿用运行预算", 5, 20 * time.Second, "", 31 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				text := strings.Repeat("x", tc.size)
				client := timedClient(`data: {"choices":[{"delta":{"content":"`+text+`"}}]}`+"\n", stopFrame)
				f := setup(t, client, Options{RunTimeout: time.Minute, StepTimeout: tc.step, StreamIdleTimeout: 10 * time.Second, DeltaFlushInterval: time.Hour})
				start := time.Now()
				f.nextWindow = start.Add(31 * time.Second)
				run := f.start(t, "限速")
				if tc.code == "CANCELED" {
					<-time.After(10 * time.Second)
					if _, err := f.CancelRun(t.Context(), run.ID, "zhangsan"); err != nil {
						t.Fatal(err)
					}
				}
				got := <-f.hub.finished
				if got.ErrorCode != tc.code || time.Since(start) != tc.elapsed {
					t.Fatal(got, time.Since(start))
				}
				var deltas strings.Builder
				for _, payload := range f.hub.matching("agent.delta") {
					deltas.WriteString(payload["delta"].(string))
				}
				if tc.code == "" {
					if got.Status != "completed" || deltas.String() != text+"完成" || len(f.hub.matching("agent.event")) != 2 {
						t.Fatal(got, deltas.Len())
					}
				} else if deltas.Len() != 0 || len(f.hub.matching("agent.event")) != 1 {
					t.Fatal(got, deltas.Len())
				}
			})
		})
	}
}

func TestCancelBeforeTerminalDecision(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		expired, release := make(chan struct{}), make(chan struct{})
		runner := runnerFunc(func(ctx context.Context, _ RunSpec, _ EventSink) RunOutcome {
			<-ctx.Done()
			close(expired)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
				t.Error("未释放终态屏障")
			}
			return RunOutcome{ErrorCode: "STEP_TIMEOUT"}
		})
		f := setup(t, NewMockClient(), Options{RunTimeout: 200 * time.Millisecond, Runner: runner})
		r := f.start(t, "终态竞争")
		waitStreamSignal(t, expired)
		if _, err := f.CancelRun(t.Context(), r.ID, "zhangsan"); err != nil {
			close(release)
			t.Fatal(err)
		}
		code := "CANCELED"
		if shutdown {
			code = "SERVICE_SHUTDOWN"
			go func() { <-f.serviceCtx.Done(); close(release) }()
			closeService(t, f.Service)
		} else {
			close(release)
		}
		if got := f.wait(t, r, "canceled"); got.ErrorCode != code || len(f.hub.matching("agent.run.finished")) != 1 {
			t.Fatal(got)
		}
	}
}

func TestMockExplanationTimeoutPreservesDenial(t *testing.T) {
	for _, step := range []time.Duration{time.Second, 10 * time.Millisecond} {
		synctest.Test(t, func(t *testing.T) {
			f := setup(t, NewMockClient(), Options{StepTimeout: step, DeltaFlushInterval: time.Hour})
			got := f.wait(t, f.start(t, "越权测试"), "failed")
			events := f.hub.matching("agent.event")
			if got.ErrorCode != "TOOL_FAILURE_LIMIT" || got.StepCount != 2 {
				t.Fatal(got)
			}
			if step == time.Second {
				if len(events) != 9 || !strings.Contains(events[8]["event"].(storage.AgentEventRecord).Content, "禁止访问敏感文件") {
					t.Fatal(events)
				}
			} else if len(events) != 8 || len(f.hub.matching("agent.delta")) != 0 {
				t.Fatal(events)
			}
		})
	}
}

func TestRunToolsWithoutVisibleTracker(t *testing.T) {
	f := setup(t, NewMockClient(), Options{})
	r := f.draftRun(t)
	g := runTools{access: &runAccess{service: f.Service, run: r, runCtx: t.Context()}, specs: fileTools()}
	for i, c := range []ToolCall{readCall("README.md"), writeCall("README.md", "x", 1), editCall("README.md", 1, "甲", "乙"), writeCall("new", "x", 0), writeCall("new", "y", 0)} {
		_, err := g.Invoke(t.Context(), c.Name, c.Arguments)
		if (i == 0 || i == 3) != (err == nil) {
			t.Fatal(i, err)
		}
	}
	if err := f.change(t, r, "README.md", 1, "无状态测试"); err != nil {
		t.Fatal(err)
	}
}
