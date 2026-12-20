package storage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func openTestStore(t *testing.T, dbPath string) *Store {
	t.Helper()
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestColdStartAndReopen(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "Code Project", "Co-Do")
	dbPath := filepath.Join(repo, "data", "codo.db")
	wantWorkspace := Workspace{
		ID:          "default",
		Name:        "软件工程课程设计",
		Description: "Co-Do 第三小组共享协作空间",
		Revision:    1,
	}
	wantMembers := []Member{
		{"zhangsan", "张三", "owner", "#60a5fa"},
		{"lisi", "李四", "member", "#34d399"},
		{"wangwu", "王五", "member", "#a78bfa"},
	}
	const newName = "课程设计新名称"
	const newReadme = "# 小组自定义说明\n"

	// 每个子测试结束时关闭数据库和目录句柄，模拟完整重启。
	for _, phase := range []string{"冷启动", "重开"} {
		t.Run(phase, func(t *testing.T) {
			s := openTestStore(t, dbPath)
			if err := s.Ping(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dbPath); err != nil {
				t.Fatal(err)
			}
			root, err := safepath.InitWorkspaceRoot(repo, "workspace_data/default")
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if err := EnsureDefaultReadme(root); err != nil {
				t.Fatal(err)
			}
			data, err := root.ReadFile("README.md")
			if err != nil {
				t.Fatal(err)
			}
			w, members, err := s.GetDefaultWorkspace(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			want := wantWorkspace
			if phase == "重开" {
				want.Name = newName
			}
			if w != want || !slices.Equal(members, wantMembers) {
				t.Fatalf("工作空间或成员不符: %+v, %+v", w, members)
			}
			if phase == "重开" {
				if string(data) != newReadme {
					t.Fatalf("README.md 被覆盖: %q", data)
				}
				return
			}
			if len(data) == 0 {
				t.Fatal("初始 README.md 为空")
			}
			if _, err := s.db.Exec("UPDATE workspaces SET name = ? WHERE id = 'default'", newName); err != nil {
				t.Fatal(err)
			}
			f, err := root.OpenFile("README.md", os.O_WRONLY|os.O_TRUNC, 0600)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString(newReadme)
			if err := errors.Join(err, f.Close()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestForeignKeysAcrossConnections(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "codo.db")
	check := func(t *testing.T, s *Store) {
		t.Helper()
		_, err := s.db.Exec(`
			INSERT INTO members (id, workspace_id, name, role, avatar_color)
			VALUES ('orphan', 'missing', '测试成员', 'member', '#ffffff')
		`)
		var sqliteErr *sqlite.Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code() != sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
			t.Fatalf("预期外键约束错误，实际为 %v", err)
		}
	}
	t.Run("首次连接与连接池重建", func(t *testing.T) {
		s := openTestStore(t, dbPath)
		check(t, s)
		// 释放唯一空闲连接，强制下一次操作重新连接。
		s.db.SetMaxIdleConns(0)
		check(t, s)
	})
	t.Run("关闭后重开", func(t *testing.T) {
		check(t, openTestStore(t, dbPath))
	})
}

func TestDefaultWorkspaceMembersAndMissingWorkspace(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "codo.db"))
	ctx := t.Context()
	// 王五与张三同序时按 ID 排列，验证排序不依赖插入顺序。
	if _, err := s.db.Exec("UPDATE members SET sort_order = 1 WHERE id = 'wangwu'"); err != nil {
		t.Fatal(err)
	}
	_, members, err := s.GetDefaultWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 3 || members[0].ID != "wangwu" || members[1].ID != "zhangsan" || members[2].ID != "lisi" {
		t.Fatalf("成员顺序错误: %+v", members)
	}

	if _, err := s.db.Exec("DELETE FROM members"); err != nil {
		t.Fatal(err)
	}
	_, members, err = s.GetDefaultWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(members)
	if err != nil || members == nil || string(data) != "[]" {
		t.Fatalf("预期非 nil 空切片且 JSON 为 []，实际为 %s，错误 %v", data, err)
	}

	if _, err := s.db.Exec("DELETE FROM workspaces WHERE id = 'default'"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetDefaultWorkspace(ctx); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("预期 ErrWorkspaceNotFound，实际为 %v", err)
	}
}
