package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
)

var ErrDraftStale = errors.New("草稿基线已过期 (stale)，请控制者或管理员在本轮结束后撤销该条草稿再重读")

type DraftInput struct {
	WorkspaceID, SessionID, RunID, Operator string
	Path, Summary, MimeType                 string
	ExpectedVersion                         int
	Delete                                  bool
	DraftSHA256                             string
	DraftSizeBytes                          int64
	Base                                    FileRecord
	// 锁外检查过的草稿版本。若期间条目变化，不得沿用旧的文本安全检查结果。
	PendingID           string
	PendingRevision     int
	ExpectedDraftSHA256 string
}

type DraftResult struct {
	Session AgentSessionRecord
	Pending *AgentChangesetSummary
	Changed bool
}

func touchDraftSession(ctx context.Context, tx *sql.Tx, workspace, session, now string) (DraftResult, error) {
	var out DraftResult
	_, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET revision=revision+1,updated_at=?
		WHERE workspace_id=? AND id=?`, now, workspace, session)
	if err != nil {
		return out, err
	}
	out.Session, err = readAgentSession(ctx, tx, workspace, session)
	if err != nil {
		return out, err
	}
	out.Pending, _, err = readChangesets(ctx, tx, workspace, session, "", false)
	out.Changed = true
	return out, err
}

func advancePending(ctx context.Context, tx *sql.Tx, id, now string) error {
	_, err := tx.ExecContext(ctx, `UPDATE agent_changesets SET revision=revision+1,updated_at=?,
		status=CASE WHEN EXISTS(SELECT 1 FROM agent_changeset_items WHERE changeset_id=?)
			THEN 'pending' ELSE 'discarded' END WHERE id=? AND status='pending'`, now, id, id)
	return err
}

// SaveAgentDraft 只处理元数据。基线一经锁定，后续覆盖和标删都不能改变它。
func (s *Store) SaveAgentDraft(ctx context.Context, in DraftInput) (out DraftResult, err error) {
	name, err := safepath.ValidateUserPath(in.Path)
	if err != nil || safepath.SensitiveAgentPath(name) || in.ExpectedVersion < 0 ||
		(!in.Delete && (in.DraftSHA256 == "" || in.DraftSizeBytes < 0)) {
		return out, ErrInvalidSelection
	}
	key := safepath.PathKey(name)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_runs r
		JOIN agent_sessions a ON a.id=r.session_id AND a.workspace_id=r.workspace_id
		WHERE r.workspace_id=? AND r.session_id=? AND r.id=? AND r.triggered_by=?
		AND r.status='running' AND a.status='running' AND a.controller_id=r.triggered_by
		AND a.archived_at IS NULL AND a.deleted_at IS NULL)`,
		in.WorkspaceID, in.SessionID, in.RunID, in.Operator).Scan(&active)
	if err != nil {
		return out, err
	}
	if !active {
		return out, ErrAgentRunNotFound
	}
	p, _, err := readChangesets(ctx, tx, in.WorkspaceID, in.SessionID, "", false)
	if err != nil {
		return out, err
	}
	if (p == nil && (in.PendingID != "" || in.PendingRevision != 0)) || (p != nil && (p.ID != in.PendingID || p.Revision != in.PendingRevision)) {
		return out, ErrChangesetRevisionMismatch
	}
	var item AgentChangesetItem
	if p != nil {
		for _, other := range p.Items {
			if strings.HasPrefix(other.PathKey, key+"/") || strings.HasPrefix(key, other.PathKey+"/") {
				return out, ErrDraftPathConflict
			}
			if key == other.PathKey {
				item = other
			}
		}
	}
	existing := item.ID != ""
	if in.ExpectedDraftSHA256 != "" && item.DraftSHA256 != in.ExpectedDraftSHA256 {
		return out, ErrChangesetRevisionMismatch
	}
	// 已有条目也必须复核主目录，不能沿用锁外检查时的版本。
	base, err := getFileByPathKey(ctx, tx, in.WorkspaceID, key)
	if err != nil && !errors.Is(err, ErrFileNotFound) {
		return out, err
	}
	if base.DeletedAt != "" || errors.Is(err, ErrFileNotFound) {
		base = FileRecord{}
	}
	if existing && (base.CurrentVersion != item.BaseVersion || base.SHA256 != item.BaseSHA256 || base.SizeBytes != item.BaseSizeBytes) {
		return out, ErrDraftStale
	}
	if base.CurrentVersion != in.Base.CurrentVersion || base.SHA256 != in.Base.SHA256 || base.SizeBytes != in.Base.SizeBytes {
		return out, ErrChangesetRevisionMismatch
	}
	if !existing {
		item.Path, item.PathKey = name, key
		item.BaseVersion, item.BaseSHA256, item.BaseSizeBytes = base.CurrentVersion, base.SHA256, base.SizeBytes
		item.MimeType = base.MimeType
	}
	if in.ExpectedVersion != item.BaseVersion {
		return out, ErrChangesetRevisionMismatch
	}
	remove := false
	switch {
	case in.Delete && item.Action == "delete":
		return out, ErrDraftAlreadyDeleted
	case in.Delete && item.BaseVersion == 0:
		if !existing {
			return out, ErrFileNotFound
		}
		remove = true
	case in.Delete:
		item.Action = "delete"
		in.DraftSHA256, in.DraftSizeBytes = "", 0
	case existing && in.DraftSHA256 == item.DraftSHA256:
		return out, nil
	case in.DraftSHA256 == item.BaseSHA256:
		if !existing {
			return out, nil
		}
		remove = true
	default:
		item.Action, item.MimeType = "modify", in.MimeType
		if item.BaseVersion == 0 {
			item.Action = "add"
		}
	}
	if !existing && p != nil && len(p.Items) >= MaxDraftItemsPerSession {
		return out, ErrDraftLimit
	}
	now := fileTimestamp("")
	newSet := p == nil
	if newSet {
		p = &AgentChangesetSummary{}
		p.ID, err = newRecordID()
		if err != nil {
			return out, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_changesets
			(id,session_id,workspace_id,status,created_by,created_at,updated_at)
			VALUES(?,?,?,'pending',?,?,?)`, p.ID, in.SessionID, in.WorkspaceID, in.Operator, now, now)
		if err != nil {
			return out, err
		}
	}
	if remove {
		_, err = tx.ExecContext(ctx, "DELETE FROM agent_changeset_items WHERE id=?", item.ID)
	} else {
		if !existing {
			item.ID, err = newRecordID()
			if err != nil {
				return out, err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_changeset_items
			(id,changeset_id,path,path_key,action,base_version,base_sha256,base_size_bytes,
			 draft_sha256,draft_size_bytes,mime_type,summary,last_run_id,updated_by,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(changeset_id,path_key) DO UPDATE SET action=excluded.action,
			draft_sha256=excluded.draft_sha256,draft_size_bytes=excluded.draft_size_bytes,
			mime_type=excluded.mime_type,summary=excluded.summary,last_run_id=excluded.last_run_id,
			updated_by=excluded.updated_by,updated_at=excluded.updated_at`,
			item.ID, p.ID, item.Path, key, item.Action, item.BaseVersion, item.BaseSHA256, item.BaseSizeBytes,
			in.DraftSHA256, in.DraftSizeBytes, item.MimeType, in.Summary, in.RunID, in.Operator, now)
	}
	if err != nil {
		return out, err
	}
	if !newSet {
		if err := advancePending(ctx, tx, p.ID, now); err != nil {
			return out, err
		}
	}
	out, err = touchDraftSession(ctx, tx, in.WorkspaceID, in.SessionID, now)
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}
