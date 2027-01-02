// Package storage 基于纯 Go SQLite 驱动管理本地元数据存储（WAL 模式 + 每连接外键约束），
// 并在启动时幂等初始化默认工作空间、成员、频道与初始 README.md。
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
	_ "modernc.org/sqlite"
)

var ErrWorkspaceNotFound = errors.New("默认工作空间不存在")

type Workspace struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Revision    int    `json:"revision"`
}

type Member struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Role        string `json:"role"`
	AvatarColor string `json:"avatarColor"`
}

type Store struct {
	db *sql.DB
}

func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	// Windows 盘符放在路径中，空格等特殊字符由 URL 统一转义。
	path := filepath.ToSlash(abs)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	dsn := url.URL{
		Scheme:   "file",
		Path:     path,
		RawQuery: "_pragma=foreign_keys(1)&_pragma=busy_timeout(3000)",
	}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := initialize(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func initialize(db *sql.DB) error {
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode = WAL;").Scan(&mode); err != nil {
		return fmt.Errorf("启用 WAL 失败: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("未能启用 WAL，实际日志模式为 %q", mode)
	}

	// 事务占用唯一连接，建表和写入种子数据都通过 tx 执行。
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`
		CREATE TABLE IF NOT EXISTS workspaces (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL,
			description TEXT NOT NULL,
			revision INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS members (
			id TEXT PRIMARY KEY NOT NULL,
			workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			role TEXT NOT NULL,
			avatar_color TEXT NOT NULL,
			sort_order INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE IF NOT EXISTS files (
			id TEXT PRIMARY KEY NOT NULL,
			workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			path TEXT NOT NULL,
			path_key TEXT NOT NULL,
			current_version INTEGER NOT NULL DEFAULT 1,
			size_bytes INTEGER NOT NULL DEFAULT 0,
			sha256 TEXT NOT NULL,
			mime_type TEXT NOT NULL DEFAULT 'application/octet-stream',
			updated_by TEXT NOT NULL DEFAULT 'zhangsan',
			updated_at TEXT NOT NULL,
			deleted_at TEXT,
			UNIQUE(workspace_id, path_key)
		);
		CREATE TABLE IF NOT EXISTS file_versions (
			id TEXT PRIMARY KEY NOT NULL,
			file_id TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
			version INTEGER NOT NULL,
			sha256 TEXT NOT NULL,
			size_bytes INTEGER NOT NULL,
			mime_type TEXT NOT NULL,
			summary TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'manual',
			created_by TEXT NOT NULL DEFAULT 'zhangsan',
			created_at TEXT NOT NULL,
			UNIQUE(file_id, version)
		);
		INSERT INTO workspaces (id, name, description, revision, created_at)
		VALUES ('default', '软件工程课程设计', 'Co-Do 第三小组共享协作空间', 1, CURRENT_TIMESTAMP)
		ON CONFLICT(id) DO NOTHING;
		INSERT INTO members (id, workspace_id, name, role, avatar_color, sort_order)
		VALUES
			('zhangsan', 'default', '张三', 'owner',  '#60a5fa', 1),
			('lisi',     'default', '李四', 'member', '#34d399', 2),
			('wangwu',   'default', '王五', 'member', '#a78bfa', 3)
		ON CONFLICT(id) DO NOTHING;

		CREATE TABLE IF NOT EXISTS channels (
			id TEXT PRIMARY KEY NOT NULL,
			workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			name_key TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL DEFAULT 'zhangsan',
			created_at TEXT NOT NULL,
			UNIQUE(workspace_id, name_key)
		);
		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
			sender_id TEXT NOT NULL,
			content TEXT NOT NULL,
			reply_to_id INTEGER REFERENCES messages(id) ON DELETE SET NULL,
			file_refs_json TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_messages_channel_id ON messages(channel_id, id);
		INSERT INTO channels (id, workspace_id, name, name_key, description, sort_order, created_by, created_at)
		VALUES
			('general',  'default', '小组讨论', '小组讨论', '团队日常沟通、协作分工与文件讨论', 1, 'zhangsan', CURRENT_TIMESTAMP),
			('progress', 'default', '进度同步', '进度同步', '阶段成果汇报与版本变更同步', 2, 'zhangsan', CURRENT_TIMESTAMP),
			('tech',     'default', '技术交流', '技术交流', '架构设计、实验数据与实现细节讨论', 3, 'zhangsan', CURRENT_TIMESTAMP)
		ON CONFLICT(id) DO NOTHING;
		CREATE TABLE IF NOT EXISTS agent_sessions (
			id TEXT PRIMARY KEY NOT NULL,
			workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			title TEXT NOT NULL,
			creator_id TEXT NOT NULL,
			controller_id TEXT NOT NULL,
			channel_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'idle',
			provider TEXT NOT NULL DEFAULT 'mock',
			model TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS agent_handoff_requests (
			id TEXT PRIMARY KEY NOT NULL,
			session_id TEXT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
			workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			kind TEXT NOT NULL,
			from_member_id TEXT NOT NULL,
			to_member_id TEXT NOT NULL,
			requested_by TEXT NOT NULL,
			resolved_by TEXT NOT NULL DEFAULT '',
			scheduled_run_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			resolved_at TEXT NOT NULL DEFAULT '',
			applied_at TEXT NOT NULL DEFAULT ''
		);
		-- SQLite 普通索引末尾自带 rowid，不能显式引用隐式列建索引。
		CREATE INDEX IF NOT EXISTS idx_agent_handoff_session
			ON agent_handoff_requests(session_id);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_handoff_one_pending_per_requester
			ON agent_handoff_requests(session_id, requested_by) WHERE status = 'pending';
		CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_handoff_one_scheduled_per_session
			ON agent_handoff_requests(session_id) WHERE status = 'scheduled';
		CREATE TABLE IF NOT EXISTS agent_changesets (
		    id TEXT PRIMARY KEY NOT NULL,
		    session_id TEXT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
		    workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
		    status TEXT NOT NULL,
		    revision INTEGER NOT NULL DEFAULT 1,
		    summary TEXT NOT NULL DEFAULT '',
		    created_by TEXT NOT NULL,
		    committed_by TEXT NOT NULL DEFAULT '',
		    created_at TEXT NOT NULL,
		    updated_at TEXT NOT NULL,
		    committed_at TEXT NOT NULL DEFAULT ''
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_changesets_one_pending
		    ON agent_changesets(session_id) WHERE status = 'pending';
		CREATE INDEX IF NOT EXISTS idx_agent_changesets_session
		    ON agent_changesets(session_id, updated_at DESC, id DESC);
		CREATE TABLE IF NOT EXISTS agent_changeset_items (
		    id TEXT PRIMARY KEY NOT NULL,
		    changeset_id TEXT NOT NULL REFERENCES agent_changesets(id) ON DELETE CASCADE,
		    path TEXT NOT NULL,
		    path_key TEXT NOT NULL,
		    action TEXT NOT NULL,
		    base_version INTEGER NOT NULL DEFAULT 0,
		    base_sha256 TEXT NOT NULL DEFAULT '',
		    base_size_bytes INTEGER NOT NULL DEFAULT 0,
		    draft_sha256 TEXT NOT NULL DEFAULT '',
		    draft_size_bytes INTEGER NOT NULL DEFAULT 0,
		    mime_type TEXT NOT NULL DEFAULT 'text/plain; charset=utf-8',
		    summary TEXT NOT NULL DEFAULT '',
		    last_run_id TEXT NOT NULL DEFAULT '',
		    applied_version INTEGER NOT NULL DEFAULT 0,
		    updated_by TEXT NOT NULL,
		    updated_at TEXT NOT NULL,
		    UNIQUE(changeset_id, path_key)
		);
		CREATE INDEX IF NOT EXISTS idx_agent_changeset_items_cs
		    ON agent_changeset_items(changeset_id, path_key ASC);
		CREATE TABLE IF NOT EXISTS agent_runs (
			id TEXT PRIMARY KEY NOT NULL,
			session_id TEXT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
			workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
			triggered_by TEXT NOT NULL,
			provider TEXT NOT NULL,
			model TEXT NOT NULL,
			status TEXT NOT NULL,
			step_count INTEGER NOT NULL DEFAULT 0,
			max_steps INTEGER NOT NULL DEFAULT 8,
			summary TEXT NOT NULL DEFAULT '',
			error_message TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL,
			finished_at TEXT NOT NULL DEFAULT ''
		);
		CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_runs_one_running
			ON agent_runs(session_id) WHERE status = 'running';
		CREATE TABLE IF NOT EXISTS agent_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
			run_id TEXT NOT NULL REFERENCES agent_runs(id) ON DELETE CASCADE,
			step INTEGER NOT NULL DEFAULT 0,
			kind TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT '',
			actor_id TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL DEFAULT '',
			reasoning TEXT NOT NULL DEFAULT '',
			tool_call_id TEXT NOT NULL DEFAULT '',
			tool_name TEXT NOT NULL DEFAULT '',
			tool_args_json TEXT NOT NULL DEFAULT '',
			tool_ok INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_agent_events_session_id ON agent_events(session_id, id);
	`)
	if err != nil {
		return fmt.Errorf("初始化工作空间数据失败: %w", err)
	}
	columns, err := tableColumns(tx, "PRAGMA table_info(agent_sessions)")
	if err != nil {
		return err
	}
	if !columns["revision"] {
		if _, err := tx.Exec("ALTER TABLE agent_sessions ADD COLUMN revision INTEGER NOT NULL DEFAULT 1"); err != nil {
			return fmt.Errorf("迁移会话版本失败: %w", err)
		}
	}
	for _, col := range []string{"archived_at", "deleted_at"} {
		if !columns[col] {
			if _, err := tx.Exec("ALTER TABLE agent_sessions ADD COLUMN " + col + " TEXT"); err != nil {
				return fmt.Errorf("迁移会话生命周期失败: %w", err)
			}
		}
	}
	columns, err = tableColumns(tx, "PRAGMA table_info(agent_runs)")
	if err != nil {
		return err
	}
	for _, col := range []string{"credential_ref", "error_code", "input_tokens", "output_tokens", "cached_tokens", "reasoning_tokens"} {
		if columns[col] {
			continue
		}
		def := " INTEGER NOT NULL DEFAULT 0"
		if col == "credential_ref" || col == "error_code" {
			def = " TEXT NOT NULL DEFAULT ''"
		}
		if _, err := tx.Exec("ALTER TABLE agent_runs ADD COLUMN " + col + def); err != nil {
			return fmt.Errorf("迁移运行记录失败: %w", err)
		}
	}
	if err := migrateMessageMetadata(tx); err != nil {
		return fmt.Errorf("迁移消息元数据失败: %w", err)
	}
	return tx.Commit()
}

