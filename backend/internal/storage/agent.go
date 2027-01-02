package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

var (
	ErrAgentSnapshotChanged = errors.New("会话已变更，请刷新后重试")
	ErrForbiddenModelChange = errors.New("仅控制者或工作空间管理员可切换模型")
	ErrAgentSessionNotFound = errors.New("Agent 会话不存在")
	ErrAgentRunNotFound     = errors.New("Agent 运行不存在")
	ErrNotSessionController = errors.New("当前成员不是会话控制者")
	ErrAgentRunInProgress   = errors.New("会话中已有运行中的任务")
)

// AgentSessionRecord 保存会话当前状态及最近一次运行的概况。
type AgentSessionRecord struct {
	ID                  string `json:"id"`
	Title               string `json:"title"`
	CreatorID           string `json:"creatorId"`
	ControllerID        string `json:"controllerId"`
	ChannelID           string `json:"channelId,omitempty"`
	Status              string `json:"status"`
	Provider            string `json:"provider"`
	Model               string `json:"model"`
	CreatedAt           string `json:"createdAt"`
	UpdatedAt           string `json:"updatedAt"`
	ArchivedAt          string `json:"archivedAt,omitempty"`
	ActiveRunProvider   string `json:"activeRunProvider,omitempty"`
	ActiveRunModel      string `json:"activeRunModel,omitempty"`
	LastRunID           string `json:"lastRunId,omitempty"`
	LastRunStatus       string `json:"lastRunStatus,omitempty"`
	Revision            int    `json:"revision"`
	PendingChangeCount  int    `json:"pendingChangeCount"`
	PendingChangesetID  string `json:"pendingChangesetId,omitempty"`
	PendingHandoffCount int    `json:"pendingHandoffCount"`
	ScheduledHandoffTo  string `json:"scheduledHandoffTo,omitempty"`
}

// AgentRunRecord 保存一次运行的进度和结果。
type AgentRunRecord struct {
	CredentialRef   string `json:"credentialRef,omitempty"`
	ErrorCode       string `json:"errorCode,omitempty"`
	InputTokens     int64  `json:"inputTokens,omitempty"`
	OutputTokens    int64  `json:"outputTokens,omitempty"`
	CachedTokens    int64  `json:"cachedTokens,omitempty"`
	ReasoningTokens int64  `json:"reasoningTokens,omitempty"`

	ID           string `json:"id"`
	SessionID    string `json:"sessionId"`
	TriggeredBy  string `json:"triggeredBy"`
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	Status       string `json:"status"`
	StepCount    int    `json:"stepCount"`
	MaxSteps     int    `json:"maxSteps"`
	Summary      string `json:"summary"`
	ErrorMessage string `json:"errorMessage,omitempty"`
	StartedAt    string `json:"startedAt"`
	FinishedAt   string `json:"finishedAt,omitempty"`
}

// AgentEventRecord 按全局递增编号记录可回放的事件。
type AgentEventRecord struct {
	ID           int64  `json:"id"`
	SessionID    string `json:"sessionId"`
	RunID        string `json:"runId"`
	Step         int    `json:"step"`
	Kind         string `json:"kind"`
	Role         string `json:"role"`
	ActorID      string `json:"actorId"`
	Content      string `json:"content"`
	Reasoning    string `json:"reasoning,omitempty"`
	ToolCallID   string `json:"toolCallId,omitempty"`
	ToolName     string `json:"toolName,omitempty"`
	ToolArgsJSON string `json:"toolArgsJson,omitempty"`
	ToolOK       bool   `json:"toolOk"`
	CreatedAt    string `json:"createdAt"`
}

// CreateAgentSessionInput 指定会话创建人和可选的摘要频道。
type CreateAgentSessionInput struct {
	WorkspaceID string `json:"workspaceId"`
	Title       string `json:"title"`
	Operator    string `json:"operator"`
	ChannelID   string `json:"channelId"`
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	NowUTC      string `json:"nowUtc"`
}

// StartAgentRunInput 指定本次运行的提示词和模型配置。
type StartAgentRunInput struct {
	ExpectedRevision int    `json:"expectedRevision"`
	ExpectedProvider string `json:"expectedProvider"`
	ExpectedModel    string `json:"expectedModel"`
	CredentialRef    string `json:"credentialRef"`
	WorkspaceID      string `json:"workspaceId"`
	SessionID        string `json:"sessionId"`
	Operator         string `json:"operator"`
	Prompt           string `json:"prompt"`
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	MaxSteps         int    `json:"maxSteps"`
	NowUTC           string `json:"nowUtc"`
}

