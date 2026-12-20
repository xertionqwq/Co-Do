package storage

import (
	"encoding/hex"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func checkRevision(t *testing.T, s *Store, want int) {
	t.Helper()
	w, _, err := s.GetDefaultWorkspace(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if w.Revision != want {
		t.Fatalf("工作空间修订号为 %d，预期 %d", w.Revision, want)
	}
}

func checkRecordID(t *testing.T, id string) {
	t.Helper()
	if data, err := hex.DecodeString(id); err != nil || len(data) != 16 {
		t.Fatalf("记录 ID 应为 16 字节的十六进制编码，实际为 %q", id)
	}
}

func TestFileVersionLifecycle(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "codo.db")
	const key = "docs/readme.md"
	in := CommitVersionInput{
		WorkspaceID: "default", Path: "Docs/README.md", PathKey: key,
		SHA256: strings.Repeat("a", 64), SizeBytes: 12, MimeType: "text/markdown",
		Summary: "首次同步", Source: "sync", NowUTC: "2026-12-20T03:45:00Z",
	}
	var latest FileRecord
	var history []FileVersionRecord

	t.Run("提交、改大小写、删除和同名重建", func(t *testing.T) {
		s := openTestStore(t, dbPath)
		ctx := t.Context()
		checkRevision(t, s, 1)
		files, err := s.ListFiles(ctx, "default", false)
		if err != nil || files == nil || len(files) != 0 {
			t.Fatalf("初始文件列表应为空切片，实际为 %#v，错误 %v", files, err)
		}

		commit := func(wantVersion int, wantOperator string) {
			t.Helper()
			f, v, err := s.CommitFileVersion(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			checkRecordID(t, f.ID)
			checkRecordID(t, v.ID)
			if wantVersion > 1 && f.ID != latest.ID {
				t.Fatalf("同一路径的文件 ID 发生变化: %q -> %q", latest.ID, f.ID)
			}
			wantFile := FileRecord{
				ID: f.ID, WorkspaceID: "default", Path: in.Path, PathKey: key,
				CurrentVersion: wantVersion, SizeBytes: in.SizeBytes, SHA256: in.SHA256,
				MimeType: in.MimeType, UpdatedBy: wantOperator, UpdatedAt: in.NowUTC,
			}
			wantVersionRecord := FileVersionRecord{
				ID: v.ID, FileID: f.ID, Version: wantVersion, SHA256: in.SHA256,
				SizeBytes: in.SizeBytes, MimeType: in.MimeType, Summary: in.Summary,
				Source: in.Source, CreatedBy: wantOperator, CreatedAt: in.NowUTC,
			}
			if f != wantFile || v != wantVersionRecord {
				t.Fatalf("v%d 提交结果错误: %+v, %+v", wantVersion, f, v)
			}
			files, err := s.ListFiles(ctx, "default", false)
			if err != nil || !slices.Equal(files, []FileRecord{f}) {
				t.Fatalf("应只有一条可见记录: %+v，错误 %v", files, err)
			}
			latest = f
			history = append(history, v)
		}

		commit(1, "zhangsan")
		checkRevision(t, s, 2)

		in.Path, in.SHA256, in.SizeBytes = "docs/readme.md", strings.Repeat("b", 64), 25
		in.Operator, in.Summary, in.Source = "lisi", "修改说明", "edit"
		in.NowUTC = "2026-12-20T03:46:00Z"
		commit(2, "lisi")
		checkRevision(t, s, 3)

		const deletedAt = "2026-12-20T03:47:00Z"
		if err := s.MarkFileDeleted(ctx, "default", key, "wangwu", deletedAt); err != nil {
			t.Fatal(err)
		}
		checkRevision(t, s, 4)
		latest.DeletedAt, latest.UpdatedAt, latest.UpdatedBy = deletedAt, deletedAt, "wangwu"
		deleted, err := s.GetFileByPathKey(ctx, "default", key)
		if err != nil || deleted != latest {
			t.Fatalf("软删除状态错误: %+v，错误 %v", deleted, err)
		}
		files, err = s.ListFiles(ctx, "default", false)
		if err != nil || files == nil || len(files) != 0 {
			t.Fatalf("软删除后可见列表应为空切片: %#v，错误 %v", files, err)
		}
		files, err = s.ListFiles(ctx, "default", true)
		if err != nil || !slices.Equal(files, []FileRecord{deleted}) {
			t.Fatalf("未查到软删除记录: %+v，错误 %v", files, err)
		}
		if err := s.MarkFileDeleted(ctx, "default", key, "lisi", ""); !errors.Is(err, ErrFileNotFound) {
			t.Fatalf("重复删除应返回 ErrFileNotFound，实际为 %v", err)
		}
		checkRevision(t, s, 4)
		f, v, err := s.GetFileVersion(ctx, "default", key, 1)
		if err != nil || f != deleted || v != history[0] {
			t.Fatalf("软删除后读取 v1 错误: %+v, %+v，错误 %v", f, v, err)
		}

		in.Path, in.SHA256, in.SizeBytes = "DOCS/ReadMe.md", strings.Repeat("c", 64), 37
		in.Operator, in.Summary, in.Source = "zhangsan", "同名重建", "upload"
		in.NowUTC, in.MimeType = "2026-12-20T03:48:00Z", "text/plain"
		commit(3, "zhangsan")
		checkRevision(t, s, 5)
	})

	// 关闭后重开会再次执行建表与种子 SQL，所有版本和修订号都应保留。
	t.Run("重新初始化后历史完整且倒序", func(t *testing.T) {
		if len(history) != 3 {
			t.Skip("需要先完成三次提交")
		}
		s := openTestStore(t, dbPath)
		ctx := t.Context()
		checkRevision(t, s, 5)
		f, versions, err := s.ListFileVersions(ctx, "default", key)
		want := []FileVersionRecord{history[2], history[1], history[0]}
		if err != nil || f != latest || !slices.Equal(versions, want) {
			t.Fatalf("重新初始化后文件或历史错误: %+v, %+v，错误 %v", f, versions, err)
		}
		for _, wantVersion := range history {
			f, v, err := s.GetFileVersion(ctx, "default", key, wantVersion.Version)
			if err != nil || f != latest || v != wantVersion {
				t.Fatalf("读取 v%d 错误: %+v, %+v，错误 %v", wantVersion.Version, f, v, err)
			}
		}
	})
}

func TestFileMembersAndErrors(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "codo.db"))
	ctx := t.Context()
	for _, tc := range []struct {
		workspaceID string
		memberID    string
		want        bool
	}{
		{"default", "zhangsan", true},
		{"default", "lisi", true},
		{"default", "unknown", false},
		{"other", "zhangsan", false},
	} {
		got, err := s.HasMember(ctx, tc.workspaceID, tc.memberID)
		if err != nil || got != tc.want {
			t.Fatalf("HasMember(%q, %q) = %t，错误 %v", tc.workspaceID, tc.memberID, got, err)
		}
	}

	in := CommitVersionInput{WorkspaceID: "default", Path: "a", PathKey: "a", SHA256: "abc", Operator: "unknown"}
	if _, _, err := s.CommitFileVersion(ctx, in); !errors.Is(err, ErrInvalidOperator) {
		t.Fatalf("非法成员提交应返回 ErrInvalidOperator，实际为 %v", err)
	}
	if _, err := s.GetFileByPathKey(ctx, "default", "a"); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("查询不存在的文件应返回 ErrFileNotFound，实际为 %v", err)
	}
	if _, _, err := s.ListFileVersions(ctx, "default", "a"); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("查询不存在的文件历史应返回 ErrFileNotFound，实际为 %v", err)
	}
	if _, _, err := s.GetFileVersion(ctx, "default", "a", 1); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("查询不存在的文件版本应返回 ErrFileNotFound，实际为 %v", err)
	}
	checkRevision(t, s, 1)

	in.Operator = ""
	f, v, err := s.CommitFileVersion(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339, f.UpdatedAt); err != nil || !strings.HasSuffix(f.UpdatedAt, "Z") ||
		v.CreatedAt != f.UpdatedAt || v.Source != "manual" || v.MimeType != "application/octet-stream" {
		t.Fatalf("提交默认值错误: %+v, %+v", f, v)
	}
	if _, _, err := s.GetFileVersion(ctx, "default", "a", 0); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("不存在的版本应返回 ErrVersionNotFound，实际为 %v", err)
	}
	if err := s.MarkFileDeleted(ctx, "default", "a", "unknown", ""); !errors.Is(err, ErrInvalidOperator) {
		t.Fatalf("非法成员删除应返回 ErrInvalidOperator，实际为 %v", err)
	}
	checkRevision(t, s, 2)
	if err := s.MarkFileDeleted(ctx, "default", "a", "", ""); err != nil {
		t.Fatal(err)
	}
	deleted, err := s.GetFileByPathKey(ctx, "default", "a")
	if err != nil || deleted.UpdatedBy != "zhangsan" || deleted.DeletedAt == "" || deleted.UpdatedAt != deleted.DeletedAt {
		t.Fatalf("删除默认值错误: %+v，错误 %v", deleted, err)
	}
	checkRevision(t, s, 3)
}

