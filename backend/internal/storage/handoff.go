package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/realtime"
)

var (
	ErrInvalidTargetMember     = errors.New("移交目标不是工作空间成员")
	ErrInvalidReason           = errors.New("移交备注应为不超过 200 字且不含控制字符的有效文本")
	ErrInvalidAction           = errors.New("无效的审批操作")
	ErrInvalidMode             = errors.New("无效的移交方式")
	ErrForbiddenHandoffAction  = errors.New("仅申请人可以撤回申请")
	ErrNotWorkspaceOwner       = errors.New("当前成员不是工作空间管理员")
	ErrHandoffNotFound         = errors.New("移交申请不存在")
	ErrAlreadyController       = errors.New("目标成员已是当前控制者")
	ErrHandoffAlreadyPending   = errors.New("已有待审批的接管申请")
	ErrHandoffAlreadyScheduled = errors.New("会话已有预约移交")
	ErrHandoffNotPending       = errors.New("申请已不在待审批状态")
	ErrControllerOnline        = errors.New("控制者仍在线或处于离线宽限期")
	ErrPresenceWarmingUp       = errors.New("在线状态仍在启动保护期内")
	ErrRequesterOffline        = errors.New("接管者本人未在线")
	ErrServiceUnavailable      = errors.New("实时服务不可用")
)

type AgentHandoffRecord struct {
	ID             string `json:"id"`
	SessionID      string `json:"sessionId"`
	Kind           string `json:"kind"`
	FromMemberID   string `json:"fromMemberId"`
	ToMemberID     string `json:"toMemberId"`
	RequestedBy    string `json:"requestedBy"`
	ResolvedBy     string `json:"resolvedBy,omitempty"`
	ScheduledRunID string `json:"scheduledRunId,omitempty"`
	Status         string `json:"status"`
	Reason         string `json:"reason,omitempty"`
	CreatedAt      string `json:"createdAt"`
	ResolvedAt     string `json:"resolvedAt,omitempty"`
	AppliedAt      string `json:"appliedAt,omitempty"`
}

type OfflineTakeoverState = realtime.OfflineTakeoverState

// OfflineTakeoverChecker 在单连接事务内调用，只能读取内存中的在线状态。
type OfflineTakeoverChecker func(controllerID, requesterID string) OfflineTakeoverState

type CreateHandoffRequestInput struct {
	WorkspaceID string
	SessionID   string
	Operator    string
	Reason      string
	NowUTC      string
}

type ResolveHandoffRequestInput struct {
	WorkspaceID string
	SessionID   string
	RequestID   string
	Operator    string
	Action      string
	NowUTC      string
}

type DirectHandoffInput struct {
	WorkspaceID          string
	SessionID            string
	Operator             string
	Mode                 string
	TargetMemberID       string
	Reason               string
	NowUTC               string
	CheckOfflineTakeover OfflineTakeoverChecker `json:"-"`
}

type HandoffMutationResult struct {
	Session              AgentSessionRecord `json:"session"`
	Handoff              AgentHandoffRecord `json:"handoff"`
	SupersededIDs        []string           `json:"supersededIds"`
	SupersededRequesters []string           `json:"supersededRequesters"`
	SummaryMsg           *MessageRecord     `json:"summaryMessage,omitempty"`
}

const handoffColumns = `id, session_id, kind, from_member_id, to_member_id, requested_by,
	resolved_by, scheduled_run_id, status, reason, created_at, resolved_at, applied_at`

func scanHandoff(row interface{ Scan(...any) error }) (AgentHandoffRecord, error) {
	var h AgentHandoffRecord
	err := row.Scan(&h.ID, &h.SessionID, &h.Kind, &h.FromMemberID, &h.ToMemberID, &h.RequestedBy,
		&h.ResolvedBy, &h.ScheduledRunID, &h.Status, &h.Reason, &h.CreatedAt, &h.ResolvedAt, &h.AppliedAt)
	return h, err
}

func listHandoffs(ctx context.Context, tx *sql.Tx, workspaceID, sessionID string) ([]AgentHandoffRecord, error) {
	return readHandoffs(ctx, tx, "SELECT "+handoffColumns+` FROM agent_handoff_requests
		WHERE workspace_id = ? AND session_id = ? ORDER BY rowid ASC`, workspaceID, sessionID)
}

