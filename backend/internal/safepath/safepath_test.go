package safepath

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeRelPathMixedSeparators(t *testing.T) {
	for input, want := range map[string]string{
		`./docs//.\实验报告.docx`: "docs/实验报告.docx",
		`docs\./a.txt`:         "docs/a.txt",
		`目录\\子目录///`:           "目录/子目录",
		".hidden/CONsole.txt": ".hidden/CONsole.txt",
	} {
		if got, err := NormalizeRelPath(input); err != nil || got != want {
			t.Errorf("NormalizeRelPath(%q) = %q, %v，期望 %q", input, got, err, want)
		}
	}
	for _, input := range []string{
		`./\./`, `docs\.\..//a.txt`, `a.txt:stream`, "docs/a\x00.txt",
		"docs/cOn.tar.gz", "aux.log/子目录", `docs\PRN.md`, `a\COM1.log`, "docs/Lpt9./x",
	} {
		if got, err := NormalizeRelPath(input); err == nil || got != "" {
			t.Errorf("未拦截 %q，得到 %q, %v", input, got, err)
		}
	}
}

func TestProbeEmptyDirectory(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := ProbeDirWritable(dir); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("探测后目录应为空，得到 %v, %v", entries, err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := ProbeDirWritable(dir); err == nil {
		t.Fatal("目录已删除，探测仍成功")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("探测不应重建目录，Stat 返回 %v", err)
	}
}
