package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

var (
	ErrChannelNotFound      = errors.New("讨论频道不存在")
	ErrChannelAlreadyExists = errors.New("频道名称已存在")
	ErrReplyNotFound        = errors.New("被回复的消息不存在或不属于当前频道")
)

type ChannelRecord struct {
	ID            string `json:"id"`
	WorkspaceID   string `json:"-"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	SortOrder     int    `json:"sortOrder"`
	CreatedBy     string `json:"createdBy"`
	CreatedAt     string `json:"createdAt"`
	MessageCount  int    `json:"messageCount"`
	LastMessageID int64  `json:"lastMessageId"`
}

type MessageFileRef struct {
	Path    string `json:"path"`
	Version int    `json:"version"`
}

type MessageReplyPreview struct {
	ID       int64  `json:"id"`
	SenderID string `json:"senderId"`
	Content  string `json:"content"`
}

// AgentMessageCard 保存运行结束时的摘要快照。
type AgentMessageCard struct {
	SessionID    string `json:"sessionId"`
	SessionTitle string `json:"sessionTitle"`
	RunID        string `json:"runId"`
	Status       string `json:"status"`
	StepCount    int    `json:"stepCount"`
	Summary      string `json:"summary"`
}

// AgentHandoffCard 仅在控制权实际切换时写入频道。
type AgentHandoffCard struct {
	SessionID    string `json:"sessionId"`
	SessionTitle string `json:"sessionTitle"`
	HandoffID    string `json:"handoffId"`
	Kind         string `json:"kind"`
	FromMemberID string `json:"fromMemberId"`
	ToMemberID   string `json:"toMemberId"`
	Reason       string `json:"reason,omitempty"`
}

type messageMetadata struct {
	AgentCard   *AgentMessageCard `json:"agentCard,omitempty"`
	ChangesetCard *AgentChangesetCard `json:"changesetCard,omitempty"`
	HandoffCard *AgentHandoffCard `json:"handoffCard,omitempty"`
}

type MessageRecord struct {
	ID          int64                `json:"id"`
	WorkspaceID string               `json:"-"`
	ChannelID   string               `json:"channelId"`
	SenderID    string               `json:"senderId"`
	Content     string               `json:"content"`
	ReplyToID   *int64               `json:"replyToId,omitempty"`
	ReplyTo     *MessageReplyPreview `json:"replyTo,omitempty"`
	FileRefs    []MessageFileRef     `json:"fileRefs"`
	AgentCard   *AgentMessageCard    `json:"agentCard,omitempty"`
	ChangesetCard *AgentChangesetCard `json:"changesetCard,omitempty"`
	HandoffCard *AgentHandoffCard    `json:"handoffCard,omitempty"`
	CreatedAt   string               `json:"createdAt"`
}

type CreateChannelInput struct {
	WorkspaceID string
	Name        string
	NameKey     string
	Description string
	Operator    string
	NowUTC      string
}

type MessageFileRefInput struct {
	PathKey string
	Version *int // nil 锚定当前最新版本，指定版本必须大于 0。
}

type CreateMessageInput struct {
	WorkspaceID string
	ChannelID   string
	SenderID    string
	Content     string
	ReplyToID   *int64
	FileRefs    []MessageFileRefInput
	NowUTC      string
}

func (s *Store) ListChannels(ctx context.Context, workspaceID string) ([]ChannelRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.id, c.workspace_id, c.name, c.description, c.sort_order, c.created_by, c.created_at,
			COUNT(m.id), COALESCE(MAX(m.id), 0)
		FROM channels c
		LEFT JOIN messages m ON m.channel_id = c.id AND m.workspace_id = c.workspace_id
		WHERE c.workspace_id = ?
		GROUP BY c.id
		ORDER BY c.sort_order ASC, c.created_at ASC, c.id ASC
	`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	channels := []ChannelRecord{}
	for rows.Next() {
		var c ChannelRecord
		if err := rows.Scan(&c.ID, &c.WorkspaceID, &c.Name, &c.Description, &c.SortOrder,
			&c.CreatedBy, &c.CreatedAt, &c.MessageCount, &c.LastMessageID); err != nil {
			return nil, err
		}
		channels = append(channels, c)
	}
	return channels, rows.Err()
}

