package safepath

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNormalizeRelPath(t *testing.T) {
	for input, want := range map[string]string{
		"README.md":        "README.md",
		"docs/实验报告.docx":   "docs/实验报告.docx",
		"docs\\report.md":  "docs/report.md",
		"./docs/./a.txt":   "docs/a.txt",
		"目录 A//.gitkeep":   "目录 A/.gitkeep",
		"a..b/COM10/LPT0": "a..b/COM10/LPT0",
	} {
		if got, err := NormalizeRelPath(input); err != nil || got != want {
			t.Errorf("%q => %q, %v, 期望 %q", input, got, err, want)
		}
	}
	bad := []string{
		"", " ", "\t\r\n", ".", "./.", ".\\.", "./", "..", "../secret.txt", "docs/../../etc/passwd",
		"a/../b", "..\\outside.txt", "a\\..\\b", "a/..\\b", "/etc/passwd", "\\foo", "//server/share",
		"\\\\localhost\\c$", "\\\\?\\C:\\a", "C:foo", "C:\\Windows\\win.ini", "a.txt:hidden", "a:b/c",
		"a\x00b", "docs/a. ", "dir /a.txt", "dir./file", "a.", "a ", "docs/  /file",
		"CON", "con.txt", "PrN", "AUX", "NUL", "docs/nul.txt", "nUl .txt", "CONIN$", "COM¹.txt", "LPT²",
	}
	for i := 1; i <= 9; i++ {
		bad = append(bad, fmt.Sprintf("COM%d", i), fmt.Sprintf("docs/lPt%d.txt", i),
			fmt.Sprintf("com%d.log/a", i), fmt.Sprintf("LPT%d", i))
	}
	for _, input := range bad {
		if got, err := NormalizeRelPath(input); !errors.Is(err, ErrInvalidPath) || got != "" {
			t.Errorf("未拦截 %q => %q, %v", input, got, err)
		}
	}
}

func TestWorkspaceRoot(t *testing.T) {
	repo := t.TempDir()
	if _, err := InitWorkspaceRoot(repo, "data/team"); err == nil {
		t.Fatal("允许在数据目录创建工作空间")
	}
	w, err := InitWorkspaceRoot(repo, "workspace_data/team")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.MkdirAll("docs/子目录", 0700); err != nil {
		t.Fatal(err)
	}
	const name = "docs/子目录/a.txt"
	f, err := w.CreateExclusive("docs\\子目录\\a.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString("内容")
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.CreateExclusive(name); !errors.Is(err, os.ErrExist) {
		t.Fatalf("排他创建返回 %v", err)
	}
	if data, err := w.ReadFile(name); err != nil || string(data) != "内容" {
		t.Fatalf("读取结果 %q, %v", data, err)
	}
	if _, err := w.Stat(name); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Open("tmp/../" + name); !errors.Is(err, ErrInvalidPath) {
		t.Fatal("Open 绕过了逐段校验")
	}
	if err := w.Remove(name); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("文件仍然存在", err)
	}
}

func TestBlockExternalDirectory(t *testing.T) {
	base := t.TempDir()
	inside, outside := filepath.Join(base, "work space"), filepath.Join(base, "out side")
	for _, dir := range []string{inside, outside} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(target, []byte("原文"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(inside, "link")
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
			t.Fatalf("创建真实 Junction 失败：%v，%s", err, out)
		}
	} else if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(link, "keep.txt")); err != nil || string(data) != "原文" {
		t.Fatalf("测试外链不可用：%v", err)
	}
	if LinkFree(link) || ProbeDirWritable(link) == nil {
		t.Fatal("允许将外链用作根目录")
	}
	w, err := OpenWorkspaceRoot(inside)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err := w.ReadFile("link/keep.txt"); err == nil {
		t.Fatal("越界读取")
	}
	if f, err := w.OpenFile("link/keep.txt", os.O_WRONLY|os.O_TRUNC, 0600); err == nil {
		f.Close()
		t.Fatal("越界覆盖")
	}
	if f, err := w.CreateExclusive("link/new.txt"); err == nil {
		f.Close()
		t.Fatal("越界新建")
	}
	if w.Remove("link/keep.txt") == nil || w.MkdirAll("link/subdir", 0700) == nil {
		t.Fatal("越界删除或建目录")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "原文" {
		t.Fatal("外部文件被修改", err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 1 {
		t.Fatal("外部目录被修改", err)
	}
}

func TestProbeDirWritable(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, ".codo-health-abc.tmp")
	if err := os.WriteFile(existing, []byte("保留"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if err := ProbeDirWritable(dir); err != nil {
			t.Fatal(err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(existing) {
		t.Fatalf("探测文件残留或误删：%v, %v", entries, err)
	}
	if err := os.Remove(existing); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if ProbeDirWritable(dir) == nil {
		t.Fatal("目录删除后仍报告正常")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("探测重建了目录", err)
	}
}
