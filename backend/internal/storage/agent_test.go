package storage

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestAgentMessageMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	t.Run("保留旧版消息", func(t *testing.T) {
		s := openTestStore(t, path)
		_, err := s.db.Exec(`
			DROP INDEX idx_messages_changeset_id;
			ALTER TABLE messages DROP COLUMN changeset_id;
			DROP INDEX idx_messages_agent_run_id;
			ALTER TABLE messages DROP COLUMN agent_run_id;
			ALTER TABLE messages DROP COLUMN meta_json;
			INSERT INTO messages (workspace_id, channel_id, sender_id, content, created_at)
			VALUES ('default', 'general', 'lisi', '旧消息', '2026-12-01');
		`)
		if err != nil {
			t.Fatal(err)
		}
	})
	for _, phase := range []string{"迁移", "重复初始化"} {
		t.Run(phase, func(t *testing.T) {
			s := openTestStore(t, path)
			msgs, _, err := s.ListMessages(t.Context(), "default", "general", nil, 10)
			if err != nil || len(msgs) != 1 || msgs[0].Content != "旧消息" || msgs[0].AgentCard != nil {
				t.Fatalf("旧消息读取异常：%+v，%v", msgs, err)
			}
			var count int
			err = s.db.QueryRow("SELECT COUNT(*) FROM messages WHERE meta_json = '' AND agent_run_id IS NULL AND changeset_id IS NULL").Scan(&count)
			if err != nil || count != 1 {
				t.Fatalf("新增列默认值异常：%d，%v", count, err)
			}
		})
	}
}

func newTestAgentSession(t *testing.T, s *Store, channel string) AgentSessionRecord {
	t.Helper()
	a, err := s.CreateAgentSession(t.Context(), CreateAgentSessionInput{
		WorkspaceID: "default", Operator: "lisi", Title: "整理文件", ChannelID: channel,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func startTestAgentRun(t *testing.T, s *Store, a AgentSessionRecord) (AgentRunRecord, AgentEventRecord) {
	t.Helper()
	got, r, e, err := s.StartAgentRun(t.Context(), StartAgentRunInput{
		WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Prompt: "列出文件", Provider: "mock", Model: "demo",
	})
	if err != nil || got.Status != "running" || got.LastRunID != r.ID || r.MaxSteps != 12 ||
		e.ActorID != "lisi" || e.Kind != "user_message" || e.Role != "user" || e.Content != "列出文件" {
		t.Fatalf("启动异常：%+v，%+v，%+v，%v", got, r, e, err)
	}
	return r, e
}

func TestAgentRunPermissionsAndConcurrency(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "agent.db"))
	ctx := t.Context()
	a := newTestAgentSession(t, s, "")
	for _, op := range []string{"", "unknown"} {
		_, err := s.CreateAgentSession(ctx, CreateAgentSessionInput{WorkspaceID: "default", Operator: op})
		if !errors.Is(err, ErrInvalidOperator) {
			t.Fatalf("创建者 %q 校验异常：%v", op, err)
		}
		_, _, _, err = s.StartAgentRun(ctx, StartAgentRunInput{WorkspaceID: "default", Operator: op, SessionID: a.ID})
		if !errors.Is(err, ErrInvalidOperator) {
			t.Fatalf("操作者 %q 校验异常：%v", op, err)
		}
	}
	_, err := s.CreateAgentSession(ctx, CreateAgentSessionInput{WorkspaceID: "default", Operator: "lisi", ChannelID: "missing"})
	if !errors.Is(err, ErrChannelNotFound) {
		t.Fatalf("频道校验异常：%v", err)
	}
	in := StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "zhangsan", Prompt: "测试"}
	if _, _, _, err := s.StartAgentRun(ctx, in); !errors.Is(err, ErrNotSessionController) {
		t.Fatalf("非控制者启动异常：%v", err)
	}
	in.Operator = "lisi"
	start := make(chan struct{})
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			<-start
			_, _, _, err := s.StartAgentRun(ctx, in)
			results <- err
		}()
	}
	close(start)
	success := 0
	for range cap(results) {
		if err := <-results; err == nil {
			success++
		} else if !errors.Is(err, ErrAgentRunInProgress) {
			t.Fatalf("并发启动错误：%v", err)
		}
	}
	got, runs, events, _, err := s.GetAgentSessionDetail(ctx, "default", a.ID, 0, 0)
	if err != nil || success != 1 || len(runs) != 1 || len(events) != 1 ||
		got.LastRunID != runs[0].ID || events[0].RunID != runs[0].ID || got.LastRunStatus != "running" {
		t.Fatalf("并发启动产生额外记录：%d，%+v，%+v，%+v，%v", success, got, runs, events, err)
	}
}