func (s *Store) CreateChannel(ctx context.Context, in CreateChannelInput) (ChannelRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ChannelRecord{}, err
	}
	defer tx.Rollback()

	operator, err := resolveOperator(ctx, tx, in.WorkspaceID, in.Operator)
	if err != nil {
		return ChannelRecord{}, err
	}
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return ChannelRecord{}, err
	}
	c := ChannelRecord{
		ID: "ch-" + hex.EncodeToString(id[:]), WorkspaceID: in.WorkspaceID,
		Name: strings.TrimSpace(in.Name), Description: in.Description,
		CreatedBy: operator, CreatedAt: fileTimestamp(in.NowUTC),
	}
	in.NameKey = strings.ToLower(c.Name)
	// 仅名称冲突时跳过插入，主键冲突等其他错误原样返回。
	err = tx.QueryRowContext(ctx, `
		INSERT INTO channels (id, workspace_id, name, name_key, description, sort_order, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, (SELECT COALESCE(MAX(sort_order), 0) + 1 FROM channels WHERE workspace_id = ?), ?, ?)
		ON CONFLICT(workspace_id, name_key) DO NOTHING
		RETURNING sort_order
	`, c.ID, c.WorkspaceID, c.Name, in.NameKey, c.Description, c.WorkspaceID, c.CreatedBy, c.CreatedAt).Scan(&c.SortOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelRecord{}, ErrChannelAlreadyExists
	}
	if err != nil {
		return ChannelRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return ChannelRecord{}, err
	}
	return c, nil
}

func requireChannel(ctx context.Context, tx *sql.Tx, workspaceID, channelID string) error {
	var one int
	err := tx.QueryRowContext(ctx, `
		SELECT 1 FROM channels WHERE workspace_id = ? AND id = ?
	`, workspaceID, channelID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrChannelNotFound
	}
	return err
}

func replyPreview(content string) string {
	count := 0
	for i := range content {
		if count == 120 {
			return content[:i]
		}
		count++
	}
	return content
}

