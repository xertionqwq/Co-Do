package objects

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPutGetAndIdempotentDedup(t *testing.T) {
	base := filepath.Join(t.TempDir(), "objects")
	store, err := New(base)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	payload := []byte("Co-Do 内容寻址快照测试\n")
	digest1, size1, err := store.Put("default", payload)
	if err != nil {
		t.Fatalf("Put 1 failed: %v", err)
	}
	if size1 != int64(len(payload)) || len(digest1) != 64 {
		t.Fatalf("unexpected digest=%q size=%d", digest1, size1)
	}

	digest2, size2, err := store.Put("default", payload)
	if err != nil {
		t.Fatalf("Put 2 failed: %v", err)
	}
	if digest1 != digest2 || size1 != size2 {
		t.Fatalf("dedup mismatch: (%s,%d) vs (%s,%d)", digest1, size1, digest2, size2)
	}

	got, err := store.Get("default", digest1)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("content mismatch: got %q", got)
	}
}

func TestPutReaderLimitAndCleanup(t *testing.T) {
	base := filepath.Join(t.TempDir(), "objects")
	store, err := New(base)
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	// 恰好到达上限应成功
	exact := bytes.Repeat([]byte("a"), 64)
	digest, size, err := store.PutReader("default", bytes.NewReader(exact), 64)
	if err != nil || size != 64 {
		t.Fatalf("exact limit failed: digest=%s size=%d err=%v", digest, size, err)
	}

	// 超出 1 字节应返回 ErrTooLarge 且不残留临时文件
	over := bytes.Repeat([]byte("b"), 65)
	_, _, err = store.PutReader("default", bytes.NewReader(over), 64)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
	tmpEntries, readErr := os.ReadDir(filepath.Join(base, "default", "_tmp"))
	if readErr != nil {
		t.Fatalf("ReadDir _tmp failed: %v", readErr)
	}
	if len(tmpEntries) != 0 {
		t.Fatalf("expected _tmp clean, found %d leftovers", len(tmpEntries))
	}
}

func TestInvalidDigestAndNotFound(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "objects"))
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	if _, err := store.Get("../escape", strings.Repeat("a", 64)); !errors.Is(err, ErrInvalidDigest) {
		t.Fatalf("expected ErrInvalidDigest for workspace escape, got %v", err)
	}
	if _, err := store.Get("default", "NOT_A_VALID_HEX"); !errors.Is(err, ErrInvalidDigest) {
		t.Fatalf("expected ErrInvalidDigest for invalid hash, got %v", err)
	}
	if _, err := store.Open("default", strings.Repeat("0", 64)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}
