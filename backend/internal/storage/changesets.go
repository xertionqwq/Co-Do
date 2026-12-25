package storage

import (
	"context"
	"database/sql"
	"errors"
)

const MaxDraftItemsPerSession = 50

var (
	ErrChangesetNotFound         = errors.New("变更集不存在")
	ErrChangesetItemNotFound     = errors.New("变更条目不存在")
	ErrChangesetNotPending       = errors.New("变更集已结束")
	ErrChangesetRevisionMismatch = errors.New("审查版本已变化，请刷新后重试")
	ErrForbiddenChangesetAction  = errors.New("仅控制者或工作空间管理员可以合入或丢弃")
	ErrEmptySelection            = errors.New("请至少选择一项变更")
	ErrInvalidSelection          = errors.New("审查版本或路径选择无效")
	ErrDraftLimit                = errors.New("会话草稿最多保留 50 个文件")
	ErrDraftPathConflict         = errors.New("文件与目录路径冲突")
	ErrDraftAlreadyDeleted       = errors.New("文件已在当前会话草稿中标记删除")
)

type AgentChangesetSummary struct {
	ID            string               `json:"id"`
	SessionID     string               `json:"sessionId"`
	Status        string               `json:"status"`
	Revision      int                  `json:"revision"`
	Summary       string               `json:"summary"`
	CreatedBy     string               `json:"createdBy"`
	CommittedBy   string               `json:"committedBy,omitempty"`
	CreatedAt     string               `json:"createdAt"`
	UpdatedAt     string               `json:"updatedAt"`
	CommittedAt   string               `json:"committedAt,omitempty"`
	AddedCount    int                  `json:"addedCount"`
	ModifiedCount int                  `json:"modifiedCount"`
	DeletedCount  int                  `json:"deletedCount"`
	StaleCount    int                  `json:"staleCount"`
	Items         []AgentChangesetItem `json:"items"`
}

type AgentChangesetItem struct {
	ID               string `json:"id"`
	ChangesetID      string `json:"changesetId"`
	Path             string `json:"path"`
	PathKey          string `json:"-"`
	Action           string `json:"action"`
	BaseVersion      int    `json:"baseVersion"`
	BaseSHA256       string `json:"baseSha256,omitempty"`
	BaseSizeBytes    int64  `json:"baseSizeBytes"`
	DraftSHA256      string `json:"draftSha256,omitempty"`
	DraftSizeBytes   int64  `json:"draftSizeBytes"`
	MimeType         string `json:"mimeType"`
	Summary          string `json:"summary"`
	LastRunID        string `json:"lastRunId"`
	AppliedVersion   int    `json:"appliedVersion,omitempty"`
	UpdatedBy        string `json:"updatedBy"`
	UpdatedAt        string `json:"updatedAt"`
	Stale            bool   `json:"stale"`
	CurrentVersion   int    `json:"currentVersion"`
	CurrentUpdatedBy string `json:"currentUpdatedBy,omitempty"`
	AddedLines       int    `json:"addedLines"`
	DeletedLines     int    `json:"deletedLines"`
}

type AgentChangesetCard struct {
	SessionID     string   `json:"sessionId"`
	SessionTitle  string   `json:"sessionTitle"`
	ChangesetID   string   `json:"changesetId"`
	CommittedBy   string   `json:"committedBy"`
	Summary       string   `json:"summary"`
	AddedCount    int      `json:"addedCount"`
	ModifiedCount int      `json:"modifiedCount"`
	DeletedCount  int      `json:"deletedCount"`
	FilePaths     []string `json:"filePaths"`
}

type ChangesetSnapshot struct {
	Session AgentSessionRecord      `json:"session"`
	Pending *AgentChangesetSummary  `json:"pending"`
	History []AgentChangesetSummary `json:"history"`
}