func TestFileKeysAndEmptyHistory(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "codo.db"))
	ctx := t.Context()
	// 直接插入元数据，单独验证数据库约束和没有历史时的返回值。
	const insert = `INSERT INTO files (id, workspace_id, path, path_key, sha256, updated_at)
		VALUES (?, 'default', ?, ?, 'abc', '2026-12-20T03:45:00Z')`
	if _, err := s.db.Exec(insert, "1", "B.txt", "b.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(insert, "2", "a.txt", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(insert, "3", "b.txt", "b.txt"); err == nil {
		t.Fatal("同一工作空间不应允许重复的 path_key")
	}
	files, err := s.ListFiles(ctx, "default", false)
	if err != nil || len(files) != 2 || files[0].ID != "2" || files[1].ID != "1" {
		t.Fatalf("文件未按 path_key 升序排列: %+v，错误 %v", files, err)
	}
	f, versions, err := s.ListFileVersions(ctx, "default", "a.txt")
	if err != nil || f != files[0] || versions == nil || len(versions) != 0 {
		t.Fatalf("无历史时应返回文件与非 nil 空切片: %+v, %#v，错误 %v", f, versions, err)
	}
}

func TestFileChangeRollback(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "codo.db"))
	ctx := t.Context()
	in := CommitVersionInput{WorkspaceID: "default", Path: "a", PathKey: "a", SHA256: "abc"}
	first, v1, err := s.CommitFileVersion(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	// 在事务最后一步制造失败，检查前面写入的文件状态和历史是否一起回滚。
	if _, err := s.db.Exec(`
		CREATE TRIGGER reject_revision BEFORE UPDATE OF revision ON workspaces
		BEGIN SELECT RAISE(ABORT, '拒绝修订号更新'); END;
	`); err != nil {
		t.Fatal(err)
	}
	in.SHA256 = "def"
	if _, _, err := s.CommitFileVersion(ctx, in); err == nil {
		t.Fatal("修订号更新失败时提交应失败")
	}
	if err := s.MarkFileDeleted(ctx, "default", "a", "lisi", ""); err == nil {
		t.Fatal("修订号更新失败时软删除应失败")
	}
	f, versions, err := s.ListFileVersions(ctx, "default", "a")
	if err != nil || f != first || !slices.Equal(versions, []FileVersionRecord{v1}) {
		t.Fatalf("事务未完整回滚: %+v, %+v，错误 %v", f, versions, err)
	}
	checkRevision(t, s, 2)
}