// 独立读取列信息，确保修改表结构前已释放查询游标。
func tableColumns(tx *sql.Tx, pragma string) (map[string]bool, error) {
	rows, err := tx.Query(pragma)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var name string
		var cid, required, pk int
		var columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &required, &defaultValue, &pk); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

func migrateMessageMetadata(tx *sql.Tx) error {
	columns, err := tableColumns(tx, "PRAGMA table_info(messages)")
	if err != nil {
		return err
	}
	if !columns["meta_json"] {
		if _, err := tx.Exec("ALTER TABLE messages ADD COLUMN meta_json TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if !columns["agent_run_id"] {
		if _, err := tx.Exec("ALTER TABLE messages ADD COLUMN agent_run_id TEXT"); err != nil {
			return err
		}
	}
	if !columns["changeset_id"] {
		if _, err := tx.Exec("ALTER TABLE messages ADD COLUMN changeset_id TEXT"); err != nil {
			return err
		}
	}
	if !columns["handoff_id"] {
		if _, err := tx.Exec("ALTER TABLE messages ADD COLUMN handoff_id TEXT"); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`
		CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_changeset_id
			ON messages(changeset_id) WHERE changeset_id IS NOT NULL;
		CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_handoff_id
			ON messages(handoff_id) WHERE handoff_id IS NOT NULL;
		CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_agent_run_id
			ON messages(agent_run_id) WHERE agent_run_id IS NOT NULL;
	`)
	return err
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

func (s *Store) GetDefaultWorkspace(ctx context.Context) (Workspace, []Member, error) {
	var w Workspace
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, revision FROM workspaces WHERE id = 'default'
	`).Scan(&w.ID, &w.Name, &w.Description, &w.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, nil, ErrWorkspaceNotFound
	}
	if err != nil {
		return Workspace{}, nil, err
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, role, avatar_color FROM members
		WHERE workspace_id = ? ORDER BY sort_order ASC, id ASC
	`, w.ID)
	if err != nil {
		return Workspace{}, nil, err
	}
	defer rows.Close()

	// 空成员列表也要序列化为 []。
	members := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.ID, &m.Name, &m.Role, &m.AvatarColor); err != nil {
			return Workspace{}, nil, err
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return Workspace{}, nil, err
	}
	return w, members, nil
}

func EnsureDefaultReadme(root *safepath.WorkspaceRoot) error {
	data := []byte("# 软件工程课程设计\n\nCo-Do 第三小组共享协作空间\n")
	err := safepath.CreateExclusive(root, "README.md", data)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}
