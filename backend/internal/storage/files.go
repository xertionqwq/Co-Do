package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

var (
	ErrFileNotFound    = errors.New("文件不存在")
	ErrVersionNotFound = errors.New("文件版本不存在")
	ErrInvalidOperator = errors.New("操作者不是当前工作空间成员")
)

// FileRecord 保存文件的最新状态。DeletedAt 为空表示未删除。
type FileRecord struct {
	ID             string
	WorkspaceID    string
	Path           string
	PathKey        string
	CurrentVersion int
	SizeBytes      int64
	SHA256         string
	MimeType       string
	UpdatedBy      string
	UpdatedAt      string
	DeletedAt      string
}

// FileVersionRecord 记录一次提交，后续修改和软删除都保留这条历史。
type FileVersionRecord struct {
	ID        string
	FileID    string
	Version   int
	SHA256    string
	SizeBytes int64
	MimeType  string
	Summary   string
	Source    string
	CreatedBy string
	CreatedAt string
}

// CommitVersionInput 中 Path 保留展示大小写，PathKey 由调用方提供规范化小写路径。
type CommitVersionInput struct {
	WorkspaceID string
	Path        string
	PathKey     string
	SHA256      string
	SizeBytes   int64
	MimeType    string
	Summary     string
	Source      string
	Operator    string
	NowUTC      string
}

// 单连接模式下，事务中的查询必须传入当前 tx，不能再向连接池申请连接。
type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) HasMember(ctx context.Context, workspaceID, memberID string) (bool, error) {
	return hasMember(ctx, s.db, workspaceID, memberID)
}

func hasMember(ctx context.Context, q rowQuerier, workspaceID, memberID string) (bool, error) {
	var exists bool
	err := q.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM members WHERE workspace_id = ? AND id = ?)
	`, workspaceID, memberID).Scan(&exists)
	return exists, err
}

func resolveOperator(ctx context.Context, tx *sql.Tx, workspaceID, operator string) (string, error) {
	if operator == "" {
		operator = "zhangsan"
	}
	ok, err := hasMember(ctx, tx, workspaceID, operator)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrInvalidOperator
	}
	return operator, nil
}

const fileColumns = `id, workspace_id, path, path_key, current_version, size_bytes,
	sha256, mime_type, updated_by, updated_at, COALESCE(deleted_at, '')`

func scanFile(row interface{ Scan(...any) error }) (FileRecord, error) {
	var f FileRecord
	err := row.Scan(&f.ID, &f.WorkspaceID, &f.Path, &f.PathKey, &f.CurrentVersion,
		&f.SizeBytes, &f.SHA256, &f.MimeType, &f.UpdatedBy, &f.UpdatedAt, &f.DeletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return FileRecord{}, ErrFileNotFound
	}
	return f, err
}

func (s *Store) ListFiles(ctx context.Context, workspaceID string, includeDeleted bool) ([]FileRecord, error) {
	query := "SELECT " + fileColumns + " FROM files WHERE workspace_id = ?"
	if !includeDeleted {
		query += " AND deleted_at IS NULL"
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY path_key ASC", workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	files := []FileRecord{}
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, rows.Err()
}

// GetFileByPathKey 包含已软删除的文件，便于查询历史和同名重建。
func (s *Store) GetFileByPathKey(ctx context.Context, workspaceID, pathKey string) (FileRecord, error) {
	return getFileByPathKey(ctx, s.db, workspaceID, pathKey)
}

func getFileByPathKey(ctx context.Context, q rowQuerier, workspaceID, pathKey string) (FileRecord, error) {
	return scanFile(q.QueryRowContext(ctx, `
		SELECT `+fileColumns+` FROM files WHERE workspace_id = ? AND path_key = ?
	`, workspaceID, pathKey))
}

func newRecordID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func fileTimestamp(nowUTC string) string {
	if nowUTC == "" {
		return time.Now().UTC().Format(time.RFC3339)
	}
	return nowUTC
}

// 文件状态、版本历史和工作空间修订号必须一起生效。
func bumpFileRevision(ctx context.Context, tx *sql.Tx, workspaceID string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE workspaces SET revision = revision + 1 WHERE id = ?", workspaceID); err != nil {
		return err
	}
	return nil
}

// CommitFileVersion 对同一工作空间的同一小写路径持续追加版本，软删除也不重置版本号。
func (s *Store) CommitFileVersion(ctx context.Context, in CommitVersionInput) (FileRecord, FileVersionRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return FileRecord{}, FileVersionRecord{}, err
	}
	defer tx.Rollback()

	f, v, err := commitFileVersionTx(ctx, tx, in)
	if err != nil {
		return FileRecord{}, FileVersionRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return FileRecord{}, FileVersionRecord{}, err
	}
	return f, v, nil
}

func commitFileVersionTx(ctx context.Context, tx *sql.Tx, in CommitVersionInput) (FileRecord, FileVersionRecord, error) {
	operator, err := resolveOperator(ctx, tx, in.WorkspaceID, in.Operator)
	if err != nil {
		return FileRecord{}, FileVersionRecord{}, err
	}
	if in.MimeType == "" {
		in.MimeType = "application/octet-stream"
	}
	if in.Source == "" {
		in.Source = "manual"
	}
	now := fileTimestamp(in.NowUTC)
	existing, err := getFileByPathKey(ctx, tx, in.WorkspaceID, in.PathKey)
	isNew := errors.Is(err, ErrFileNotFound)
	if err != nil && !isNew {
		return FileRecord{}, FileVersionRecord{}, err
	}

	f := FileRecord{
		ID: existing.ID, WorkspaceID: in.WorkspaceID, Path: in.Path, PathKey: in.PathKey,
		CurrentVersion: existing.CurrentVersion + 1, SizeBytes: in.SizeBytes, SHA256: in.SHA256,
		MimeType: in.MimeType, UpdatedBy: operator, UpdatedAt: now,
	}
	if isNew {
		f.ID, err = newRecordID()
		if err != nil {
			return FileRecord{}, FileVersionRecord{}, err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO files (id, workspace_id, path, path_key, current_version, size_bytes,
				sha256, mime_type, updated_by, updated_at, deleted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
		`, f.ID, f.WorkspaceID, f.Path, f.PathKey, f.CurrentVersion, f.SizeBytes,
			f.SHA256, f.MimeType, f.UpdatedBy, f.UpdatedAt)
	} else {
		_, err = tx.ExecContext(ctx, `
			UPDATE files SET path = ?, current_version = ?, size_bytes = ?, sha256 = ?,
				mime_type = ?, updated_by = ?, updated_at = ?, deleted_at = NULL
			WHERE id = ?
		`, f.Path, f.CurrentVersion, f.SizeBytes, f.SHA256, f.MimeType, f.UpdatedBy, f.UpdatedAt, f.ID)
	}
	if err != nil {
		return FileRecord{}, FileVersionRecord{}, err
	}

	versionID, err := newRecordID()
	if err != nil {
		return FileRecord{}, FileVersionRecord{}, err
	}
	v := FileVersionRecord{
		ID: versionID, FileID: f.ID, Version: f.CurrentVersion, SHA256: f.SHA256,
		SizeBytes: f.SizeBytes, MimeType: f.MimeType, Summary: in.Summary, Source: in.Source,
		CreatedBy: operator, CreatedAt: now,
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO file_versions (id, file_id, version, sha256, size_bytes, mime_type,
			summary, source, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, v.ID, v.FileID, v.Version, v.SHA256, v.SizeBytes, v.MimeType,
		v.Summary, v.Source, v.CreatedBy, v.CreatedAt)
	if err != nil {
		return FileRecord{}, FileVersionRecord{}, err
	}
	if err := bumpFileRevision(ctx, tx, f.WorkspaceID); err != nil {
		return FileRecord{}, FileVersionRecord{}, err
	}
	return f, v, nil
}

