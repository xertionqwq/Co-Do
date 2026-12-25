package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func TestReadmeDoesNotReappearAfterRestart(t *testing.T) {
	repo := t.TempDir()
	db := filepath.Join(repo, "data", "test.db")
	root, err := safepath.InitWorkspaceRoot(repo, "workspace_data/default")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	t.Run("初始化并删除", func(t *testing.T) {
		store, err := storage.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		if err := ensureInitialReadme(store, root); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.CommitFileVersion(t.Context(), storage.CommitVersionInput{
			WorkspaceID: "default", Path: "README.md", PathKey: "readme.md", Operator: "lisi",
		}); err != nil {
			t.Fatal(err)
		}
		if err := root.Remove("README.md"); err != nil {
			t.Fatal(err)
		}
		if err := ensureInitialReadme(store, root); err != nil {
			t.Fatal(err)
		}
		if _, err := root.Stat("README.md"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("已纳管的文件不应被重新创建", err)
		}
		if err := store.MarkFileDeleted(t.Context(), "default", "readme.md", "lisi", ""); err != nil {
			t.Fatal(err)
		}
	})
	store, err := storage.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := ensureInitialReadme(store, root); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat("README.md"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("软删除后重启不应复活文件", err)
	}
}