// AppendAgentEventInput 保留工具参数原文，即使参数不是合法的 JSON。
type AppendAgentEventInput struct {
	WorkspaceID  string `json:"workspaceId"`
	SessionID    string `json:"sessionId"`
	RunID        string `json:"runId"`
	Step         int    `json:"step"`
	Kind         string `json:"kind"`
	Role         string `json:"role"`
	ActorID      string `json:"actorId"`
	Content      string `json:"content"`
	Reasoning    string `json:"reasoning"`
	ToolCallID   string `json:"toolCallId"`
	ToolName     string `json:"toolName"`
	ToolArgsJSON string `json:"toolArgsJson"`
	ToolOK       bool   `json:"toolOk"`
	NowUTC       string `json:"nowUtc"`
}

// FinishAgentRunInput 指定终态和摘要，步数不会回退。
type FinishAgentRunInput struct {
	CompactionEvent *AppendAgentEventInput `json:"-"` // 仅手动压缩成功时，在终态事务内持久化
	ErrorCode       string                 `json:"errorCode,omitempty"`
	InputTokens     int64                  `json:"inputTokens,omitempty"`
	OutputTokens    int64                  `json:"outputTokens,omitempty"`
	CachedTokens    int64                  `json:"cachedTokens,omitempty"`
	ReasoningTokens int64                  `json:"reasoningTokens,omitempty"`

	WorkspaceID  string `json:"workspaceId"`
	SessionID    string `json:"sessionId"`
	RunID        string `json:"runId"`
	Status       string `json:"status"`
	StepCount    int    `json:"stepCount"`
	Summary      string `json:"summary"`
	ErrorMessage string `json:"errorMessage"`
	NowUTC       string `json:"nowUtc"`
}

// FinishAgentRunResult 仅在实际写入摘要时返回可广播的消息。
type FinishAgentRunResult struct {
	CompactionEvent      *AgentEventRecord   `json:"compactionEvent,omitempty"`
	Updated              bool                `json:"updated"`
	Run                  AgentRunRecord      `json:"run"`
	SummaryMsg           *MessageRecord      `json:"summaryMsg"`
	Session              *AgentSessionRecord `json:"session,omitempty"`
	AppliedHandoff       *AgentHandoffRecord `json:"appliedHandoff,omitempty"`
	HandoffSummaryMsg    *MessageRecord      `json:"handoffSummaryMsg,omitempty"`
	SupersededIDs        []string            `json:"supersededIds"`
	SupersededRequesters []string            `json:"supersededRequesters"`
}

// 同一秒内可连续启动多次，按插入顺序区分时间相同的运行。
const agentSessionsSQL = `
	SELECT s.id, s.title, s.creator_id, s.controller_id, s.channel_id, s.status,
		s.provider, s.model, s.created_at, s.updated_at, COALESCE(s.archived_at, ''), COALESCE(r.id, ''), COALESCE(r.status, ''), s.revision,
 CASE WHEN r.status='running' THEN r.provider ELSE '' END,
 CASE WHEN r.status='running' THEN r.model ELSE '' END,
		COALESCE(c.id, ''), (SELECT COUNT(*) FROM agent_changeset_items i WHERE i.changeset_id = c.id),
		(SELECT COUNT(*) FROM agent_handoff_requests h
			WHERE h.session_id = s.id AND h.workspace_id = s.workspace_id AND h.status = 'pending'),
		COALESCE((SELECT to_member_id FROM agent_handoff_requests h
			WHERE h.session_id = s.id AND h.workspace_id = s.workspace_id AND h.status = 'scheduled'), '')
	FROM agent_sessions s
	LEFT JOIN agent_changesets c ON c.session_id = s.id AND c.workspace_id = s.workspace_id AND c.status = 'pending'
	LEFT JOIN agent_runs r ON r.id = (
		SELECT id FROM agent_runs WHERE session_id = s.id AND workspace_id = s.workspace_id
		ORDER BY (status='running') DESC, started_at DESC, rowid DESC LIMIT 1
	)
	WHERE s.workspace_id = ? AND s.deleted_at IS NULL`

const agentRunColumns = `id, session_id, triggered_by, provider, model, status, step_count,
	max_steps, summary, error_message, started_at, finished_at, credential_ref,error_code,input_tokens,output_tokens,cached_tokens,reasoning_tokens`

func scanAgentSession(row interface{ Scan(...any) error }) (AgentSessionRecord, error) {
	var a AgentSessionRecord
	err := row.Scan(&a.ID, &a.Title, &a.CreatorID, &a.ControllerID, &a.ChannelID, &a.Status,
		&a.Provider, &a.Model, &a.CreatedAt, &a.UpdatedAt, &a.ArchivedAt, &a.LastRunID, &a.LastRunStatus,
		&a.Revision, &a.ActiveRunProvider, &a.ActiveRunModel, &a.PendingChangesetID, &a.PendingChangeCount, &a.PendingHandoffCount, &a.ScheduledHandoffTo)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentSessionRecord{}, ErrAgentSessionNotFound
	}
	return a, err
}

