package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
)

type ReviewInput struct {
	WorkspaceID, SessionID, ChangesetID string
	Operator, Summary                  string
	ExpectedRevision                   int
	Paths                              []string // nil 表示全选
}

type ReviewPlan struct {
	Session AgentSessionRecord
	Items   []AgentChangesetItem
}

type AppliedFile struct {
	Path    string `json:"path"`
	Action  string `json:"action"`
	Version int    `json:"version"`
}

type CommitResult struct {
	Session        AgentSessionRecord     `json:"session"`
	Committed      AgentChangesetSummary  `json:"committed"`
	Pending        *AgentChangesetSummary `json:"pending"`
	AppliedFiles   []AppliedFile          `json:"appliedFiles"`
	SummaryMessage *MessageRecord         `json:"summaryMessage,omitempty"`
}

type DiscardResult struct {
	Session        AgentSessionRecord     `json:"session"`
	Pending        *AgentChangesetSummary `json:"pending"`
	DiscardedPaths []string               `json:"discardedPaths"`
}

func (in ReviewInput) selection() (map[string]bool, error) {
	if strings.TrimSpace(in.Operator) == "" {
		return nil, ErrInvalidOperator
	}
	if in.ExpectedRevision < 1 {
		return nil, ErrInvalidSelection
	}
	if in.Paths == nil {
		return nil, nil
	}
	if len(in.Paths) == 0 {
		return nil, ErrEmptySelection
	}
	keys := make(map[string]bool, len(in.Paths))
	for _, raw := range in.Paths {
		name, err := safepath.ValidateUserPath(raw)
		key := safepath.PathKey(name)
		if err != nil || safepath.SensitiveAgentPath(name) || keys[key] {
			return nil, ErrInvalidSelection
		}
		keys[key] = true
	}
	return keys, nil
}

// 预检和最终提交使用同一个判定，不能用会话上缓存的运行状态替代实际运行记录。
func checkReview(ctx context.Context, tx *sql.Tx, in ReviewInput) (plan ReviewPlan, err error) {
	keys, err := in.selection()
	if err != nil {
		return plan, err
	}
	a, err := readWritableSession(ctx, tx, in.WorkspaceID, in.SessionID)
	if err != nil {
		return plan, err
	}
	var role string
	err = tx.QueryRowContext(ctx, "SELECT role FROM members WHERE workspace_id=? AND id=?", in.WorkspaceID, in.Operator).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return plan, ErrInvalidOperator
	}
	if err != nil {
		return plan, err
	}
	var status string
	var revision int
	var running, scheduled bool
	err = tx.QueryRowContext(ctx, `SELECT status, revision,
		EXISTS(SELECT 1 FROM agent_runs WHERE session_id=c.session_id AND status='running'),
		EXISTS(SELECT 1 FROM agent_handoff_requests WHERE session_id=c.session_id AND status='scheduled')
		FROM agent_changesets c WHERE workspace_id=? AND session_id=? AND id=?`,
		in.WorkspaceID, in.SessionID, in.ChangesetID).Scan(&status, &revision, &running, &scheduled)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return plan, ErrChangesetNotFound
	case err != nil:
		return plan, err
	case a.ControllerID != in.Operator && role != "owner":
		return plan, ErrForbiddenChangesetAction
	case status != "pending":
		return plan, ErrChangesetNotPending
	case revision != in.ExpectedRevision:
		return plan, ErrChangesetRevisionMismatch
	case scheduled:
		return plan, ErrHandoffAlreadyScheduled
	case a.Status != "idle" || running:
		return plan, ErrAgentRunInProgress
	}
	p, _, err := readChangesets(ctx, tx, in.WorkspaceID, in.SessionID, in.ChangesetID, false)
	if err != nil {
		return plan, err
	}
	if p == nil {
		return plan, ErrEmptySelection
	}
	plan.Session = a
	for _, item := range p.Items {
		if keys == nil || keys[item.PathKey] {
			plan.Items = append(plan.Items, item)
		}
	}
	if keys != nil && len(plan.Items) != len(keys) {
		return plan, ErrChangesetItemNotFound
	}
	return plan, nil
}

