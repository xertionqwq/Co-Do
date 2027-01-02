package storage

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const handoffTime = "2026-12-22T08:00:00Z"

func handoffStore(t *testing.T) *Store {
	t.Helper()
	return openTestStore(t, filepath.Join(t.TempDir(), "handoff.db"))
}

func handoffDetail(t *testing.T, s *Store, id string) (AgentSessionRecord, []AgentHandoffRecord) {
	t.Helper()
	a, _, _, history, _, err := s.GetAgentSessionDetailWithHandoffs(t.Context(), "default", id, 0, 1)
	if err != nil || history == nil {
		t.Fatalf("读取移交历史失败：%+v，%v", history, err)
	}
	return a, history
}

func requestHandoff(t *testing.T, s *Store, id, op string) AgentHandoffRecord {
	t.Helper()
	_, h, err := s.CreateHandoffRequest(t.Context(), CreateHandoffRequestInput{
		WorkspaceID: "default", SessionID: id, Operator: op, Reason: "  继续整理  ", NowUTC: handoffTime,
	})
	if err != nil || h.Status != "pending" || h.Reason != "继续整理" || h.RequestedBy != op || h.ToMemberID != op {
		t.Fatalf("申请异常：%+v，%v", h, err)
	}
	return h
}

func TestHandoffMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	var a AgentSessionRecord
	t.Run("模拟旧库", func(t *testing.T) {
		s := openTestStore(t, path)
		a = newTestAgentSession(t, s, "general")
		_, err := s.db.Exec(`
			DROP TABLE agent_handoff_requests;
			ALTER TABLE agent_sessions DROP COLUMN revision;
			DROP INDEX idx_messages_handoff_id;
			ALTER TABLE messages DROP COLUMN handoff_id;
			INSERT INTO messages (workspace_id, channel_id, sender_id, content, created_at)
			VALUES ('default', 'general', 'lisi', '旧消息', CURRENT_TIMESTAMP);
		`)
		if err != nil {
			t.Fatal(err)
		}
	})
	for _, phase := range []string{"首次迁移", "再次打开"} {
		t.Run(phase, func(t *testing.T) {
			s := openTestStore(t, path)
			got, history := handoffDetail(t, s, a.ID)
			if got != a || got.Revision != 1 || len(history) != 0 {
				t.Fatalf("旧会话变化：%+v，%+v", got, history)
			}
			msgs, _, err := s.ListMessages(t.Context(), "default", "general", nil, 10)
			if err != nil || len(msgs) != 1 || msgs[0].HandoffCard != nil || msgs[0].Content != "旧消息" {
				t.Fatalf("旧消息异常：%+v，%v", msgs, err)
			}
			var n int
			err = s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN (
				'idx_agent_handoff_session', 'idx_agent_handoff_one_pending_per_requester',
				'idx_agent_handoff_one_scheduled_per_session', 'idx_messages_handoff_id')`).Scan(&n)
			if err != nil || n != 4 {
				t.Fatalf("移交索引缺失：%d，%v", n, err)
			}
		})
	}
}

func TestConcurrentHandoffRequests(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "general")
	start := make(chan struct{})
	results := make(chan error, 4)
	for _, op := range []string{"wangwu", "zhangsan", "wangwu", "zhangsan"} {
		go func() {
			<-start
			_, _, err := s.CreateHandoffRequest(ctx, CreateHandoffRequestInput{
				WorkspaceID: "default", SessionID: a.ID, Operator: op, NowUTC: handoffTime,
			})
			results <- err
		}()
	}
	close(start)
	duplicates := 0
	for range cap(results) {
		if err := <-results; errors.Is(err, ErrHandoffAlreadyPending) {
			duplicates++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	got, hs := handoffDetail(t, s, a.ID)
	list, err := s.ListAgentSessions(ctx, "default", "active")
	if err != nil || len(list) != 1 || list[0] != got || duplicates != 2 || got.Revision != 3 ||
		got.PendingHandoffCount != 2 || len(hs) != 2 || hs[0].RequestedBy == hs[1].RequestedBy {
		t.Fatalf("并发申请结果异常：%+v，%+v，%v", list, hs, err)
	}
	result, err := s.ResolveHandoffRequest(ctx, ResolveHandoffRequestInput{
		WorkspaceID: "default", SessionID: a.ID, RequestID: hs[1].ID, Operator: "lisi", Action: "approve",
	})
	if err != nil || result.Session.ControllerID != hs[1].ToMemberID || result.Session.Revision != 4 ||
		result.Session.PendingHandoffCount != 0 || result.Handoff.Status != "applied" || result.SummaryMsg == nil ||
		!slices.Equal(result.SupersededIDs, []string{hs[0].ID}) ||
		!slices.Equal(result.SupersededRequesters, []string{hs[0].RequestedBy}) {
		t.Fatalf("择一审批异常：%+v，%v", result, err)
	}
	got, after := handoffDetail(t, s, a.ID)
	if got != result.Session || len(after) != 2 || after[0].ID != hs[0].ID ||
		after[0].Status != "superseded" || after[1] != result.Handoff {
		t.Fatalf("失效或顺序异常：%+v", after)
	}
	requestHandoff(t, s, a.ID, hs[0].RequestedBy)
}

func TestHandoffValidationAndQueue(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "general")
	other := newTestAgentSession(t, s, "")
	for _, tc := range []struct {
		op, reason string
		want       error
	}{
		{"", "", ErrInvalidOperator}, {"ghost", "", ErrInvalidOperator}, {"lisi", "", ErrAlreadyController},
		{"wangwu", strings.Repeat("字", 201), ErrInvalidReason}, {"wangwu", "a\tb", ErrInvalidReason},
		{"wangwu", "a\x7f", ErrInvalidReason}, {"wangwu", "\xff", ErrInvalidReason},
	} {
		_, _, err := s.CreateHandoffRequest(ctx, CreateHandoffRequestInput{
			WorkspaceID: "default", SessionID: a.ID, Operator: tc.op, Reason: tc.reason,
		})
		if !errors.Is(err, tc.want) {
			t.Fatalf("申请 %+v 返回 %v", tc, err)
		}
	}
	reason := strings.Repeat("字", 200)
	got, h, err := s.CreateHandoffRequest(ctx, CreateHandoffRequestInput{
		WorkspaceID: "default", SessionID: a.ID, Operator: "wangwu", Reason: " " + reason + " ", NowUTC: handoffTime,
	})
	if err != nil || h.Reason != reason || got.Revision != 2 || got.PendingHandoffCount != 1 {
		t.Fatalf("边界备注异常：%+v，%v", h, err)
	}
	second := requestHandoff(t, s, a.ID, "zhangsan")
	for _, tc := range []struct {
		sid, id, op, action string
		want                error
	}{
		{a.ID, h.ID, "", "approve", ErrInvalidOperator},
		{a.ID, h.ID, "ghost", "approve", ErrInvalidOperator},
		{other.ID, h.ID, "lisi", "approve", ErrHandoffNotFound},
		{"missing", h.ID, "lisi", "approve", ErrAgentSessionNotFound},
		{a.ID, "missing", "lisi", "approve", ErrHandoffNotFound},
		{a.ID, h.ID, "lisi", "cancel", ErrInvalidAction},
		{a.ID, h.ID, "wangwu", "approve", ErrNotSessionController},
		{a.ID, h.ID, "zhangsan", "reject", ErrNotSessionController},
		{a.ID, h.ID, "lisi", "withdraw", ErrForbiddenHandoffAction},
	} {
		_, err := s.ResolveHandoffRequest(ctx, ResolveHandoffRequestInput{
			WorkspaceID: "default", SessionID: tc.sid, RequestID: tc.id, Operator: tc.op, Action: tc.action,
		})
		if !errors.Is(err, tc.want) {
			t.Fatalf("审批 %+v 返回 %v", tc, err)
		}
	}
	in := ResolveHandoffRequestInput{WorkspaceID: "default", SessionID: a.ID, RequestID: h.ID, Operator: "wangwu", Action: "withdraw"}
	result, err := s.ResolveHandoffRequest(ctx, in)
	if err != nil || result.Handoff.Status != "withdrawn" || result.Session.PendingHandoffCount != 1 ||
		result.Session.Revision != 4 || result.SummaryMsg != nil || result.SupersededIDs == nil || result.SupersededRequesters == nil {
		t.Fatalf("撤回异常：%+v，%v", result, err)
	}
	in.Operator, in.Action = "lisi", "approve"
	if _, err := s.ResolveHandoffRequest(ctx, in); !errors.Is(err, ErrHandoffNotPending) {
		t.Fatalf("重复审批未拦截：%v", err)
	}
	in.RequestID, in.Action = second.ID, "reject"
	result, err = s.ResolveHandoffRequest(ctx, in)
	if err != nil || result.Handoff.Status != "rejected" || result.Session.ControllerID != "lisi" ||
		result.Session.Revision != 5 || result.Session.PendingHandoffCount != 0 || result.SummaryMsg != nil {
		t.Fatalf("拒绝异常：%+v，%v", result, err)
	}
	_, history := handoffDetail(t, s, a.ID)
	if len(history) != 2 || history[0].ID != h.ID || history[1].ID != second.ID {
		t.Fatalf("同秒申请顺序异常：%+v", history)
	}
	msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("未切权时不应发卡：%+v，%v", msgs, err)
	}
}

func TestHandoffWithdrawVersusApprove(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "general")
	h := requestHandoff(t, s, a.ID, "wangwu")
	start := make(chan struct{})
	results := make(chan error, 2)
	for op, action := range map[string]string{"lisi": "approve", "wangwu": "withdraw"} {
		go func() {
			<-start
			_, err := s.ResolveHandoffRequest(ctx, ResolveHandoffRequestInput{
				WorkspaceID: "default", SessionID: a.ID, RequestID: h.ID, Operator: op, Action: action,
			})
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrHandoffNotPending) {
		t.Fatalf("审批和撤回应恰有一个成功：%v，%v", first, second)
	}
	got, history := handoffDetail(t, s, a.ID)
	msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
	if err != nil || got.Revision != 3 || len(history) != 1 || got.PendingHandoffCount != 0 ||
		!(history[0].Status == "applied" && got.ControllerID == "wangwu" && len(msgs) == 1 ||
			history[0].Status == "withdrawn" && got.ControllerID == "lisi" && len(msgs) == 0) {
		t.Fatalf("竞争后状态异常：%+v，%+v，%+v，%v", got, history, msgs, err)
	}
}

func TestDirectHandoffPermissionsAndOwner(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "general")
	for _, tc := range []struct {
		op, mode, target, reason string
		want                     error
	}{
		{"", "transfer", "wangwu", "", ErrInvalidOperator},
		{"ghost", "takeover_owner", "", "", ErrInvalidOperator},
		{"lisi", "other", "", "", ErrInvalidMode},
		{"lisi", "transfer", "wangwu", "a\nb", ErrInvalidReason},
		{"wangwu", "transfer", "zhangsan", "", ErrNotSessionController},
		{"lisi", "transfer", "", "", ErrInvalidTargetMember},
		{"lisi", "transfer", "ghost", "", ErrInvalidTargetMember},
		{"lisi", "transfer", "lisi", "", ErrAlreadyController},
		{"lisi", "takeover_offline", "", "", ErrAlreadyController},
		{"wangwu", "takeover_offline", "zhangsan", "", ErrInvalidTargetMember},
		{"wangwu", "takeover_owner", "", "", ErrNotWorkspaceOwner},
		{"zhangsan", "takeover_owner", "ghost", "", ErrInvalidTargetMember},
		{"zhangsan", "takeover_owner", "lisi", "", ErrAlreadyController},
	} {
		_, err := s.DirectHandoff(ctx, DirectHandoffInput{
			WorkspaceID: "default", SessionID: a.ID, Operator: tc.op, Mode: tc.mode, TargetMemberID: tc.target, Reason: tc.reason,
		})
		if !errors.Is(err, tc.want) {
			t.Fatalf("直接移交 %+v 返回 %v", tc, err)
		}
	}
	h := requestHandoff(t, s, a.ID, "wangwu")
	in := DirectHandoffInput{WorkspaceID: "default", SessionID: a.ID, Operator: "zhangsan", Mode: "takeover_owner"}
	result, err := s.DirectHandoff(ctx, in)
	if err != nil || result.Session.Revision != 3 || result.Session.ControllerID != "zhangsan" ||
		result.Handoff.FromMemberID != "lisi" || result.Handoff.Status != "applied" || result.SummaryMsg == nil ||
		!slices.Equal(result.SupersededIDs, []string{h.ID}) {
		t.Fatalf("管理员收回异常：%+v，%v", result, err)
	}
	_, err = s.ResolveHandoffRequest(ctx, ResolveHandoffRequestInput{
		WorkspaceID: "default", SessionID: a.ID, RequestID: result.Handoff.ID, Operator: "zhangsan", Action: "approve",
	})
	if !errors.Is(err, ErrHandoffNotFound) {
		t.Fatalf("直接移交不能作为申请审批：%v", err)
	}
	in.Mode, in.TargetMemberID = "transfer", "lisi"
	if result, err = s.DirectHandoff(ctx, in); err != nil || result.Session.ControllerID != "lisi" {
		t.Fatalf("主动移交异常：%+v，%v", result, err)
	}
	in.Mode, in.TargetMemberID = "takeover_owner", "wangwu"
	result, err = s.DirectHandoff(ctx, in)
	if err != nil || result.Session.ControllerID != "wangwu" || result.Handoff.FromMemberID != "lisi" ||
		result.Handoff.ResolvedBy != "zhangsan" || result.Handoff.RequestedBy != "zhangsan" {
		t.Fatalf("管理员指定第三方异常：%+v，%v", result, err)
	}
}

func TestOfflineTakeoverRecheck(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "")
	in := DirectHandoffInput{WorkspaceID: "default", SessionID: a.ID, Operator: "wangwu", Mode: "takeover_offline"}
	if _, err := s.DirectHandoff(ctx, in); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("缺少在线检查应拒绝：%v", err)
	}
	for _, tc := range []struct {
		state OfflineTakeoverState
		want  error
	}{
		{OfflineTakeoverState{}, ErrServiceUnavailable},
		{OfflineTakeoverState{HubAvailable: true, StartupProtected: true}, ErrPresenceWarmingUp},
		{OfflineTakeoverState{HubAvailable: true}, ErrRequesterOffline},
		{OfflineTakeoverState{HubAvailable: true, RequesterOnline: true, ControllerInGrace: true}, ErrControllerOnline},
		{OfflineTakeoverState{HubAvailable: true, RequesterOnline: true, ControllerOnline: true}, ErrControllerOnline},
	} {
		calls := 0
		in.CheckOfflineTakeover = func(controller, requester string) OfflineTakeoverState {
			calls++
			if controller != "lisi" || requester != "wangwu" || s.db.Stats().InUse != 1 {
				t.Fatalf("事务内复核参数异常：%s，%s", controller, requester)
			}
			return tc.state
		}
		if _, err := s.DirectHandoff(ctx, in); !errors.Is(err, tc.want) || calls != 1 {
			t.Fatalf("在线状态 %+v 返回 %v，检查次数 %d", tc.state, err, calls)
		}
	}
	if got, hs := handoffDetail(t, s, a.ID); got != a || len(hs) != 0 {
		t.Fatalf("拦截后仍有写入：%+v，%+v", got, hs)
	}

	// 两人都看到李四离线。第二个事务必须检查刚接手的在线成员。
	in.CheckOfflineTakeover = func(controller, requester string) OfflineTakeoverState {
		return OfflineTakeoverState{HubAvailable: true, RequesterOnline: true, ControllerOnline: controller != "lisi"}
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, op := range []string{"zhangsan", "wangwu"} {
		go func() {
			input := in
			input.Operator, input.TargetMemberID = op, op
			<-start
			_, err := s.DirectHandoff(ctx, input)
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	got, hs := handoffDetail(t, s, a.ID)
	if first != nil || !errors.Is(second, ErrControllerOnline) || got.Revision != 2 ||
		len(hs) != 1 || hs[0].RequestedBy != got.ControllerID || hs[0].Status != "applied" {
		t.Fatalf("并发离线接管异常：%v，%v，%+v，%+v", first, second, got, hs)
	}
}

func TestHandoffFinishOrdersAndCards(t *testing.T) {
	for _, tc := range []struct {
		status      string
		finishFirst bool
	}{
		{"completed", true}, {"completed", false}, {"failed", false}, {"canceled", false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			s := handoffStore(t)
			ctx := t.Context()
			a := newTestAgentSession(t, s, "general")
			r, _ := startTestAgentRun(t, s, a)
			h := requestHandoff(t, s, a.ID, "wangwu")
			other := requestHandoff(t, s, a.ID, "zhangsan")
			approve := ResolveHandoffRequestInput{
				WorkspaceID: "default", SessionID: a.ID, RequestID: h.ID, Operator: "lisi", Action: "approve",
			}
			finish := FinishAgentRunInput{
				WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: tc.status, Summary: "运行结束", NowUTC: handoffTime,
			}
			var end FinishAgentRunResult
			var err error
			if tc.finishFirst {
				end, err = s.FinishAgentRun(ctx, finish)
				if err != nil || end.Session == nil || end.Session.Revision != 5 || end.Session.PendingHandoffCount != 2 ||
					end.Session.ControllerID != "lisi" || end.AppliedHandoff != nil || end.HandoffSummaryMsg != nil {
					t.Fatalf("先收尾异常：%+v，%v", end, err)
				}
			}
			result, err := s.ResolveHandoffRequest(ctx, approve)
			if err != nil || !slices.Equal(result.SupersededIDs, []string{other.ID}) ||
				!slices.Equal(result.SupersededRequesters, []string{"zhangsan"}) || result.Session.PendingHandoffCount != 0 {
				t.Fatalf("审批异常：%+v，%v", result, err)
			}
			applied, session, msg := result.Handoff, result.Session, result.SummaryMsg
			if !tc.finishFirst {
				if applied.Status != "scheduled" || applied.ScheduledRunID != r.ID || applied.AppliedAt != "" ||
					session.ScheduledHandoffTo != "wangwu" || session.ControllerID != "lisi" || session.Status != "running" ||
					session.Revision != 5 || msg != nil {
					t.Fatalf("软交接提前生效：%+v", result)
				}
				_, _, _, err = s.StartAgentRun(ctx, StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "lisi"})
				if !errors.Is(err, ErrHandoffAlreadyScheduled) {
					t.Fatalf("预约未阻止启动：%v", err)
				}
				_, _, err = s.CreateHandoffRequest(ctx, CreateHandoffRequestInput{WorkspaceID: "default", SessionID: a.ID, Operator: "zhangsan"})
				if !errors.Is(err, ErrHandoffAlreadyScheduled) {
					t.Fatalf("预约未阻止申请：%v", err)
				}
				for _, mode := range []string{"transfer", "takeover_owner", "takeover_offline"} {
					_, err := s.DirectHandoff(ctx, DirectHandoffInput{WorkspaceID: "default", SessionID: a.ID, Mode: mode, Operator: "zhangsan"})
					if !errors.Is(err, ErrHandoffAlreadyScheduled) {
						t.Fatalf("预约未阻止 %s：%v", mode, err)
					}
				}
				end, err = s.FinishAgentRun(ctx, finish)
				if err != nil || end.Session == nil || end.AppliedHandoff == nil || end.AppliedHandoff.AppliedAt != handoffTime ||
					end.AppliedHandoff.ScheduledRunID != r.ID || end.SupersededIDs == nil || end.SupersededRequesters == nil {
					t.Fatalf("预约未正确兑现：%+v，%v", end, err)
				}
				applied, session, msg = *end.AppliedHandoff, *end.Session, end.HandoffSummaryMsg
			}
			got, hs := handoffDetail(t, s, a.ID)
			if got != session || session.Revision != 6 || session.ControllerID != "wangwu" || session.Status != "idle" ||
				session.ScheduledHandoffTo != "" || session.LastRunStatus != tc.status || len(hs) != 2 ||
				hs[0] != applied || applied.Status != "applied" || hs[1].Status != "superseded" {
				t.Fatalf("终态未收敛：%+v，%+v", got, hs)
			}
			late, err := s.FinishAgentRun(ctx, finish)
			if err != nil || late.Updated || late.AppliedHandoff != nil || late.HandoffSummaryMsg != nil || late.SummaryMsg != nil {
				t.Fatalf("重复终态不应再广播：%+v，%v", late, err)
			}
			want := AgentHandoffCard{
				SessionID: a.ID, SessionTitle: a.Title, HandoffID: h.ID, Kind: "request",
				FromMemberID: "lisi", ToMemberID: "wangwu", Reason: "继续整理",
			}
			msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
			if err != nil || len(msgs) != 2 || end.SummaryMsg == nil || msg == nil ||
				msgs[0].AgentCard == nil || msgs[0].HandoffCard != nil || msgs[1].AgentCard != nil ||
				msgs[1].HandoffCard == nil || *msgs[1].HandoffCard != want || !reflect.DeepEqual(msgs[0], *end.SummaryMsg) ||
				!reflect.DeepEqual(msgs[1], *msg) || !strings.Contains(msg.Content, "李四") || !strings.Contains(msg.Content, "王五") {
				t.Fatalf("双卡读取异常：%+v，%v", msgs, err)
			}
			next, _, _, err := s.StartAgentRun(ctx, StartAgentRunInput{WorkspaceID: "default", SessionID: a.ID, Operator: "wangwu"})
			if err != nil || next.Revision != 7 {
				t.Fatalf("接管者无法续跑：%+v，%v", next, err)
			}
		})
	}
}

func scheduleTransfer(t *testing.T, s *Store, a AgentSessionRecord) (AgentRunRecord, AgentHandoffRecord) {
	t.Helper()
	r, _ := startTestAgentRun(t, s, a)
	result, err := s.DirectHandoff(t.Context(), DirectHandoffInput{
		WorkspaceID: "default", SessionID: a.ID, Operator: "lisi", Mode: "transfer", TargetMemberID: "wangwu",
	})
	if err != nil || result.Handoff.Status != "scheduled" || result.Handoff.ScheduledRunID != r.ID ||
		result.Session.Revision != 3 || result.Session.ControllerID != "lisi" || result.SummaryMsg != nil {
		t.Fatalf("预约移交异常：%+v，%v", result, err)
	}
	return r, result.Handoff
}

func TestHandoffRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recovery.db")
	var running, idle, changed, missing AgentSessionRecord
	t.Run("模拟中断与孤立预约", func(t *testing.T) {
		s := openTestStore(t, path)
		running = newTestAgentSession(t, s, "general")
		scheduleTransfer(t, s, running)
		for _, a := range []*AgentSessionRecord{&idle, &changed, &missing} {
			*a = newTestAgentSession(t, s, "tech")
			r, _ := scheduleTransfer(t, s, *a)
			// 模拟运行已收尾但预约未生效的旧状态。
			if _, err := s.db.Exec("UPDATE agent_runs SET status = 'completed' WHERE id = ?", r.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec("UPDATE agent_sessions SET status = 'idle' WHERE id = ?", a.ID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.db.Exec("UPDATE agent_sessions SET controller_id = 'zhangsan' WHERE id = ?", changed.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec("UPDATE agent_handoff_requests SET to_member_id = 'ghost' WHERE session_id = ?", missing.ID); err != nil {
			t.Fatal(err)
		}
	})
	s := openTestStore(t, path)
	ctx := t.Context()
	_, _, _, err := s.StartAgentRun(ctx, StartAgentRunInput{WorkspaceID: "default", SessionID: idle.ID, Operator: "lisi"})
	if !errors.Is(err, ErrHandoffAlreadyScheduled) {
		t.Fatalf("孤立预约未阻止启动：%v", err)
	}
	results, err := s.RecoverInterruptedAgentRuns(ctx, "default", handoffTime)
	if err != nil || len(results) != 1 || results[0].Run.Status != "failed" || results[0].Run.SessionID != running.ID ||
		results[0].AppliedHandoff == nil || results[0].HandoffSummaryMsg == nil || results[0].SummaryMsg == nil {
		t.Fatalf("中断恢复异常：%+v，%v", results, err)
	}
	again, err := s.RecoverInterruptedAgentRuns(ctx, "default", "")
	if err != nil || len(again) != 0 {
		t.Fatalf("重复恢复产生额外结果：%+v，%v", again, err)
	}
	for _, tc := range []struct {
		id, controller, status, appliedAt string
	}{
		{running.ID, "wangwu", "applied", handoffTime},
		{idle.ID, "wangwu", "applied", handoffTime},
		{changed.ID, "zhangsan", "superseded", ""},
		{missing.ID, "lisi", "superseded", ""},
	} {
		got, hs := handoffDetail(t, s, tc.id)
		if got.ControllerID != tc.controller || got.Status != "idle" || got.Revision != 4 || got.ScheduledHandoffTo != "" ||
			len(hs) != 1 || hs[0].Status != tc.status || hs[0].AppliedAt != tc.appliedAt {
			t.Fatalf("恢复结果异常：%+v，%+v", got, hs)
		}
	}
	msgs, _, err := s.ListMessages(ctx, "default", "tech", nil, 10)
	if err != nil || len(msgs) != 1 || msgs[0].HandoffCard == nil || msgs[0].HandoffCard.SessionID != idle.ID {
		t.Fatalf("孤立预约写卡异常：%+v，%v", msgs, err)
	}
	msgs, _, err = s.ListMessages(ctx, "default", "general", nil, 10)
	if err != nil || len(msgs) != 2 || msgs[0].AgentCard == nil || msgs[1].HandoffCard == nil {
		t.Fatalf("中断恢复双卡异常：%+v，%v", msgs, err)
	}
}

func TestHandoffFinishRollbackAndResidualRequests(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "general")
	r, h := scheduleTransfer(t, s, a)
	_, err := s.db.Exec(`
		INSERT INTO agent_handoff_requests
			(id, session_id, workspace_id, kind, from_member_id, to_member_id, requested_by, status, created_at)
		VALUES ('residual', ?, 'default', 'request', 'lisi', 'zhangsan', 'zhangsan', 'pending', CURRENT_TIMESTAMP)
	`, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec(`
		CREATE TRIGGER reject_handoff BEFORE INSERT ON messages WHEN NEW.handoff_id IS NOT NULL
		BEGIN SELECT RAISE(ABORT, '模拟移交卡写入失败'); END;
	`)
	if err != nil {
		t.Fatal(err)
	}
	in := FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "completed"}
	if _, err := s.FinishAgentRun(ctx, in); err == nil {
		t.Fatal("写卡失败未返回错误")
	}
	got, hs := handoffDetail(t, s, a.ID)
	msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
	if err != nil || len(msgs) != 0 || got.Status != "running" || got.LastRunStatus != "running" || got.Revision != 3 ||
		got.ControllerID != "lisi" || got.PendingHandoffCount != 1 || len(hs) != 2 || hs[0] != h || hs[1].Status != "pending" {
		t.Fatalf("终态未完整回滚：%+v，%+v，%+v，%v", got, hs, msgs, err)
	}
	if _, err := s.db.Exec("DROP TRIGGER reject_handoff"); err != nil {
		t.Fatal(err)
	}
	end, err := s.FinishAgentRun(ctx, in)
	if err != nil || end.Session == nil || end.Session.PendingHandoffCount != 0 || end.HandoffSummaryMsg == nil ||
		!slices.Equal(end.SupersededIDs, []string{"residual"}) || !slices.Equal(end.SupersededRequesters, []string{"zhangsan"}) {
		t.Fatalf("重试未处理残余申请：%+v，%v", end, err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	msg, err := insertHandoffSummary(ctx, tx, "default", *end.Session, *end.AppliedHandoff)
	if err != nil || msg != nil {
		t.Fatalf("重复移交卡不可广播：%+v，%v", msg, err)
	}
}

func TestHandoffRunBindingAndMissingChannel(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "tech")
	r, h := scheduleTransfer(t, s, a)
	if _, err := s.db.Exec("UPDATE agent_handoff_requests SET scheduled_run_id = 'other' WHERE id = ?", h.ID); err != nil {
		t.Fatal(err)
	}
	end, err := s.FinishAgentRun(ctx, FinishAgentRunInput{WorkspaceID: "default", SessionID: a.ID, RunID: r.ID, Status: "failed"})
	if err != nil || end.Session == nil || end.Session.ControllerID != "lisi" || end.Session.ScheduledHandoffTo != "wangwu" ||
		end.AppliedHandoff != nil || end.HandoffSummaryMsg != nil {
		t.Fatalf("错误兑现其他运行的预约：%+v，%v", end, err)
	}
	if _, err := s.db.Exec("DELETE FROM channels WHERE id = 'tech'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecoverInterruptedAgentRuns(ctx, "default", handoffTime); err != nil {
		t.Fatal(err)
	}
	got, hs := handoffDetail(t, s, a.ID)
	if got.ControllerID != "wangwu" || len(hs) != 1 || hs[0].Status != "applied" {
		t.Fatalf("频道已删除时恢复异常：%+v，%+v", got, hs)
	}
	result, err := s.DirectHandoff(ctx, DirectHandoffInput{
		WorkspaceID: "default", SessionID: a.ID, Operator: "wangwu", Mode: "transfer", TargetMemberID: "lisi",
	})
	if err != nil || result.Session.ControllerID != "lisi" || result.SummaryMsg != nil {
		t.Fatalf("频道已删除时直接移交异常：%+v，%v", result, err)
	}
}

func TestHandoffRequiresOnePendingUpdate(t *testing.T) {
	s := handoffStore(t)
	ctx := t.Context()
	a := newTestAgentSession(t, s, "general")
	h := requestHandoff(t, s, a.ID, "wangwu")
	// 模拟已读到待审申请，但条件更新未命中。
	_, err := s.db.Exec(`
		CREATE TRIGGER skip_resolution BEFORE UPDATE ON agent_handoff_requests
		WHEN OLD.status = 'pending' BEGIN SELECT RAISE(IGNORE); END;
	`)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"approve", "reject", "withdraw"} {
		in := ResolveHandoffRequestInput{WorkspaceID: "default", SessionID: a.ID, RequestID: h.ID, Operator: "lisi", Action: action}
		if action == "withdraw" {
			in.Operator = h.RequestedBy
		}
		if _, err := s.ResolveHandoffRequest(ctx, in); !errors.Is(err, ErrHandoffNotPending) {
			t.Fatalf("%s 未检查更新行数：%v", action, err)
		}
	}
	got, hs := handoffDetail(t, s, a.ID)
	msgs, _, err := s.ListMessages(ctx, "default", "general", nil, 10)
	if err != nil || len(msgs) != 0 || got.ControllerID != "lisi" || got.Revision != 2 || !slices.Equal(hs, []AgentHandoffRecord{h}) {
		t.Fatalf("零行更新产生副作用：%+v，%+v，%+v，%v", got, hs, msgs, err)
	}
}