func scanAgentRun(row interface{ Scan(...any) error }) (AgentRunRecord, error) {
	var r AgentRunRecord
	err := row.Scan(&r.ID, &r.SessionID, &r.TriggeredBy, &r.Provider, &r.Model, &r.Status,
		&r.StepCount, &r.MaxSteps, &r.Summary, &r.ErrorMessage, &r.StartedAt, &r.FinishedAt, &r.CredentialRef, &r.ErrorCode, &r.InputTokens, &r.OutputTokens, &r.CachedTokens, &r.ReasoningTokens)
	return r, err
}

// ListAgentSessions 按最近活动时间倒序列出工作空间中的会话。
func (s *Store) ListAgentSessions(ctx context.Context, workspaceID, scope string) ([]AgentSessionRecord, error) {
	query := agentSessionsSQL
	switch scope {
	case "", "active":
		query += " AND s.archived_at IS NULL"
	case "archived":
		query += " AND s.archived_at IS NOT NULL"
	case "all":
	default:
		return nil, ErrInvalidSessionScope
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY s.updated_at DESC, s.id DESC", workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []AgentSessionRecord{}
	for rows.Next() {
		a, err := scanAgentSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, a)
	}
	return sessions, rows.Err()
}

func requireAgentOperator(ctx context.Context, tx *sql.Tx, workspaceID, operator string) error {
	if operator == "" {
		return ErrInvalidOperator
	}
	_, err := resolveOperator(ctx, tx, workspaceID, operator)
	return err
}

// CreateAgentSession 将创建者设为初始控制者。
func (s *Store) CreateAgentSession(ctx context.Context, in CreateAgentSessionInput) (AgentSessionRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AgentSessionRecord{}, err
	}
	defer tx.Rollback()
	if err := requireAgentOperator(ctx, tx, in.WorkspaceID, in.Operator); err != nil {
		return AgentSessionRecord{}, err
	}
	if in.ChannelID != "" {
		if err := requireChannel(ctx, tx, in.WorkspaceID, in.ChannelID); err != nil {
			return AgentSessionRecord{}, err
		}
	}
	id, err := newRecordID()
	if err != nil {
		return AgentSessionRecord{}, err
	}
	if in.Provider == "" {
		in.Provider = "mock"
	}
	now := fileTimestamp(in.NowUTC)
	a := AgentSessionRecord{
		ID: id, Title: in.Title, CreatorID: in.Operator, ControllerID: in.Operator,
		ChannelID: in.ChannelID, Status: "idle", Provider: in.Provider, Model: in.Model,
		CreatedAt: now, UpdatedAt: now, Revision: 1,
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO agent_sessions (id, workspace_id, title, creator_id, controller_id,
			channel_id, provider, model, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, id, in.WorkspaceID, a.Title, a.CreatorID, a.ControllerID, a.ChannelID, a.Provider, a.Model, now, now)
	if err != nil {
		return AgentSessionRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentSessionRecord{}, err
	}
	return a, nil
}