func (s *Store) PrecheckReview(ctx context.Context, in ReviewInput) (ReviewPlan, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ReviewPlan{}, err
	}
	defer tx.Rollback()
	return checkReview(ctx, tx, in)
}

func requireOne(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrChangesetRevisionMismatch
	}
	return err
}

func (s *Store) DiscardChangeset(ctx context.Context, in ReviewInput) (out DiscardResult, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	plan, err := checkReview(ctx, tx, in)
	if err != nil {
		return out, err
	}
	now := fileTimestamp("")
	for _, i := range plan.Items {
		out.DiscardedPaths = append(out.DiscardedPaths, i.Path)
		if in.Paths != nil {
			if err := requireOne(tx.ExecContext(ctx, "DELETE FROM agent_changeset_items WHERE changeset_id=? AND id=?", in.ChangesetID, i.ID)); err != nil {
				return out, err
			}
		}
	}
	if in.Paths == nil {
		err = requireOne(tx.ExecContext(ctx, `UPDATE agent_changesets SET status='discarded',
			revision=revision+1,updated_at=? WHERE id=?`, now, in.ChangesetID))
	} else {
		err = advancePending(ctx, tx, in.ChangesetID, now)
	}
	if err != nil {
		return out, err
	}
	result, err := touchDraftSession(ctx, tx, in.WorkspaceID, in.SessionID, now)
	if err != nil {
		return out, err
	}
	out.Session, out.Pending = result.Session, result.Pending
	return out, tx.Commit()
}

// CommitAgentBatch 由持有工作空间锁的文件服务在落盘后调用。只使用当前事务，
// 所有授权、选中项、主库基线均重新读取，不跨事务信任预检时的权限。
func (s *Store) CommitAgentBatch(ctx context.Context, in ReviewInput, before ReviewPlan) (out CommitResult, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	plan, err := checkReview(ctx, tx, in)
	if err != nil {
		return out, err
	}
	if plan.Session.Revision != before.Session.Revision || plan.Session.ID != before.Session.ID || len(plan.Items) != len(before.Items) {
		return out, ErrChangesetRevisionMismatch
	}
	now := fileTimestamp("")
	for n, i := range plan.Items {
		written := before.Items[n]
		if i.PathKey != safepath.PathKey(written.Path) || safepath.SensitiveAgentPath(written.Path) {
			return out, ErrInvalidSelection
		}
		i.Path = written.Path // 采用文件服务确认的磁盘实际大小写
		if i != written || i.Stale {
			return out, ErrChangesetRevisionMismatch
		}
		applied := AppliedFile{Path: i.Path, Version: i.BaseVersion, Action: "deleted"}
		if i.Action == "delete" {
			if err := markFileDeletedTx(ctx, tx, in.WorkspaceID, i.PathKey, in.Operator, now); err != nil {
				return out, err
			}
		} else {
			f, _, err := commitFileVersionTx(ctx, tx, CommitVersionInput{
				WorkspaceID: in.WorkspaceID, Path: i.Path, PathKey: i.PathKey, SHA256: i.DraftSHA256,
				SizeBytes: i.DraftSizeBytes, MimeType: i.MimeType, Summary: i.Summary,
				Source: "agent", Operator: in.Operator, NowUTC: now,
			})
			if err != nil {
				return out, err
			}
			applied.Action, applied.Version = "updated", f.CurrentVersion
			if i.Action == "add" {
				applied.Action = "created"
			}
		}
		out.AppliedFiles = append(out.AppliedFiles, applied)
	}
	id, err := freezeReview(ctx, tx, in, plan, out.AppliedFiles, now)
	if err != nil {
		return out, err
	}
	result, err := touchDraftSession(ctx, tx, in.WorkspaceID, in.SessionID, now)
	if err != nil {
		return out, err
	}
	out.Session, out.Pending = result.Session, result.Pending
	_, history, err := readChangesets(ctx, tx, in.WorkspaceID, in.SessionID, id, false)
	if err != nil {
		return out, err
	}
	if len(history) != 1 || len(history[0].Items) != len(plan.Items) ||
		out.Session.PendingChangeCount != plan.Session.PendingChangeCount-len(plan.Items) {
		return out, ErrChangesetRevisionMismatch
	}
	out.Committed = history[0]
	if out.Session.ChannelID != "" {
		out.SummaryMessage, err = insertChangesetCard(ctx, tx, in.WorkspaceID, out.Session, out.Committed)
		if err != nil {
			return out, err
		}
	}
	return out, tx.Commit()
}

