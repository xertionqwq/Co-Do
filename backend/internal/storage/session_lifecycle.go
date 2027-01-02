package storage

import (
	"context"
	"database/sql"
	"errors"
)

var (
	ErrInvalidSessionScope     = errors.New("会话筛选范围无效")
	ErrInvalidRevision         = errors.New("请提供有效的会话版本号")
	ErrForbiddenSessionAction  = errors.New("仅控制者或工作空间管理员可管理会话")
	ErrAgentSessionArchived    = errors.New("会话已归档，请先恢复")
	ErrAgentSessionNotArchived = errors.New("会话尚未归档")
	ErrAgentPendingChangeset   = errors.New("会话仍有待审查的草稿，请先合入或丢弃")
)

type SessionAction string

const (
	RenameSession  SessionAction = "renamed"
	ArchiveSession SessionAction = "archived"
	RestoreSession SessionAction = "restored"
	DeleteSession  SessionAction = "deleted"
)

type SessionChangeInput struct {
	WorkspaceID, SessionID, Operator string
	ExpectedRevision                 int
	Action                           SessionAction
	Title, NowUTC                    string
}

type SessionChange struct {
	Session                     AgentSessionRecord
	Changed                     bool
	DeletedAt                   string
	Revision                    int
	SupersededHandoffIDs        []string
	SupersededHandoffRequesters []string
}

func agentOperatorRole(ctx context.Context, tx *sql.Tx, workspaceID, operator string) (string, error) {
	var role string
	err := tx.QueryRowContext(ctx, "SELECT role FROM members WHERE workspace_id=? AND id=?", workspaceID, operator).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) || operator == "" {
		return "", ErrInvalidOperator
	}
	return role, err
}

func readWritableSession(ctx context.Context, tx *sql.Tx, workspaceID, sessionID string) (AgentSessionRecord, error) {
	a, err := readAgentSession(ctx, tx, workspaceID, sessionID)
	if err != nil {
		return AgentSessionRecord{}, err
	}
	if a.ArchivedAt != "" {
		return AgentSessionRecord{}, ErrAgentSessionArchived
	}
	return a, nil
}

func checkSessionFreeze(ctx context.Context, tx *sql.Tx, workspaceID string, a AgentSessionRecord) error {
	if a.ScheduledHandoffTo != "" {
		return ErrHandoffAlreadyScheduled
	}
	// 公共查询优先选中实际运行中的记录，兼顾会话状态尚未修复的情况。
	if a.Status == "running" || a.LastRunStatus == "running" {
		return ErrAgentRunInProgress
	}
	var pending bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM agent_changesets WHERE workspace_id=? AND session_id=? AND status='pending'
	)`, workspaceID, a.ID).Scan(&pending)
	if err != nil {
		return err
	}
	if pending {
		return ErrAgentPendingChangeset
	}
	return nil
}

// ChangeAgentSession 在同一事务内复核权限、版本和状态，移交失效不单独推进版本。
func (s *Store) ChangeAgentSession(ctx context.Context, in SessionChangeInput) (SessionChange, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SessionChange{}, err
	}
	defer tx.Rollback()
	role, err := agentOperatorRole(ctx, tx, in.WorkspaceID, in.Operator)
	if err != nil {
		return SessionChange{}, err
	}
	a, err := readAgentSession(ctx, tx, in.WorkspaceID, in.SessionID)
	if err != nil {
		return SessionChange{}, err
	}
	if in.Operator != a.ControllerID && role != "owner" {
		return SessionChange{}, ErrForbiddenSessionAction
	}
	if in.ExpectedRevision < 1 {
		return SessionChange{}, ErrInvalidRevision
	}
	if a.Revision != in.ExpectedRevision {
		return SessionChange{}, ErrAgentSnapshotChanged
	}
	now := fileTimestamp(in.NowUTC)
	var out SessionChange
	var column string
	var value any
	switch in.Action {
	case RenameSession:
		if a.ArchivedAt != "" {
			return SessionChange{}, ErrAgentSessionArchived
		}
		if a.Title == in.Title {
			return SessionChange{Session: a, Revision: a.Revision}, tx.Commit()
		}
		column, value = "title", in.Title
	case RestoreSession:
		if a.ArchivedAt == "" {
			return SessionChange{}, ErrAgentSessionNotArchived
		}
		column, value = "archived_at", nil
	case ArchiveSession, DeleteSession:
		if in.Action == ArchiveSession && a.ArchivedAt != "" {
			return SessionChange{}, ErrAgentSessionArchived
		}
		if err := checkSessionFreeze(ctx, tx, in.WorkspaceID, a); err != nil {
			return SessionChange{}, err
		}
		out.SupersededHandoffIDs, out.SupersededHandoffRequesters, err = supersedePendingHandoffsTx(ctx, tx, in.WorkspaceID, a.ID, in.Operator, now)
		if err != nil {
			return SessionChange{}, err
		}
		column, value = "archived_at", now
		if in.Action == DeleteSession {
			column, out.DeletedAt = "deleted_at", now
		}
	default:
		return SessionChange{}, ErrInvalidAction
	}

	// 列名只取自上面的固定分支。软删后不再通过公共查询读取墓碑。
	err = tx.QueryRowContext(ctx, `UPDATE agent_sessions SET `+column+`=?, updated_at=?, revision=revision+1
		WHERE workspace_id=? AND id=? AND revision=? AND deleted_at IS NULL RETURNING revision`,
		value, now, in.WorkspaceID, a.ID, in.ExpectedRevision).Scan(&out.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionChange{}, ErrAgentSnapshotChanged
	}
	if err != nil {
		return SessionChange{}, err
	}
	if in.Action != DeleteSession {
		out.Session, err = readAgentSession(ctx, tx, in.WorkspaceID, a.ID)
		if err != nil {
			return SessionChange{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return SessionChange{}, err
	}
	out.Changed = true
	return out, nil
}