func listAgentRuns(ctx context.Context, tx *sql.Tx, workspaceID, sessionID string) ([]AgentRunRecord, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+agentRunColumns+` FROM agent_runs
		WHERE workspace_id = ? AND session_id = ? ORDER BY started_at, rowid`, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []AgentRunRecord{}
	for rows.Next() {
		r, err := scanAgentRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// 调用方在同一事务内校验会话归属。负数限制表示读取全部事件。
func readAgentEvents(ctx context.Context, tx *sql.Tx, sessionID string, afterID int64, limit int) ([]AgentEventRecord, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, session_id, run_id, step, kind, role, actor_id, content, reasoning,
			tool_call_id, tool_name, tool_args_json, tool_ok, created_at
		FROM agent_events WHERE session_id = ? AND id > ? ORDER BY id ASC LIMIT ?
	`, sessionID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []AgentEventRecord{}
	for rows.Next() {
		var e AgentEventRecord
		if err := rows.Scan(&e.ID, &e.SessionID, &e.RunID, &e.Step, &e.Kind, &e.Role, &e.ActorID,
			&e.Content, &e.Reasoning, &e.ToolCallID, &e.ToolName, &e.ToolArgsJSON, &e.ToolOK, &e.CreatedAt); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// GetAgentSessionDetail 从同一快照读取会话、运行记录和游标之后的一页事件。
func (s *Store) GetAgentSessionDetail(ctx context.Context, workspaceID, sessionID string, afterEventID int64, limit int) (AgentSessionRecord, []AgentRunRecord, []AgentEventRecord, bool, error) {
	a, runs, events, _, more, err := s.GetAgentSessionDetailWithHandoffs(ctx, workspaceID, sessionID, afterEventID, limit)
	return a, runs, events, more, err
}

func readAgentSession(ctx context.Context, tx *sql.Tx, workspaceID, sessionID string) (AgentSessionRecord, error) {
	return scanAgentSession(tx.QueryRowContext(ctx, agentSessionsSQL+" AND s.id = ?", workspaceID, sessionID))
}

// GetAgentSessionDetailWithHandoffs 用同一快照读取完整交接记录，游标仅限制事件。
func (s *Store) GetAgentSessionDetailWithHandoffs(ctx context.Context, workspaceID, sessionID string, afterEventID int64, limit int) (AgentSessionRecord, []AgentRunRecord, []AgentEventRecord, []AgentHandoffRecord, bool, error) {
	d, err := s.AgentSessionDetail(ctx, workspaceID, sessionID, afterEventID, limit)
	return d.Session, d.Runs, d.Events, d.Handoffs, d.HasMore, err
}

func (s *Store) AgentSessionDetail(ctx context.Context, workspaceID, sessionID string, afterEventID int64, limit int) (d AgentDetail, err error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return AgentDetail{}, err
	}
	defer tx.Rollback()
	a, err := readAgentSession(ctx, tx, workspaceID, sessionID)
	if err != nil {
		return AgentDetail{}, err
	}
	runs, err := listAgentRuns(ctx, tx, workspaceID, sessionID)
	if err != nil {
		return AgentDetail{}, err
	}
	if limit <= 0 {
		limit = 200
	}
	limit = min(limit, 500)
	events, err := readAgentEvents(ctx, tx, sessionID, afterEventID, limit+1)
	if err != nil {
		return AgentDetail{}, err
	}
	more := len(events) > limit
	if more {
		events = events[:limit]
	}
	handoffs, err := listHandoffs(ctx, tx, workspaceID, sessionID)
	if err != nil {
		return AgentDetail{}, err
	}
	d.Session, d.Runs, d.Events, d.Handoffs, d.HasMore = a, runs, events, handoffs, more
	d.PendingChangeset, d.ChangesetHistory, err = readChangesets(ctx, tx, workspaceID, sessionID, "", true)
	return d, err
}

// ListAgentSessionEvents 为重建上下文读取完整历史。
func (s *Store) ListAgentSessionEvents(ctx context.Context, workspaceID, sessionID string) ([]AgentEventRecord, error) {
	events, _, err := s.AgentHistory(ctx, workspaceID, sessionID)
	return events, err
}

type RunModel struct{ Provider, Model string }

// AgentHistory 在同一快照中取得每轮实际模型，不能从当前会话默认值反推。
func (s *Store) AgentHistory(ctx context.Context, workspaceID, sessionID string) ([]AgentEventRecord, map[string]RunModel, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	if _, err = readAgentSession(ctx, tx, workspaceID, sessionID); err != nil {
		return nil, nil, err
	}
	return readAgentHistory(ctx, tx, workspaceID, sessionID)
}

// AgentCompactionHistory 在同一只读快照内先校验启动资格，再加载历史，避免空压绕过权限。
func (s *Store) AgentCompactionHistory(ctx context.Context, workspaceID, sessionID, operator string) (AgentSessionRecord, []AgentEventRecord, map[string]RunModel, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return AgentSessionRecord{}, nil, nil, err
	}
	defer tx.Rollback()
	a, err := checkRunStart(ctx, tx, workspaceID, sessionID, operator)
	if err != nil {
		return AgentSessionRecord{}, nil, nil, err
	}
	events, models, err := readAgentHistory(ctx, tx, workspaceID, sessionID)
	return a, events, models, err
}

func readAgentHistory(ctx context.Context, tx *sql.Tx, workspaceID, sessionID string) ([]AgentEventRecord, map[string]RunModel, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id,provider,model FROM agent_runs WHERE workspace_id=? AND session_id=?", workspaceID, sessionID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	models := map[string]RunModel{}
	for rows.Next() {
		var id string
		var m RunModel
		if err := rows.Scan(&id, &m.Provider, &m.Model); err != nil {
			return nil, nil, err
		}
		models[id] = m
	}
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	events, err := readAgentEvents(ctx, tx, sessionID, 0, -1)
	return events, models, err
}

// StartAgentRun 在同一事务内取得运行资格、记录提示词并更新会话。
func (s *Store) StartAgentRun(ctx context.Context, in StartAgentRunInput) (AgentSessionRecord, AgentRunRecord, AgentEventRecord, error) {
	return s.startAgentRun(ctx, in, false)
}

// StartAgentCompactionRun 复用同一把会话锁和模型快照校验，不伪造用户消息。
func (s *Store) StartAgentCompactionRun(ctx context.Context, in StartAgentRunInput) (AgentSessionRecord, AgentRunRecord, error) {
	a, r, _, err := s.startAgentRun(ctx, in, true)
	return a, r, err
}

func checkRunStart(ctx context.Context, tx *sql.Tx, workspaceID, sessionID, operator string) (AgentSessionRecord, error) {
	if err := requireAgentOperator(ctx, tx, workspaceID, operator); err != nil {
		return AgentSessionRecord{}, err
	}
	a, err := readWritableSession(ctx, tx, workspaceID, sessionID)
	if err != nil {
		return AgentSessionRecord{}, err
	}
	if a.ScheduledHandoffTo != "" {
		return AgentSessionRecord{}, ErrHandoffAlreadyScheduled
	}
	if a.ControllerID != operator {
		return AgentSessionRecord{}, ErrNotSessionController
	}
	if a.Status == "running" {
		return AgentSessionRecord{}, ErrAgentRunInProgress
	}
	return a, nil
}

func (s *Store) startAgentRun(ctx context.Context, in StartAgentRunInput, compact bool) (AgentSessionRecord, AgentRunRecord, AgentEventRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AgentSessionRecord{}, AgentRunRecord{}, AgentEventRecord{}, err
	}
	defer tx.Rollback()
	a, err := checkRunStart(ctx, tx, in.WorkspaceID, in.SessionID, in.Operator)
	if err != nil {
		return AgentSessionRecord{}, AgentRunRecord{}, AgentEventRecord{}, err
	}
	if in.ExpectedRevision != 0 || in.ExpectedProvider != "" || in.ExpectedModel != "" {
		if a.Revision != in.ExpectedRevision || a.Provider != in.ExpectedProvider || a.Model != in.ExpectedModel {
			return AgentSessionRecord{}, AgentRunRecord{}, AgentEventRecord{}, ErrAgentSnapshotChanged
		}
		in.Provider, in.Model = a.Provider, a.Model
	}
	id, err := newRecordID()
	if err != nil {
		return AgentSessionRecord{}, AgentRunRecord{}, AgentEventRecord{}, err
	}
	if compact {
		in.MaxSteps = 0
		in.Provider, in.Model = a.Provider, a.Model
	} else if in.MaxSteps <= 0 {
		in.MaxSteps = 12
	}
	if in.Provider == "" {
		in.Provider = a.Provider
		if in.Model == "" {
			in.Model = a.Model
		}
	}
	now := fileTimestamp(in.NowUTC)
	// 仅部分唯一索引冲突映射为运行中，其他约束错误原样返回。
	r, err := scanAgentRun(tx.QueryRowContext(ctx, `
		INSERT INTO agent_runs (id, session_id, workspace_id, triggered_by, provider, model, status, step_count, max_steps, started_at, credential_ref)
		VALUES (?, ?, ?, ?, ?, ?, 'running', 0, ?, ?, ?)
		ON CONFLICT(session_id) WHERE status = 'running' DO NOTHING
		RETURNING `+agentRunColumns, id, a.ID, in.WorkspaceID, in.Operator, in.Provider, in.Model, in.MaxSteps, now, in.CredentialRef))
	if errors.Is(err, sql.ErrNoRows) {
		return AgentSessionRecord{}, AgentRunRecord{}, AgentEventRecord{}, ErrAgentRunInProgress
	}
	if err != nil {
		return AgentSessionRecord{}, AgentRunRecord{}, AgentEventRecord{}, err
	}
	var e AgentEventRecord
	if !compact {
		e, err = insertAgentEvent(ctx, tx, AgentEventRecord{
			SessionID: a.ID, RunID: id, Kind: "user_message", Role: "user",
			ActorID: in.Operator, Content: in.Prompt, ToolOK: true, CreatedAt: now,
		})
		if err != nil {
			return AgentSessionRecord{}, AgentRunRecord{}, AgentEventRecord{}, err
		}
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE agent_sessions SET status = 'running', updated_at = ?, revision = revision + 1
		WHERE id = ? AND workspace_id = ?
	`, now, a.ID, in.WorkspaceID)
	if err != nil {
		return AgentSessionRecord{}, AgentRunRecord{}, AgentEventRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentSessionRecord{}, AgentRunRecord{}, AgentEventRecord{}, err
	}
	a.Status, a.ActiveRunProvider, a.ActiveRunModel, a.UpdatedAt = r.Status, r.Provider, r.Model, now
	a.LastRunID, a.LastRunStatus = r.ID, r.Status
	a.Revision++
	return a, r, e, nil
}

// GetAgentRunController 返回运行所属会话、当前控制者和运行状态。
func (s *Store) GetAgentRunController(ctx context.Context, workspaceID, runID string) (sessionID, controllerID, status string, err error) {
	var archived, deleted bool
	err = s.db.QueryRowContext(ctx, `
		SELECT r.session_id, s.controller_id, r.status, s.archived_at IS NOT NULL, s.deleted_at IS NOT NULL
		FROM agent_runs r
		JOIN agent_sessions s ON s.id = r.session_id AND s.workspace_id = r.workspace_id
		WHERE r.workspace_id = ? AND r.id = ?
	`, workspaceID, runID).Scan(&sessionID, &controllerID, &status, &archived, &deleted)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", "", "", ErrAgentRunNotFound
	case err != nil:
		return "", "", "", err
	case deleted:
		return "", "", "", ErrAgentSessionNotFound
	case archived:
		return "", "", "", ErrAgentSessionArchived
	}
	return
}