func readHandoffs(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]AgentHandoffRecord, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	handoffs := []AgentHandoffRecord{}
	for rows.Next() {
		h, err := scanHandoff(rows)
		if err != nil {
			return nil, err
		}
		handoffs = append(handoffs, h)
	}
	return handoffs, rows.Err()
}

func handoffSession(ctx context.Context, tx *sql.Tx, workspaceID, sessionID, operator string) (AgentSessionRecord, error) {
	if err := requireAgentOperator(ctx, tx, workspaceID, operator); err != nil {
		return AgentSessionRecord{}, err
	}
	return readWritableSession(ctx, tx, workspaceID, sessionID)
}

func newHandoff(a AgentSessionRecord, kind, operator, target, reason, now string) (AgentHandoffRecord, error) {
	reason = strings.TrimSpace(reason)
	if !utf8.ValidString(reason) || utf8.RuneCountInString(reason) > 200 ||
		strings.ContainsFunc(reason, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return AgentHandoffRecord{}, ErrInvalidReason
	}
	id, err := newRecordID()
	if err != nil {
		return AgentHandoffRecord{}, err
	}
	return AgentHandoffRecord{
		ID: id, SessionID: a.ID, Kind: kind, FromMemberID: a.ControllerID, ToMemberID: target,
		RequestedBy: operator, Status: "pending", Reason: reason, CreatedAt: fileTimestamp(now),
	}, nil
}

func insertHandoff(ctx context.Context, tx *sql.Tx, workspaceID string, h AgentHandoffRecord) error {
	var id string
	err := tx.QueryRowContext(ctx, `
		INSERT INTO agent_handoff_requests (workspace_id, `+handoffColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id, requested_by) WHERE status = 'pending' DO NOTHING
		ON CONFLICT(session_id) WHERE status = 'scheduled' DO NOTHING
		RETURNING id
	`, workspaceID, h.ID, h.SessionID, h.Kind, h.FromMemberID, h.ToMemberID, h.RequestedBy,
		h.ResolvedBy, h.ScheduledRunID, h.Status, h.Reason, h.CreatedAt, h.ResolvedAt, h.AppliedAt).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		if h.Status == "scheduled" {
			return ErrHandoffAlreadyScheduled
		}
		return ErrHandoffAlreadyPending
	}
	return err
}

func (s *Store) CreateHandoffRequest(ctx context.Context, in CreateHandoffRequestInput) (AgentSessionRecord, AgentHandoffRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AgentSessionRecord{}, AgentHandoffRecord{}, err
	}
	defer tx.Rollback()
	a, err := handoffSession(ctx, tx, in.WorkspaceID, in.SessionID, in.Operator)
	if err != nil {
		return AgentSessionRecord{}, AgentHandoffRecord{}, err
	}
	if a.ControllerID == in.Operator {
		return AgentSessionRecord{}, AgentHandoffRecord{}, ErrAlreadyController
	}
	if a.ScheduledHandoffTo != "" {
		return AgentSessionRecord{}, AgentHandoffRecord{}, ErrHandoffAlreadyScheduled
	}
	h, err := newHandoff(a, "request", in.Operator, in.Operator, in.Reason, in.NowUTC)
	if err != nil {
		return AgentSessionRecord{}, AgentHandoffRecord{}, err
	}
	if err := insertHandoff(ctx, tx, in.WorkspaceID, h); err != nil {
		return AgentSessionRecord{}, AgentHandoffRecord{}, err
	}
	a, err = advanceSession(ctx, tx, in.WorkspaceID, a.ID, a.ControllerID, h.CreatedAt)
	if err != nil {
		return AgentSessionRecord{}, AgentHandoffRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentSessionRecord{}, AgentHandoffRecord{}, err
	}
	return a, h, nil
}

// 审批和直接移交共用同一判定，以实际运行中的任务为准。
func approveHandoff(ctx context.Context, tx *sql.Tx, workspaceID string, a AgentSessionRecord, h *AgentHandoffRecord) error {
	if h.ToMemberID == a.ControllerID {
		return ErrAlreadyController
	}
	if a.ScheduledHandoffTo != "" {
		return ErrHandoffAlreadyScheduled
	}
	valid, err := hasMember(ctx, tx, workspaceID, h.ToMemberID)
	if err != nil {
		return err
	}
	if !valid {
		return ErrInvalidTargetMember
	}
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM agent_runs WHERE workspace_id = ? AND session_id = ? AND status = 'running'
	`, workspaceID, a.ID).Scan(&h.ScheduledRunID)
	if errors.Is(err, sql.ErrNoRows) {
		h.Status, h.AppliedAt = "applied", h.ResolvedAt
		return nil
	}
	if err != nil {
		return err
	}
	h.Status = "scheduled"
	return nil
}