func TestAgentFinishOnce(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "agent.db"))
	ctx := t.Context()
	a := newTestAgentSession(t, s, "general")
	r, _ := startTestAgentRun(t, s, a)
	in := FinishAgentRunInput{
		WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "canceled", Summary: "已停止", StepCount: 2,
	}
	first, err := s.FinishAgentRun(ctx, in)
	if err != nil || !first.Updated || first.SummaryMsg == nil || first.Run.Status != "canceled" {
		t.Fatalf("取消异常：%+v，%v", first, err)
	}
	in.Status, in.Summary = "completed", "迟到的结果"
	late, err := s.FinishAgentRun(ctx, in)
	if err != nil || late.Updated || late.SummaryMsg != nil {
		t.Fatalf("迟到的结果覆盖了取消：%+v，%v", late, err)
	}
	session, controller, status, err := s.GetAgentRunController(ctx, "default", r.ID)
	if err != nil || session != a.ID || controller != "lisi" || status != "canceled" {
		t.Fatalf("控制者或终态异常：%s，%s，%s，%v", session, controller, status, err)
	}
	list, err := s.ListAgentSessions(ctx, "default", "active")
	if err != nil || len(list) != 1 || list[0].Status != "idle" || list[0].LastRunStatus != "canceled" {
		t.Fatalf("会话未正确复位：%+v，%v", list, err)
	}
	// 绕过终态判断直接尝试写入重复卡，单独验证数据库唯一约束。
	res, err := s.db.Exec(`
		INSERT OR IGNORE INTO messages (workspace_id, channel_id, sender_id, content, created_at, agent_run_id)
		VALUES ('default', 'general', 'lisi', '重复摘要', CURRENT_TIMESTAMP, ?)
	`, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 0 {
		t.Fatalf("重复卡未被拦截：%d，%v", n, err)
	}
	msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
	want := AgentMessageCard{
		SessionID: a.ID, SessionTitle: a.Title, RunID: r.ID, Status: "canceled", StepCount: 2, Summary: "已停止",
	}
	if err != nil || len(msgs) != 1 || msgs[0].SenderID != "lisi" || msgs[0].AgentCard == nil ||
		*msgs[0].AgentCard != want || !reflect.DeepEqual(msgs[0], *first.SummaryMsg) {
		t.Fatalf("摘要卡读取异常：%+v，%v", msgs, err)
	}
}

func TestAgentEventPages(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "agent.db"))
	ctx := t.Context()
	a := newTestAgentSession(t, s, "")
	r, first := startTestAgentRun(t, s, a)
	want := []AgentEventRecord{first}
	for _, step := range []int{1, 3, 2, 2} {
		e, err := s.AppendAgentEvent(ctx, AppendAgentEventInput{
			WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Step: step, Kind: "tool_result",
			Role: "tool", Reasoning: "检查", ToolCallID: "call", ToolName: "read_file",
			ToolArgsJSON: "{", ToolOK: step != 3, Content: "结果",
		})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, e)
	}
	var after int64
	for i := 0; i < len(want); i += 2 {
		end := min(i+2, len(want))
		_, runs, events, more, err := s.GetAgentSessionDetail(ctx, "default", a.ID, after, 2)
		if err != nil || len(runs) != 1 || runs[0].StepCount != 3 ||
			!slices.Equal(events, want[i:end]) || more != (end < len(want)) {
			t.Fatalf("游标 %d 返回异常：%+v，%+v，%t，%v", after, runs, events, more, err)
		}
		after = events[len(events)-1].ID
	}
	all, err := s.ListAgentSessionEvents(ctx, "default", a.ID)
	if err != nil || !slices.Equal(all, want) {
		t.Fatalf("完整历史异常：%+v，%v", all, err)
	}
	if _, err := s.ListAgentSessionEvents(ctx, "other", a.ID); !errors.Is(err, ErrAgentSessionNotFound) {
		t.Fatalf("跨工作空间读取异常：%v", err)
	}
}

func TestRecoverInterruptedAgentRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.db")
	var a AgentSessionRecord
	t.Run("未收尾即关闭", func(t *testing.T) {
		s := openTestStore(t, path)
		a = newTestAgentSession(t, s, "general")
		startTestAgentRun(t, s, a)
		startTestAgentRun(t, s, newTestAgentSession(t, s, ""))
		orphan := newTestAgentSession(t, s, "")
		if _, err := s.db.Exec("UPDATE agent_sessions SET status = 'running' WHERE id = ?", orphan.ID); err != nil {
			t.Fatal(err)
		}
	})
	s := openTestStore(t, path)
	ctx := t.Context()
	const now = "2026-12-22T08:00:00Z"
	results, err := s.RecoverInterruptedAgentRuns(ctx, "default", now)
	if err != nil || len(results) != 2 {
		t.Fatalf("恢复数量异常：%+v，%v", results, err)
	}
	for _, result := range results {
		r := result.Run
		if !result.Updated || r.Status != "failed" || r.ErrorMessage != "服务重启导致任务中断" ||
			r.FinishedAt != now || (result.SummaryMsg != nil) != (r.SessionID == a.ID) {
			t.Fatalf("中断任务收尾异常：%+v", result)
		}
	}
	again, err := s.RecoverInterruptedAgentRuns(ctx, "default", now)
	if err != nil || len(again) != 0 {
		t.Fatalf("重复恢复异常：%+v，%v", again, err)
	}
	sessions, err := s.ListAgentSessions(ctx, "default", "active")
	if err != nil || len(sessions) != 3 {
		t.Fatalf("恢复后会话异常：%+v，%v", sessions, err)
	}
	for _, session := range sessions {
		if session.Status != "idle" {
			t.Fatalf("会话未释放：%+v", session)
		}
	}
	msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
	if err != nil || len(msgs) != 1 || msgs[0].AgentCard == nil || msgs[0].AgentCard.Status != "failed" {
		t.Fatalf("恢复卡片异常：%+v，%v", msgs, err)
	}
	startTestAgentRun(t, s, a)
}

// 摘要写入失败必须回滚整个终态事务，频道被删除后则应正常收尾。
func TestAgentSummaryRollbackAndMissingChannel(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "agent.db"))
	ctx := t.Context()
	a := newTestAgentSession(t, s, "tech")
	r, _ := startTestAgentRun(t, s, a)
	_, err := s.db.Exec(`
		CREATE TRIGGER reject_summary BEFORE INSERT ON messages
		WHEN NEW.agent_run_id IS NOT NULL
		BEGIN SELECT RAISE(ABORT, '模拟摘要写入失败'); END;
	`)
	if err != nil {
		t.Fatal(err)
	}
	in := FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "completed"}
	if _, err := s.FinishAgentRun(ctx, in); err == nil {
		t.Fatal("摘要写入失败未返回错误")
	}
	got, runs, _, _, err := s.GetAgentSessionDetail(ctx, "default", a.ID, 0, 1)
	if err != nil || got.Status != "running" || len(runs) != 1 || runs[0] != r {
		t.Fatalf("终态事务未完整回滚：%+v，%+v，%v", got, runs, err)
	}
	if _, err := s.db.Exec("DELETE FROM channels WHERE id = 'tech'"); err != nil {
		t.Fatal(err)
	}
	result, err := s.FinishAgentRun(ctx, in)
	if err != nil || !result.Updated || result.SummaryMsg != nil {
		t.Fatalf("频道删除后收尾异常：%+v，%v", result, err)
	}
}