func freezeReview(ctx context.Context, tx *sql.Tx, in ReviewInput, plan ReviewPlan, applied []AppliedFile, now string) (string, error) {
	id := in.ChangesetID
	summary := strings.TrimSpace(in.Summary)
	if summary == "" {
		summary = fmt.Sprintf("合入 %d 项变更", len(applied))
	}
	var err error
	if len(applied) == plan.Session.PendingChangeCount {
		err = requireOne(tx.ExecContext(ctx, `UPDATE agent_changesets SET status='committed',
			summary=?,committed_by=?,committed_at=?,updated_at=? WHERE id=? AND status='pending'`,
			summary, in.Operator, now, now, id))
	} else {
		id, err = newRecordID()
		if err != nil {
			return "", err
		}
		err = requireOne(tx.ExecContext(ctx, `INSERT INTO agent_changesets
			(id,session_id,workspace_id,status,summary,created_by,committed_by,created_at,updated_at,committed_at)
			SELECT ?,session_id,workspace_id,'committed',?,created_by,?,?,?,? FROM agent_changesets WHERE id=?`,
			id, summary, in.Operator, now, now, now, in.ChangesetID))
	}
	if err != nil {
		return "", err
	}
	for n, i := range plan.Items {
		err = requireOne(tx.ExecContext(ctx, `UPDATE agent_changeset_items SET changeset_id=?,path=?,applied_version=?
			WHERE changeset_id=? AND id=? AND path_key=?`, id, applied[n].Path, applied[n].Version, in.ChangesetID, i.ID, i.PathKey))
		if err != nil {
			return "", err
		}
	}
	if id != in.ChangesetID {
		err = advancePending(ctx, tx, in.ChangesetID, now)
	}
	return id, err
}

func insertChangesetCard(ctx context.Context, tx *sql.Tx, workspace string, a AgentSessionRecord, c AgentChangesetSummary) (*MessageRecord, error) {
	card := &AgentChangesetCard{
		SessionID: a.ID, SessionTitle: a.Title, ChangesetID: c.ID, CommittedBy: c.CommittedBy,
		Summary: c.Summary, AddedCount: c.AddedCount, ModifiedCount: c.ModifiedCount, DeletedCount: c.DeletedCount,
	}
	for _, i := range c.Items {
		card.FilePaths = append(card.FilePaths, i.Path)
	}
	meta, err := json.Marshal(messageMetadata{ChangesetCard: card})
	if err != nil {
		return nil, err
	}
	m := MessageRecord{
		WorkspaceID: workspace, ChannelID: a.ChannelID, SenderID: c.CommittedBy,
		Content: "ChangeSet 已合入：" + c.Summary, CreatedAt: c.CommittedAt,
		FileRefs: []MessageFileRef{}, ChangesetCard: card,
	}
	if err := requireChannel(ctx, tx, workspace, a.ChannelID); err != nil {
		return nil, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO messages
		(workspace_id,channel_id,sender_id,content,created_at,meta_json,changeset_id)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(changeset_id) WHERE changeset_id IS NOT NULL DO NOTHING RETURNING id`,
		workspace, a.ChannelID, m.SenderID, m.Content, m.CreatedAt, string(meta), c.ID).Scan(&m.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}
