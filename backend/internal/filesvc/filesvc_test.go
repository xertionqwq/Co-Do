package filesvc

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xertionqwq/co-do/backend/internal/objects"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func setupTestService(t *testing.T) (*Service, string, *storage.Store) {
	t.Helper()
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "workspace_data", "default")
	if err := os.MkdirAll(wsDir, 0700); err != nil {
		t.Fatalf("MkdirAll wsDir failed: %v", err)
	}
	store, err := storage.Open(filepath.Join(tmp, "data", "codo.db"))
	if err != nil {
		t.Fatalf("storage.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	root, err := safepath.OpenWorkspaceRoot(wsDir)
	if err != nil {
		t.Fatalf("OpenWorkspaceRoot failed: %v", err)
	}
	if err := storage.EnsureDefaultReadme(root); err != nil {
		_ = root.Close()
		t.Fatalf("EnsureDefaultReadme failed: %v", err)
	}
	_ = root.Close()

	objStore, err := objects.New(filepath.Join(tmp, "data", "objects"))
	if err != nil {
		t.Fatalf("objects.New failed: %v", err)
	}
	return New(wsDir, store, objStore), wsDir, store
}

func makeTinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 52, G: 211, B: 153, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode failed: %v", err)
	}
	return buf.Bytes()
}

func TestFileLifecycleSyncExternalConflictRestoreAndSoftDelete(t *testing.T) {
	ctx := context.Background()
	svc, wsDir, _ := setupTestService(t)

	// 1. 首次列目录自动纳管 README.md 为 v1
	tree, err := svc.ListTree(ctx)
	if err != nil {
		t.Fatalf("ListTree failed: %v", err)
	}
	if tree.TotalFiles != 1 || len(tree.Items) != 1 || tree.Items[0].Path != "README.md" || tree.Items[0].Version != 1 {
		t.Fatalf("unexpected initial tree: %+v", tree)
	}

	// 2. 大小写别名新建碰撞（readme.md vs README.md）应返回 ConflictError 而非分裂记录
	_, _, err = svc.SaveText(ctx, SaveTextInput{
		Path:            "readme.md",
		Content:         "conflict",
		ExpectedVersion: 0,
		Operator:        "lisi",
	})
	var conflictErr *ConflictError
	if !errors.As(err, &conflictErr) || conflictErr.Info.CurrentVersion != 1 {
		t.Fatalf("expected ConflictError(v1) for case alias, got %v", err)
	}

	// 3. 在线编辑保存 v1 -> v2
	d2, created, err := svc.SaveText(ctx, SaveTextInput{
		Path:            "README.md",
		Content:         "# v2 正文\n",
		ExpectedVersion: 1,
		Summary:         "张三补充章节",
		Operator:        "zhangsan",
	})
	if err != nil || created || d2.Version != 2 {
		t.Fatalf("SaveText v2 failed: created=%v d2=%+v err=%v", created, d2, err)
	}

	// 4. 外部直接修改磁盘文件 -> 网页拿着 expectedVersion=2 保存必须先归档外部版本 v3 并返 409
	if err := os.WriteFile(filepath.Join(wsDir, "README.md"), []byte("# 外部修改内容\n"), 0600); err != nil {
		t.Fatalf("external write failed: %v", err)
	}
	_, _, err = svc.SaveText(ctx, SaveTextInput{
		Path:            "README.md",
		Content:         "# 李四旧基准改动\n",
		ExpectedVersion: 2,
		Operator:        "lisi",
	})
	conflictErr = nil
	if !errors.As(err, &conflictErr) || conflictErr.Info.CurrentVersion != 3 {
		t.Fatalf("expected ConflictError(v3) after external edit, got %v", err)
	}

	// 5. 无损恢复 v1 -> 生成 v4，历史保留 v4/v3/v2/v1 且磁盘回到 v1 正文
	restored, err := svc.RestoreVersion(ctx, RestoreInput{
		Path:            "README.md",
		TargetVersion:   1,
		ExpectedVersion: 3,
		Operator:        "wangwu",
	})
	if err != nil || restored.Version != 4 || restored.Content == nil || !strings.Contains(*restored.Content, "软件工程课程设计") {
		t.Fatalf("RestoreVersion failed: restored=%+v err=%v", restored, err)
	}
	vers, err := svc.ListVersions(ctx, "README.md")
	if err != nil || len(vers.Versions) != 4 || vers.Versions[0].Version != 4 || vers.Versions[0].Source != "restore" {
		t.Fatalf("unexpected versions after restore: %+v err=%v", vers, err)
	}

	// 6. 新建文件 notes.md (v1) -> 编辑 (v2) -> 删除 -> 同名重建必须单调递增至 v3
	n1, created, err := svc.SaveText(ctx, SaveTextInput{
		Path: "docs/notes.md", Content: "n1", ExpectedVersion: 0, Operator: "lisi",
	})
	if err != nil || !created || n1.Version != 1 {
		t.Fatalf("create notes.md failed: created=%v n1=%+v err=%v", created, n1, err)
	}
	if _, _, err := svc.SaveText(ctx, SaveTextInput{
		Path: "docs/notes.md", Content: "n2", ExpectedVersion: 1, Operator: "lisi",
	}); err != nil {
		t.Fatalf("update notes.md failed: %v", err)
	}
	if _, err := svc.Delete(ctx, "docs/notes.md", 2, "lisi"); err != nil {
		t.Fatalf("delete notes.md failed: %v", err)
	}
	n3, created, err := svc.SaveText(ctx, SaveTextInput{
		Path: "docs/notes.md", Content: "n3-recreated", ExpectedVersion: 0, Operator: "zhangsan",
	})
	if err != nil || !created || n3.Version != 3 {
		t.Fatalf("recreate after soft delete expected v3, got created=%v n3=%+v err=%v", created, n3, err)
	}
}