func (s *Store) ListMessages(ctx context.Context, workspaceID, channelID string, afterID *int64, limit int) ([]MessageRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := requireChannel(ctx, tx, workspaceID, channelID); err != nil {
		return nil, false, err
	}

	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 200)
	query := `
		SELECT m.id, m.workspace_id, m.channel_id, m.sender_id, m.content, m.file_refs_json, m.created_at, m.meta_json,
			r.id, COALESCE(r.sender_id, ''), COALESCE(r.content, '')
		FROM messages m
		LEFT JOIN messages r ON m.reply_to_id = r.id AND r.channel_id = m.channel_id AND r.workspace_id = m.workspace_id
		WHERE m.workspace_id = ? AND m.channel_id = ?`
	args := []any{workspaceID, channelID}
	if afterID == nil {
		query += " ORDER BY m.id DESC LIMIT ?"
	} else {
		query += " AND m.id > ? ORDER BY m.id ASC LIMIT ?"
		args = append(args, *afterID)
	}
	rows, err := tx.QueryContext(ctx, query, append(args, limit+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	messages := []MessageRecord{}
	for rows.Next() {
		var m MessageRecord
		var refs, metadata []byte
		var reply MessageReplyPreview
		if err := rows.Scan(&m.ID, &m.WorkspaceID, &m.ChannelID, &m.SenderID, &m.Content, &refs, &m.CreatedAt, &metadata,
			&m.ReplyToID, &reply.SenderID, &reply.Content); err != nil {
			return nil, false, err
		}
		if m.ReplyToID != nil {
			reply.ID = *m.ReplyToID
			reply.Content = replyPreview(reply.Content)
			m.ReplyTo = &reply
		}
		if err := json.Unmarshal(refs, &m.FileRefs); err != nil {
			return nil, false, err
		}
		if len(metadata) > 0 {
			var meta messageMetadata
			if err := json.Unmarshal(metadata, &meta); err != nil {
				return nil, false, err
			}
			m.AgentCard = meta.AgentCard
			m.HandoffCard = meta.HandoffCard
			m.ChangesetCard = meta.ChangesetCard
		}
		if m.FileRefs == nil {
			m.FileRefs = []MessageFileRef{}
		}
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	// 最新页先去掉多查的最旧一条，再按时间正序展示。
	hasMore := len(messages) > limit
	if hasMore {
		messages = messages[:limit]
	}
	if afterID == nil {
		slices.Reverse(messages)
	}
	return messages, hasMore, nil
}

func resolveReply(ctx context.Context, tx *sql.Tx, in CreateMessageInput) (*MessageReplyPreview, error) {
	if in.ReplyToID == nil {
		return nil, nil
	}
	if *in.ReplyToID <= 0 {
		return nil, ErrReplyNotFound
	}
	var r MessageReplyPreview
	err := tx.QueryRowContext(ctx, `
		SELECT id, sender_id, content FROM messages WHERE workspace_id = ? AND channel_id = ? AND id = ?
	`, in.WorkspaceID, in.ChannelID, *in.ReplyToID).Scan(&r.ID, &r.SenderID, &r.Content)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrReplyNotFound
	}
	if err != nil {
		return nil, err
	}
	r.Content = replyPreview(r.Content)
	return &r, nil
}

func resolveFileRefs(ctx context.Context, tx *sql.Tx, workspaceID string, inputs []MessageFileRefInput) ([]MessageFileRef, error) {
	type refKey struct {
		pathKey string
		version int
	}
	seen := make(map[refKey]bool)
	refs := make([]MessageFileRef, 0, len(inputs))
	for _, ref := range inputs {
		f, err := scanFile(tx.QueryRowContext(ctx, `
			SELECT `+fileColumns+` FROM files WHERE workspace_id = ? AND path_key = ? AND deleted_at IS NULL
		`, workspaceID, ref.PathKey))
		if err != nil {
			return nil, err
		}
		version := f.CurrentVersion
		if ref.Version != nil {
			version = *ref.Version
		}
		if version <= 0 {
			return nil, ErrVersionNotFound
		}
		// 锚定后再去重，隐式最新版本与显式同版本只保留首次引用。
		key := refKey{ref.PathKey, version}
		if seen[key] {
			continue
		}
		var one int
		err = tx.QueryRowContext(ctx, `
			SELECT 1 FROM file_versions WHERE file_id = ? AND version = ?
		`, f.ID, version).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrVersionNotFound
		}
		if err != nil {
			return nil, err
		}
		seen[key] = true
		refs = append(refs, MessageFileRef{Path: f.Path, Version: version})
	}
	return refs, nil
}

func (s *Store) CreateMessage(ctx context.Context, in CreateMessageInput) (MessageRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MessageRecord{}, err
	}
	defer tx.Rollback()

	// 消息必须明确指定发送者，不能沿用文件操作的默认身份。
	if in.SenderID == "" {
		return MessageRecord{}, ErrInvalidOperator
	}
	ok, err := hasMember(ctx, tx, in.WorkspaceID, in.SenderID)
	if err != nil {
		return MessageRecord{}, err
	}
	if !ok {
		return MessageRecord{}, ErrInvalidOperator
	}
	if err := requireChannel(ctx, tx, in.WorkspaceID, in.ChannelID); err != nil {
		return MessageRecord{}, err
	}
	reply, err := resolveReply(ctx, tx, in)
	if err != nil {
		return MessageRecord{}, err
	}
	refs, err := resolveFileRefs(ctx, tx, in.WorkspaceID, in.FileRefs)
	if err != nil {
		return MessageRecord{}, err
	}
	data, err := json.Marshal(refs)
	if err != nil {
		return MessageRecord{}, err
	}
	m := MessageRecord{
		WorkspaceID: in.WorkspaceID, ChannelID: in.ChannelID, SenderID: in.SenderID,
		Content: in.Content, ReplyTo: reply, FileRefs: refs, CreatedAt: fileTimestamp(in.NowUTC),
	}
	if reply != nil {
		m.ReplyToID = &reply.ID
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO messages (workspace_id, channel_id, sender_id, content, reply_to_id, file_refs_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, m.WorkspaceID, m.ChannelID, m.SenderID, m.Content, m.ReplyToID, string(data), m.CreatedAt)
	if err != nil {
		return MessageRecord{}, err
	}
	m.ID, err = result.LastInsertId()
	if err != nil {
		return MessageRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return MessageRecord{}, err
	}
	return m, nil
}
