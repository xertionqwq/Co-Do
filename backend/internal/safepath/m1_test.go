package safepath

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

func TestValidateUserPathRejectsReservedPrefix(t *testing.T) {
	cases := []string{
		".codo-health-1.tmp",
		".CODO-write-abc.tmp",
		"docs/.codo-hidden/a.txt",
		"docs/.CoDo-test",
	}
	for _, tc := range cases {
		_, err := ValidateUserPath(tc)
		if !errors.Is(err, ErrInvalidPath) || !errors.Is(err, ErrReservedPrefix) {
			t.Fatalf("ValidateUserPath(%q) expected ErrInvalidPath+ErrReservedPrefix, got %v", tc, err)
		}
	}

	got, err := ValidateUserPath("docs\\实验报告.md")
	if err != nil || got != "docs/实验报告.md" {
		t.Fatalf("ValidateUserPath valid failed: got=%q err=%v", got, err)
	}
	if PathKey("Docs/README.MD") != "docs/readme.md" {
		t.Fatalf("PathKey mismatch: %q", PathKey("Docs/README.MD"))
	}
}

func TestWriteFileAtomicExclusiveAndReadDirFilter(t *testing.T) {
	dir := t.TempDir()
	root, err := OpenWorkspaceRoot(dir)
	if err != nil {
		t.Fatalf("OpenWorkspaceRoot failed: %v", err)
	}
	defer root.Close()

	if err := root.WriteFileExclusive("docs/note.md", []byte("v1")); err != nil {
		t.Fatalf("WriteFileExclusive failed: %v", err)
	}
	if err := root.WriteFileExclusive("docs/note.md", []byte("dup")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected os.ErrExist on duplicate exclusive create, got %v", err)
	}

	if err := root.WriteFileAtomic("docs/note.md", []byte("v2-atomic")); err != nil {
		t.Fatalf("WriteFileAtomic failed: %v", err)
	}
	got, err := root.ReadFile("docs/note.md")
	if err != nil || !bytes.Equal(got, []byte("v2-atomic")) {
		t.Fatalf("unexpected content after atomic write: %q err=%v", got, err)
	}

	// 写入内部保留前缀文件，验证 ReadDir 自动过滤不展示
	if err := root.WriteFileExclusive(".codo-internal.tmp", []byte("tmp")); err != nil {
		t.Fatalf("write internal tmp failed: %v", err)
	}
	entries, err := root.ReadDir("")
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	for _, e := range entries {
		if e.Name() == ".codo-internal.tmp" {
			t.Fatalf("ReadDir should hide .codo-* reserved entries")
		}
	}
}