func (s *Store) ResolveHandoffRequest(ctx context.Context, in ResolveHandoffRequestInput) (HandoffMutationResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return HandoffMutationResult{}, err
	}
	defer tx.Rollback()
	a, err := handoffSession(ctx, tx, in.WorkspaceID, in.SessionID, in.Operator)
	if err != nil {
		return HandoffMutationResult{}, err
	}
	h, err := scanHandoff(tx.QueryRowContext(ctx, "SELECT "+handoffColumns+` FROM agent_handoff_requests
		WHERE workspace_id = ? AND session_id = ? AND id = ? AND kind = 'request'
	`, in.WorkspaceID, a.ID, in.RequestID))
	if errors.Is(err, sql.ErrNoRows) {
		return HandoffMutationResult{}, ErrHandoffNotFound
	}
	if err != nil {
		return HandoffMutationResult{}, err
	}
	if h.Status != "pending" {
		return HandoffMutationResult{}, ErrHandoffNotPending
	}
	h.ResolvedBy, h.ResolvedAt = in.Operator, fileTimestamp(in.NowUTC)
	switch in.Action {
	case "approve", "reject":
		if in.Operator != a.ControllerID {
			return HandoffMutationResult{}, ErrNotSessionController
		}
		if in.Action == "approve" {
			if err := approveHandoff(ctx, tx, in.WorkspaceID, a, &h); err != nil {
				return HandoffMutationResult{}, err
			}
		} else {
			h.Status = "rejected"
		}
	case "withdraw":
		if in.Operator != h.RequestedBy {
			return HandoffMutationResult{}, ErrForbiddenHandoffAction
		}
		h.Status = "withdrawn"
	default:
		return HandoffMutationResult{}, ErrInvalidAction
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE agent_handoff_requests SET status = ?, resolved_by = ?, resolved_at = ?, applied_at = ?, scheduled_run_id = ?
		WHERE workspace_id = ? AND session_id = ? AND id = ? AND kind = 'request' AND status = 'pending'
	`, h.Status, h.ResolvedBy, h.ResolvedAt, h.AppliedAt, h.ScheduledRunID, in.WorkspaceID, a.ID, h.ID)
	if err != nil {
		return HandoffMutationResult{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return HandoffMutationResult{}, err
	}
	if n != 1 {
		return HandoffMutationResult{}, ErrHandoffNotPending
	}
	return commitHandoff(ctx, tx, in.WorkspaceID, a, h)
}

func checkOfflineTakeover(check OfflineTakeoverChecker, controller, requester string) error {
	if check == nil {
		return ErrServiceUnavailable
	}
	state := check(controller, requester)
	switch {
	case !state.HubAvailable:
		return ErrServiceUnavailable
	case state.StartupProtected:
		return ErrPresenceWarmingUp
	case !state.RequesterOnline:
		return ErrRequesterOffline
	case state.ControllerOnline || state.ControllerInGrace:
		return ErrControllerOnline
	}
	return nil
}

func (s *Store) DirectHandoff(ctx context.Context, in DirectHandoffInput) (HandoffMutationResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return HandoffMutationResult{}, err
	}
	defer tx.Rollback()
	a, err := handoffSession(ctx, tx, in.WorkspaceID, in.SessionID, in.Operator)
	if err != nil {
		return HandoffMutationResult{}, err
	}
	if a.ScheduledHandoffTo != "" {
		return HandoffMutationResult{}, ErrHandoffAlreadyScheduled
	}
	target := in.TargetMemberID
	switch in.Mode {
	case "transfer":
		if in.Operator != a.ControllerID {
			return HandoffMutationResult{}, ErrNotSessionController
		}
		if target == "" {
			return HandoffMutationResult{}, ErrInvalidTargetMember
		}
	case "takeover_offline":
		if in.Operator == a.ControllerID {
			return HandoffMutationResult{}, ErrAlreadyController
		}
		if target != "" && target != in.Operator {
			return HandoffMutationResult{}, ErrInvalidTargetMember
		}
		target = in.Operator
	case "takeover_owner":
		var role string
		err := tx.QueryRowContext(ctx, "SELECT role FROM members WHERE workspace_id = ? AND id = ?",
			in.WorkspaceID, in.Operator).Scan(&role)
		if err != nil {
			return HandoffMutationResult{}, err
		}
		if role != "owner" {
			return HandoffMutationResult{}, ErrNotWorkspaceOwner
		}
		if target == "" {
			target = in.Operator
		}
	default:
		return HandoffMutationResult{}, ErrInvalidMode
	}
	h, err := newHandoff(a, in.Mode, in.Operator, target, in.Reason, in.NowUTC)
	if err != nil {
		return HandoffMutationResult{}, err
	}
	h.ResolvedBy, h.ResolvedAt = in.Operator, h.CreatedAt
	if err := approveHandoff(ctx, tx, in.WorkspaceID, a, &h); err != nil {
		return HandoffMutationResult{}, err
	}
	if in.Mode == "takeover_offline" {
		if err := checkOfflineTakeover(in.CheckOfflineTakeover, a.ControllerID, in.Operator); err != nil {
			return HandoffMutationResult{}, err
		}
	}
	if err := insertHandoff(ctx, tx, in.WorkspaceID, h); err != nil {
		return HandoffMutationResult{}, err
	}
	return commitHandoff(ctx, tx, in.WorkspaceID, a, h)
}

func commitHandoff(ctx context.Context, tx *sql.Tx, workspaceID string, a AgentSessionRecord, h AgentHandoffRecord) (HandoffMutationResult, error) {
	result, err := updateHandoffSession(ctx, tx, workspaceID, a, h, h.ResolvedAt)
	if err != nil {
		return HandoffMutationResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return HandoffMutationResult{}, err
	}
	return result, nil
}

func advanceSession(ctx context.Context, tx *sql.Tx, workspaceID, sessionID, controllerID, now string) (AgentSessionRecord, error) {
	_, err := tx.ExecContext(ctx, `
		UPDATE agent_sessions SET controller_id = ?, updated_at = ?, revision = revision + 1
		WHERE workspace_id = ? AND id = ?
	`, controllerID, now, workspaceID, sessionID)
	if err != nil {
		return AgentSessionRecord{}, err
	}
	return readAgentSession(ctx, tx, workspaceID, sessionID)
}

// 同一次状态变化只推进一次版本。预约时先清理队列，真正生效时再切权、写卡。
func updateHandoffSession(ctx context.Context, tx *sql.Tx, workspaceID string, a AgentSessionRecord, h AgentHandoffRecord, now string) (HandoffMutationResult, error) {
	result := HandoffMutationResult{Handoff: h, SupersededIDs: []string{}, SupersededRequesters: []string{}}
	var err error
	if h.Status == "scheduled" || h.Status == "applied" {
		result.SupersededIDs, result.SupersededRequesters, err = supersedePendingHandoffsTx(ctx, tx, workspaceID, a.ID, h.ResolvedBy, now)
		if err != nil {
			return HandoffMutationResult{}, err
		}
	}
	if h.Status == "applied" {
		a.ControllerID = h.ToMemberID
	}
	result.Session, err = advanceSession(ctx, tx, workspaceID, a.ID, a.ControllerID, now)
	if err != nil {
		return HandoffMutationResult{}, err
	}
	if h.Status == "applied" && result.Session.ChannelID != "" {
		result.SummaryMsg, err = insertHandoffSummary(ctx, tx, workspaceID, result.Session, h)
		if err != nil {
			return HandoffMutationResult{}, err
		}
	}
	return result, nil
}

func supersedePendingHandoffsTx(ctx context.Context, tx *sql.Tx, workspaceID, sessionID, operator, now string) ([]string, []string, error) {
	rows, err := tx.QueryContext(ctx, `
		UPDATE agent_handoff_requests SET status = 'superseded', resolved_by = ?, resolved_at = ?
		WHERE workspace_id = ? AND session_id = ? AND status = 'pending'
		RETURNING id, requested_by
	`, operator, now, workspaceID, sessionID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	ids, requesters := []string{}, []string{}
	for rows.Next() {
		var id, requester string
		if err := rows.Scan(&id, &requester); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		requesters = append(requesters, requester)
	}
	return ids, requesters, rows.Err()
}

func insertHandoffSummary(ctx context.Context, tx *sql.Tx, workspaceID string, a AgentSessionRecord, h AgentHandoffRecord) (*MessageRecord, error) {
	card := &AgentHandoffCard{
		SessionID: a.ID, SessionTitle: a.Title, HandoffID: h.ID, Kind: h.Kind,
		FromMemberID: h.FromMemberID, ToMemberID: h.ToMemberID, Reason: h.Reason,
	}
	meta, err := json.Marshal(messageMetadata{HandoffCard: card})
	if err != nil {
		return nil, err
	}
	m := MessageRecord{
		WorkspaceID: workspaceID, ChannelID: a.ChannelID, SenderID: h.ResolvedBy,
		FileRefs: []MessageFileRef{}, CreatedAt: h.AppliedAt, HandoffCard: card,
	}
	// 频道已删除或同一移交已写卡时，不返回可广播的消息。
	err = tx.QueryRowContext(ctx, `
		INSERT INTO messages (workspace_id, channel_id, sender_id, content, created_at, meta_json, handoff_id)
		SELECT c.workspace_id, c.id, ?, COALESCE(f.name, ?) || ' 将会话「' || ? || '」控制权移交给 ' || COALESCE(t.name, ?),
			?, ?, ?
		FROM channels c
		LEFT JOIN members f ON f.workspace_id = c.workspace_id AND f.id = ?
		LEFT JOIN members t ON t.workspace_id = c.workspace_id AND t.id = ?
		WHERE c.workspace_id = ? AND c.id = ?
		ON CONFLICT(handoff_id) WHERE handoff_id IS NOT NULL DO NOTHING
		RETURNING id, content
	`, m.SenderID, h.FromMemberID, a.Title, h.ToMemberID, m.CreatedAt, string(meta), h.ID,
		h.FromMemberID, h.ToMemberID, workspaceID, a.ChannelID).Scan(&m.ID, &m.Content)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// 启动时先释放没有活跃运行的会话，再复核孤立预约。整个修复过程共用一个事务。
func (s *Store) recoverOrphanHandoffs(ctx context.Context, workspaceID, now string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		UPDATE agent_sessions SET status = 'idle', updated_at = ?, revision = revision + 1
		WHERE workspace_id = ? AND deleted_at IS NULL AND archived_at IS NULL AND status = 'running' AND NOT EXISTS (
			SELECT 1 FROM agent_runs WHERE session_id = agent_sessions.id AND status = 'running'
		)
	`, now, workspaceID)
	if err != nil {
		return err
	}
	orphans, err := readHandoffs(ctx, tx, "SELECT "+handoffColumns+` FROM agent_handoff_requests h
		WHERE h.workspace_id = ? AND h.status = 'scheduled' AND EXISTS (
			SELECT 1 FROM agent_sessions s
			WHERE s.id = h.session_id AND s.workspace_id = h.workspace_id AND s.status = 'idle'
				AND s.deleted_at IS NULL AND s.archived_at IS NULL
		) AND NOT EXISTS (
			SELECT 1 FROM agent_runs r WHERE r.session_id = h.session_id AND r.status = 'running'
		) ORDER BY h.rowid`, workspaceID)
	if err != nil {
		return err
	}
	for _, h := range orphans {
		a, err := readAgentSession(ctx, tx, workspaceID, h.SessionID)
		if err != nil {
			return err
		}
		valid, err := hasMember(ctx, tx, workspaceID, h.ToMemberID)
		if err != nil {
			return err
		}
		h.Status, h.AppliedAt = "superseded", ""
		if valid && a.ControllerID == h.FromMemberID && h.ToMemberID != a.ControllerID {
			h.Status, h.AppliedAt = "applied", now
		}
		err = tx.QueryRowContext(ctx, `
			UPDATE agent_handoff_requests SET status = ?, applied_at = ?
			WHERE workspace_id = ? AND session_id = ? AND id = ? AND status = 'scheduled'
			RETURNING id
		`, h.Status, h.AppliedAt, workspaceID, a.ID, h.ID).Scan(&h.ID)
		if err != nil {
			return err
		}
		if _, err := updateHandoffSession(ctx, tx, workspaceID, a, h, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}