func insertAgentEvent(ctx context.Context, tx *sql.Tx, e AgentEventRecord) (AgentEventRecord, error) {
	err := tx.QueryRowContext(ctx, `
		INSERT INTO agent_events (session_id, run_id, step, kind, role, actor_id, content,
			reasoning, tool_call_id, tool_name, tool_args_json, tool_ok, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id
	`, e.SessionID, e.RunID, e.Step, e.Kind, e.Role, e.ActorID, e.Content, e.Reasoning,
		e.ToolCallID, e.ToolName, e.ToolArgsJSON, e.ToolOK, e.CreatedAt).Scan(&e.ID)
	return e, err
}

// AppendAgentEvent 仅为当前仍在运行的任务追加事件，避免迟到事件改写终态步数。
func (s *Store) AppendAgentEvent(ctx context.Context, in AppendAgentEventInput) (AgentEventRecord, error) {
	if in.Kind == "compaction_summary" {
		in.Step, in.Role, in.ActorID = 0, "system", "agent"
	}
	events, err := s.appendAgentEvents(ctx, in, nil)
	if err != nil {
		return AgentEventRecord{}, err
	}
	return events[0], nil
}

type AgentToolCall struct{ ID, Name, Arguments string }

// AppendAssistantStep 保证历史中不会出现只写入部分调用的助手步。
func (s *Store) AppendAssistantStep(ctx context.Context, in AppendAgentEventInput, calls []AgentToolCall) ([]AgentEventRecord, error) {
	in.Kind, in.Role, in.ToolOK = "assistant_message", "assistant", true
	return s.appendAgentEvents(ctx, in, calls)
}

