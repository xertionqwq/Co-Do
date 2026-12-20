package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testRepo(t *testing.T) string {
	t.Helper()
	for _, key := range []string{"CODO_REPO_ROOT", "CODO_PORT", "CODO_DB_PATH", "CODO_OBJECTS_DIR", "CODO_WORKSPACE_DIR", "DEEPSEEK_API_KEY"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(t.TempDir(), "Code Project", "Co-Do")
	if err := os.MkdirAll(filepath.Join(root, "backend"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"AGENTS.md", "backend/go.mod"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	return root
}

func mustLoad(t *testing.T) Config {
	t.Helper()
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestRepoRootAndDefaults(t *testing.T) {
	root := testRepo(t)
	want := Config{
		RepoRoot:     root,
		Port:         8080,
		DBPath:       filepath.Join(root, "data", "codo.db"),
		ObjectsDir:   filepath.Join(root, "data", "objects"),
		WorkspaceDir: filepath.Join(root, "workspace_data", "default"),
		WorkspaceRel: "workspace_data/default",
	}
	for _, dir := range []string{root, filepath.Join(root, "backend")} {
		t.Chdir(dir)
		if got := mustLoad(t); got != want {
			t.Fatalf("目录 %s 下的配置不一致：%+v", dir, got)
		}
	}
	t.Chdir(filepath.Dir(root))
	if _, err := Load(); err == nil {
		t.Fatal("缺少仓库标记仍加载成功")
	}
	t.Setenv("CODO_REPO_ROOT", root)
	if got := mustLoad(t); got != want {
		t.Fatal(got)
	}
	t.Setenv("CODO_REPO_ROOT", filepath.Join(root, "backend"))
	if _, err := Load(); err == nil {
		t.Fatal("接受了错误的根目录覆盖")
	}
}

func TestConfigPriorityAndSecret(t *testing.T) {
	root := testRepo(t)
	const secret = "fake-test-secret"
	env := "\uFEFF# 注释\r\nCODO_PORT=9010 # 本机\r\nCODO_DB_PATH='db files/team.db'\n" +
		"CODO_WORKSPACE_DIR=workspace_data\\team\nDEEPSEEK_API_KEY=\"  " + secret + "  \"\n"
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte(env), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := mustLoad(t)
	if !cfg.DeepSeekConfigured || strings.Contains(fmt.Sprint(cfg), secret) ||
		cfg.Port != 9010 || cfg.DBPath != filepath.Join(root, "db files", "team.db") ||
		cfg.WorkspaceRel != "workspace_data/team" {
		t.Fatal("未正确加载根目录 .env 或泄露密钥")
	}
	t.Chdir("backend")
	if mustLoad(t) != cfg {
		t.Fatal("切换目录改变了配置")
	}
	t.Setenv("CODO_PORT", "9020")
	t.Setenv("CODO_WORKSPACE_DIR", filepath.Join(root, "workspace_data", "项目 A"))
	t.Setenv("CODO_DB_PATH", "custom/test.db")
	for _, key := range []string{"", " \t\n "} {
		t.Setenv("DEEPSEEK_API_KEY", key)
		got := mustLoad(t)
		if got.Port != 9020 || got.DeepSeekConfigured || got.WorkspaceRel != "workspace_data/项目 A" ||
			got.DBPath != filepath.Join(root, "custom", "test.db") {
			t.Fatal("进程环境变量没有覆盖 .env")
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("DEEPSEEK_API_KEY='"+secret), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal("未安全报告 .env 格式错误")
	}
}

func TestObjectsDir(t *testing.T) {
	root := testRepo(t)
	t.Setenv("CODO_DB_PATH", "custom/team.db")
	for value, want := range map[string]string{
		"":                              filepath.Join(root, "custom", "objects"),
		`snapshots\team`:                filepath.Join(root, "snapshots", "team"),
		filepath.Join(root, "快照"): filepath.Join(root, "快照"),
	} {
		t.Setenv("CODO_OBJECTS_DIR", value)
		if got := mustLoad(t).ObjectsDir; got != want {
			t.Errorf("CODO_OBJECTS_DIR=%q 得到 %q，期望 %q", value, got, want)
		}
	}
}

func TestInvalidConfig(t *testing.T) {
	root := testRepo(t)
	for key, values := range map[string][]string{
		"CODO_PORT":          {"", "-1", "0", "65536", "abc"},
		"CODO_DB_PATH":       {"", "workspace_data/default/a.db", "workspace_data/other/a.db", "workspace_data/a.db"},
		"CODO_OBJECTS_DIR":   {"workspace_data", "workspace_data/default/objects", "workspace_data/other", root, "../objects"},
		"CODO_WORKSPACE_DIR": {"", ".", "workspace_data", "data", "workspace_data2/team", "workspace_data/../data",
			"workspace_data/./..", "workspace_data\\..\\data", "workspace_data/CON", filepath.Dir(root), filepath.Join(root, "other")},
	} {
		for _, v := range values {
			t.Run(key+"="+v, func(t *testing.T) {
				t.Setenv(key, v)
				if _, err := Load(); err == nil {
					t.Fatalf("未拒绝 %s=%q", key, v)
				}
			})
		}
	}
}