// MarkFileDeleted 只标记仍然可见的文件，重复删除不增加工作空间修订号。
func (s *Store) MarkFileDeleted(ctx context.Context, workspaceID, pathKey, operator, nowUTC string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := markFileDeletedTx(ctx, tx, workspaceID, pathKey, operator, nowUTC); err != nil {
		return err
	}
	return tx.Commit()
}

func markFileDeletedTx(ctx context.Context, tx *sql.Tx, workspaceID, pathKey, operator, nowUTC string) error {
	operator, err := resolveOperator(ctx, tx, workspaceID, operator)
	if err != nil {
		return err
	}
	now := fileTimestamp(nowUTC)
	result, err := tx.ExecContext(ctx, `
		UPDATE files SET deleted_at = ?, updated_by = ?, updated_at = ?
		WHERE workspace_id = ? AND path_key = ? AND deleted_at IS NULL
	`, now, operator, now, workspaceID, pathKey)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrFileNotFound
	}
	return bumpFileRevision(ctx, tx, workspaceID)
}

func (s *Store) ListFileVersions(ctx context.Context, workspaceID, pathKey string) (FileRecord, []FileVersionRecord, error) {
	return s.readFileVersions(ctx, workspaceID, pathKey, nil)
}

func (s *Store) GetFileVersion(ctx context.Context, workspaceID, pathKey string, version int) (FileRecord, FileVersionRecord, error) {
	f, versions, err := s.readFileVersions(ctx, workspaceID, pathKey, &version)
	if err != nil {
		return FileRecord{}, FileVersionRecord{}, err
	}
	if len(versions) == 0 {
		return f, FileVersionRecord{}, ErrVersionNotFound
	}
	return f, versions[0], nil
}

// 两次查询共用同一读事务，避免中途有新提交导致当前版本与历史不一致。
// version 为 nil 时返回全部历史，指定版本时只读取目标记录。
func (s *Store) readFileVersions(ctx context.Context, workspaceID, pathKey string, version *int) (FileRecord, []FileVersionRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return FileRecord{}, nil, err
	}
	defer tx.Rollback()
	f, err := getFileByPathKey(ctx, tx, workspaceID, pathKey)
	if err != nil {
		return FileRecord{}, nil, err
	}

	query := `
		SELECT id, file_id, version, sha256, size_bytes, mime_type, summary, source, created_by, created_at
		FROM file_versions WHERE file_id = ?`
	args := []any{f.ID}
	if version != nil {
		query += " AND version = ?"
		args = append(args, *version)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY version DESC", args...)
	if err != nil {
		return FileRecord{}, nil, err
	}
	defer rows.Close()

	versions := []FileVersionRecord{}
	for rows.Next() {
		var v FileVersionRecord
		if err := rows.Scan(&v.ID, &v.FileID, &v.Version, &v.SHA256, &v.SizeBytes,
			&v.MimeType, &v.Summary, &v.Source, &v.CreatedBy, &v.CreatedAt); err != nil {
			return FileRecord{}, nil, err
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		return FileRecord{}, nil, err
	}
	return f, versions, nil
}