func (s *Store) appendAgentEvents(ctx context.Context, in AppendAgentEventInput, calls []AgentToolCall) ([]AgentEventRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRowContext(ctx, `
		UPDATE agent_runs SET step_count = MAX(step_count, ?)
		WHERE id = ? AND session_id = ? AND workspace_id = ? AND status = 'running' AND max_steps != 0
		AND EXISTS (SELECT 1 FROM agent_sessions s WHERE s.id = agent_runs.session_id
			AND s.workspace_id = agent_runs.workspace_id AND s.archived_at IS NULL AND s.deleted_at IS NULL)
		RETURNING id
	`, in.Step, in.RunID, in.SessionID, in.WorkspaceID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAgentRunNotFound
	}
	if err != nil {
		return nil, err
	}
	e := AgentEventRecord{
		SessionID: in.SessionID, RunID: id, Step: in.Step, Kind: in.Kind, Role: in.Role,
		ActorID: in.ActorID, Content: in.Content, Reasoning: in.Reasoning, ToolCallID: in.ToolCallID,
		ToolName: in.ToolName, ToolArgsJSON: in.ToolArgsJSON, ToolOK: in.ToolOK, CreatedAt: fileTimestamp(in.NowUTC),
	}
	saved, err := insertAgentEvent(ctx, tx, e)
	if err != nil {
		return nil, err
	}
	events := []AgentEventRecord{saved}
	for _, c := range calls {
		call, err := insertAgentEvent(ctx, tx, AgentEventRecord{
			SessionID: e.SessionID, RunID: e.RunID, Step: e.Step, Role: "assistant", ActorID: e.ActorID,
			Kind: "tool_call", ToolCallID: c.ID, ToolName: c.Name, ToolArgsJSON: c.Arguments, ToolOK: true, CreatedAt: e.CreatedAt,
		})
		if err != nil {
			return nil, err
		}
		events = append(events, call)
	}
	_, err = tx.ExecContext(ctx, "UPDATE agent_sessions SET updated_at = ? WHERE id = ? AND workspace_id = ?",
		e.CreatedAt, e.SessionID, in.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return events, nil
}

// FinishAgentRun 只允许首次终态更新释放会话并写入摘要。
func (s *Store) FinishAgentRun(ctx context.Context, in FinishAgentRunInput) (FinishAgentRunResult, error) {
	if in.Status == "" || in.Status == "running" {
		return FinishAgentRunResult{}, errors.New("必须指定运行终态")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return FinishAgentRunResult{}, err
	}
	defer tx.Rollback()
	r, err := scanAgentRun(tx.QueryRowContext(ctx, `
		UPDATE agent_runs SET status = ?, step_count = CASE WHEN max_steps = 0 THEN 0 ELSE MAX(step_count, ?) END, summary = ?, error_message = ?,error_code=?,input_tokens=?,output_tokens=?,cached_tokens=?,reasoning_tokens=?, finished_at = ?
		WHERE id = ? AND session_id = ? AND workspace_id = ? AND status = 'running'
		RETURNING `+agentRunColumns, in.Status, in.StepCount, in.Summary, in.ErrorMessage, in.ErrorCode, max(in.InputTokens, 0), max(in.OutputTokens, 0), max(in.CachedTokens, 0), max(in.ReasoningTokens, 0),
		fileTimestamp(in.NowUTC), in.RunID, in.SessionID, in.WorkspaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return FinishAgentRunResult{}, nil
	}
	if err != nil {
		return FinishAgentRunResult{}, err
	}
	a := AgentSessionRecord{ID: r.SessionID}
	err = tx.QueryRowContext(ctx, `
		UPDATE agent_sessions SET status = 'idle' WHERE id = ? AND workspace_id = ?
		AND deleted_at IS NULL AND archived_at IS NULL
		RETURNING title, channel_id, controller_id
	`, r.SessionID, in.WorkspaceID).Scan(&a.Title, &a.ChannelID, &a.ControllerID)
	if errors.Is(err, sql.ErrNoRows) {
		// 异常遗留的运行只收尾账本，不写卡、兑现预约或广播隐藏会话。
		return FinishAgentRunResult{}, tx.Commit()
	}
	if err != nil {
		return FinishAgentRunResult{}, err
	}
	result := FinishAgentRunResult{Updated: true, Run: r}
	// 只信任持久化的运行类型，恢复流程同样跳过任务卡，预约移交仍照常兑现。
	if r.MaxSteps == 0 && r.Status == "completed" && in.CompactionEvent != nil {
		e, err := insertAgentEvent(ctx, tx, AgentEventRecord{
			SessionID: r.SessionID, RunID: r.ID, Step: 0, Kind: "compaction_summary", Role: "system", ActorID: "agent",
			Content: in.CompactionEvent.Content, ToolArgsJSON: in.CompactionEvent.ToolArgsJSON, CreatedAt: r.FinishedAt,
		})
		if err != nil {
			return FinishAgentRunResult{}, err
		}
		result.CompactionEvent = &e
	}
	if r.MaxSteps != 0 && a.ChannelID != "" {
		result.SummaryMsg, err = insertAgentSummary(ctx, tx, in.WorkspaceID, a.ChannelID, a.Title, r)
		if err != nil {
			return FinishAgentRunResult{}, err
		}
	}
	// 只兑现绑定本次运行的预约，迟到的终态不能切换其他运行的控制权。
	h, err := scanHandoff(tx.QueryRowContext(ctx, `
		UPDATE agent_handoff_requests SET status = 'applied', applied_at = ?
		WHERE workspace_id = ? AND session_id = ? AND scheduled_run_id = ? AND status = 'scheduled'
		RETURNING `+handoffColumns, r.FinishedAt, in.WorkspaceID, a.ID, r.ID))
	if err == nil {
		result.AppliedHandoff = &h
	} else if !errors.Is(err, sql.ErrNoRows) {
		return FinishAgentRunResult{}, err
	}
	change, err := updateHandoffSession(ctx, tx, in.WorkspaceID, a, h, r.FinishedAt)
	if err != nil {
		return FinishAgentRunResult{}, err
	}
	result.Session, result.HandoffSummaryMsg = &change.Session, change.SummaryMsg
	result.SupersededIDs, result.SupersededRequesters = change.SupersededIDs, change.SupersededRequesters
	if err := tx.Commit(); err != nil {
		return FinishAgentRunResult{}, err
	}
	return result, nil
}

func insertAgentSummary(ctx context.Context, tx *sql.Tx, workspaceID, channelID, title string, r AgentRunRecord) (*MessageRecord, error) {
	card := &AgentMessageCard{
		SessionID: r.SessionID, SessionTitle: title, RunID: r.ID,
		Status: r.Status, StepCount: r.StepCount, Summary: r.Summary,
	}
	meta, err := json.Marshal(messageMetadata{AgentCard: card})
	if err != nil {
		return nil, err
	}
	m := MessageRecord{
		WorkspaceID: workspaceID, ChannelID: channelID, SenderID: r.TriggeredBy,
		Content: r.Summary, FileRefs: []MessageFileRef{}, CreatedAt: r.FinishedAt, AgentCard: card,
	}
	// 频道已删除或摘要已存在时不返回消息，避免重复广播。
	err = tx.QueryRowContext(ctx, `
		INSERT OR IGNORE INTO messages (workspace_id, channel_id, sender_id, content, created_at, meta_json, agent_run_id)
		SELECT workspace_id, id, ?, ?, ?, ?, ? FROM channels WHERE workspace_id = ? AND id = ?
		RETURNING id
	`, m.SenderID, m.Content, m.CreatedAt, string(meta), r.ID, workspaceID, channelID).Scan(&m.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// 先读完并关闭游标，逐条收尾时才能重新取得唯一的数据库连接。
func interruptedAgentRuns(ctx context.Context, db *sql.DB, workspaceID string) ([]FinishAgentRunInput, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, session_id FROM agent_runs WHERE workspace_id = ? AND status = 'running' ORDER BY rowid
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []FinishAgentRunInput
	for rows.Next() {
		var in FinishAgentRunInput
		if err := rows.Scan(&in.RunID, &in.SessionID); err != nil {
			return nil, err
		}
		pending = append(pending, in)
	}
	return pending, rows.Err()
}

// RecoverInterruptedAgentRuns 在服务启动时回收上次中断的运行，并修复孤立的运行中会话。
func (s *Store) RecoverInterruptedAgentRuns(ctx context.Context, workspaceID, nowUTC string) ([]FinishAgentRunResult, error) {
	pending, err := interruptedAgentRuns(ctx, s.db, workspaceID)
	if err != nil {
		return nil, err
	}
	const reason = "服务重启导致任务中断"
	now := fileTimestamp(nowUTC)
	results := make([]FinishAgentRunResult, 0, len(pending))
	for _, in := range pending {
		in.WorkspaceID, in.NowUTC = workspaceID, now
		in.ErrorCode = "RUN_INTERRUPTED"
		in.Status, in.Summary, in.ErrorMessage = "failed", reason, reason
		result, err := s.FinishAgentRun(ctx, in)
		if err != nil {
			return results, err
		}
		if result.Updated {
			results = append(results, result)
		}
	}
	return results, s.recoverOrphanHandoffs(ctx, workspaceID, now)
}

func (s *Store) GetAgentSession(ctx context.Context, workspaceID, sessionID string) (AgentSessionRecord, error) {
	return scanAgentSession(s.db.QueryRowContext(ctx, agentSessionsSQL+" AND s.id = ?", workspaceID, sessionID))
}

type UpdateAgentSessionModelInput struct {
	WorkspaceID, SessionID, Operator, Provider, Model string
}

type UpdateAgentSessionModelResult struct {
	Session     AgentSessionRecord `json:"session"`
	EffectiveOn string             `json:"effectiveOn"`
}

// UpdateAgentSessionModel 与启动、结束共用事务边界，生效时点取自本次更新快照。
func (s *Store) UpdateAgentSessionModel(ctx context.Context, in UpdateAgentSessionModelInput) (UpdateAgentSessionModelResult, error) {
	var result UpdateAgentSessionModelResult
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	role, err := agentOperatorRole(ctx, tx, in.WorkspaceID, in.Operator)
	if err != nil {
		return result, err
	}
	a, err := readWritableSession(ctx, tx, in.WorkspaceID, in.SessionID)
	if err != nil {
		return result, err
	}
	if in.Operator != a.ControllerID && role != "owner" {
		return result, ErrForbiddenModelChange
	}
	if a.ScheduledHandoffTo != "" {
		return result, ErrHandoffAlreadyScheduled
	}
	a.Provider, a.Model, a.UpdatedAt = in.Provider, in.Model, fileTimestamp("")
	a.Revision++
	_, err = tx.ExecContext(ctx, "UPDATE agent_sessions SET provider=?,model=?,updated_at=?,revision=revision+1 WHERE workspace_id=? AND id=?", a.Provider, a.Model, a.UpdatedAt, in.WorkspaceID, a.ID)
	if err != nil {
		return result, err
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	result.Session, result.EffectiveOn = a, "immediate"
	if a.Status == "running" {
		result.EffectiveOn = "next_run"
	}
	return result, nil
}