func TestFoldersSafetyLimitsAndInlineDetection(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := setupTestService(t)

	// 1. 建目录、重复建目录 409、文件目录同名 409、删非空目录 409、删空目录成功
	if got, err := svc.CreateFolder(ctx, "assets/img"); err != nil || got != "assets/img" {
		t.Fatalf("CreateFolder failed: got=%q err=%v", got, err)
	}
	if _, err := svc.CreateFolder(ctx, "assets/img"); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("expected ErrAlreadyExists, got %v", err)
	}
	if _, err := svc.CreateFolder(ctx, "README.md"); !errors.Is(err, ErrPathConflict) {
		t.Fatalf("expected ErrPathConflict for folder over file, got %v", err)
	}
	if _, err := svc.Delete(ctx, "assets", 0, "zhangsan"); !errors.Is(err, ErrDirNotEmpty) {
		t.Fatalf("expected ErrDirNotEmpty for non-empty dir, got %v", err)
	}
	if _, err := svc.Delete(ctx, "assets/img", 0, "zhangsan"); err != nil {
		t.Fatalf("delete empty child dir failed: %v", err)
	}
	if _, err := svc.Delete(ctx, "assets", 0, "zhangsan"); err != nil {
		t.Fatalf("delete now-empty parent dir failed: %v", err)
	}

	// 2. 拒绝保留前缀 .codo- 与非法操作者
	if _, _, err := svc.SaveText(ctx, SaveTextInput{
		Path: ".codo-fake.tmp", Content: "x", ExpectedVersion: 0,
	}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for reserved prefix, got %v", err)
	}
	if _, _, err := svc.SaveText(ctx, SaveTextInput{
		Path: "ok.txt", Content: "x", ExpectedVersion: 0, Operator: "ghost",
	}); !errors.Is(err, ErrInvalidOperator) {
		t.Fatalf("expected ErrInvalidOperator, got %v", err)
	}

	// 3. 超 2MB 文本拒绝
	tooBigText := strings.Repeat("a", MaxTextBytes+1)
	if _, _, err := svc.SaveText(ctx, SaveTextInput{
		Path: "big.txt", Content: tooBigText, ExpectedVersion: 0,
	}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge for >2MB text, got %v", err)
	}

	// 4. 安全光栅图片 PNG SafeInline=true；恶意 SVG / HTML 强制 SafeInline=false
	pngBytes := makeTinyPNG(t)
	if _, _, err := svc.SaveUpload(ctx, UploadInput{
		Dir: "media", Filename: "chart.png", Reader: bytes.NewReader(pngBytes), ExpectedVersion: 0,
	}); err != nil {
		t.Fatalf("upload png failed: %v", err)
	}
	pngRaw, err := svc.OpenRaw(ctx, "media/chart.png", 0)
	if err != nil {
		t.Fatalf("OpenRaw png failed: %v", err)
	}
	_ = pngRaw.Body.Close()
	if !pngRaw.SafeInline || pngRaw.MimeType != "image/png" {
		t.Fatalf("expected png SafeInline=true image/png, got %+v", pngRaw)
	}

	svgContent := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`
	if _, _, err := svc.SaveText(ctx, SaveTextInput{
		Path: "media/evil.svg", Content: svgContent, ExpectedVersion: 0,
	}); err != nil {
		t.Fatalf("save svg failed: %v", err)
	}
	svgRaw, err := svc.OpenRaw(ctx, "media/evil.svg", 0)
	if err != nil {
		t.Fatalf("OpenRaw svg failed: %v", err)
	}
	_ = svgRaw.Body.Close()
	if svgRaw.SafeInline {
		t.Fatalf("svg MUST NOT be SafeInline")
	}
}

func TestAgentTextSnapshots(t *testing.T) {
	svc, _, _ := setupTestService(t)
	for body, want := range map[string]error{
		"bad\x00text": ErrBinaryFile, "\xff": ErrBinaryFile, strings.Repeat("x", MaxAgentTextBytes+1): ErrTooLarge,
	} {
		if _, _, err := svc.PutAgentText("docs/a.md", body); !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
	data := makeTinyPNG(t)
	digest, size, err := svc.objStore.Put(DefaultWorkspaceID, data)
	if err != nil || !errors.Is(svc.CheckAgentBase("logo.png", digest, size), ErrBinaryFile) {
		t.Fatal("未拦截二进制基线", err)
	}
}
