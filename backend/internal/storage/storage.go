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
	`)
	if err != nil {
		return fmt.Errorf("初始化工作空间数据失败: %w", err)
	}
	return tx.Commit()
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