type AgentDetail struct {
	Session          AgentSessionRecord      `json:"session"`
	Runs             []AgentRunRecord        `json:"runs"`
	Events           []AgentEventRecord      `json:"events"`
	Handoffs         []AgentHandoffRecord    `json:"handoffs"`
	PendingChangeset *AgentChangesetSummary  `json:"pendingChangeset"`
	ChangesetHistory []AgentChangesetSummary `json:"changesetHistory"`
	HasMore          bool                    `json:"hasMore"`
}

// 只读元数据。软删除在当前视图中版本为 0，重建时文件历史仍然续号。
// 读草稿或单个历史版本时不扫描整段历史，也不在事务里访问对象库。
func readChangesets(ctx context.Context, tx *sql.Tx, workspace, session, id string, history bool) (*AgentChangesetSummary, []AgentChangesetSummary, error) {
	query := `SELECT c.id,c.session_id,c.status,c.revision,c.summary,c.created_by,c.committed_by,
		c.created_at,c.updated_at,c.committed_at,i.id,i.path,i.path_key,i.action,i.base_version,
		i.base_sha256,i.base_size_bytes,i.draft_sha256,i.draft_size_bytes,i.mime_type,i.summary,
		i.last_run_id,i.applied_version,i.updated_by,i.updated_at,
		COALESCE(f.current_version,0),COALESCE(f.updated_by,'')
		FROM agent_changesets c JOIN agent_changeset_items i ON i.changeset_id=c.id
		LEFT JOIN files f ON f.workspace_id=c.workspace_id AND f.path_key=i.path_key AND f.deleted_at IS NULL
		WHERE c.workspace_id=? AND c.session_id=?`
	args := []any{workspace, session}
	switch {
	case id != "":
		query += " AND c.id=?"
		args = append(args, id)
	case history:
		query += " AND c.status IN ('pending','committed')"
	default:
		query += " AND c.status='pending'"
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY c.updated_at DESC,c.id DESC,i.path_key", args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var pending, current *AgentChangesetSummary
	past := []AgentChangesetSummary{}
	for rows.Next() {
		var c AgentChangesetSummary
		var i AgentChangesetItem
		if err := rows.Scan(&c.ID, &c.SessionID, &c.Status, &c.Revision, &c.Summary, &c.CreatedBy,
			&c.CommittedBy, &c.CreatedAt, &c.UpdatedAt, &c.CommittedAt, &i.ID, &i.Path, &i.PathKey,
			&i.Action, &i.BaseVersion, &i.BaseSHA256, &i.BaseSizeBytes, &i.DraftSHA256, &i.DraftSizeBytes,
			&i.MimeType, &i.Summary, &i.LastRunID, &i.AppliedVersion, &i.UpdatedBy, &i.UpdatedAt,
			&i.CurrentVersion, &i.CurrentUpdatedBy); err != nil {
			return nil, nil, err
		}
		if current == nil || current.ID != c.ID {
			if c.Status == "pending" {
				pending = &c
				current = pending
			} else {
				past = append(past, c)
				current = &past[len(past)-1]
			}
		}
		i.ChangesetID = c.ID
		i.Stale = c.Status == "pending" && i.BaseVersion != i.CurrentVersion
		if i.Stale {
			current.StaleCount++
		}
		switch i.Action {
		case "add":
			current.AddedCount++
		case "modify":
			current.ModifiedCount++
		case "delete":
			current.DeletedCount++
		}
		current.Items = append(current.Items, i)
	}
	return pending, past, rows.Err()
}

func (s *Store) Changesets(ctx context.Context, workspace, session, id string, history bool) (out ChangesetSnapshot, err error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	out.Session, err = readAgentSession(ctx, tx, workspace, session)
	if err != nil {
		return out, err
	}
	out.Pending, out.History, err = readChangesets(ctx, tx, workspace, session, id, history)
	if err == nil && id != "" && out.Pending == nil && (len(out.History) == 0 || out.History[0].Status != "committed") {
		return out, ErrChangesetNotFound
	}
	return out, err
}
