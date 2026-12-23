package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type fakeStore struct {
	ping      func(context.Context) error
	workspace storage.Workspace
	members   []storage.Member
	err       error
}

func (s fakeStore) Ping(ctx context.Context) error {
	return s.ping(ctx)
}

func (s fakeStore) GetDefaultWorkspace(context.Context) (storage.Workspace, []storage.Member, error) {
	return s.workspace, s.members, s.err
}

func getJSON(t *testing.T, handler http.Handler, path string, wantCode int) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != wantCode {
		t.Fatalf("HTTP 状态码 = %d，期望 %d", rec.Code, wantCode)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if strings.HasPrefix(path, "/api/health") && rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("健康检查缺少 Cache-Control: no-store")
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestHealth(t *testing.T) {
	const secret = "sk-test-private"
	t.Setenv("DEEPSEEK_API_KEY", secret)
	var logs bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)

	root := t.TempDir()
	cfg := config.Config{
		RepoRoot:           root,
		DBPath:             filepath.Join(root, "data", "private.db"),
		WorkspaceDir:       filepath.Join(root, "workspace_data", "default"),
		WorkspaceRel:       "workspace_data/default",
		DeepSeekConfigured: true,
		AgentProvider:      "deepseek",
		AgentModel:         "deepseek-chat",
	}
	if err := os.MkdirAll(cfg.WorkspaceDir, 0o700); err != nil {
		t.Fatal(err)
	}

	var pingErr error
	store := fakeStore{ping: func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 2*time.Second || ctx.Err() != nil {
			t.Error("数据库探测需要有效的 2 秒超时")
		}
		return pingErr
	}}
	handler := NewHandler(Deps{Config: cfg, Store: store})
	check := func(code int, status, database, directory string) {
		t.Helper()
		body := getJSON(t, handler, "/api/health?token="+secret, code)
		stamp, _ := body["timestamp"].(string)
		parsed, err := time.Parse(time.RFC3339, stamp)
		if err != nil || stamp != parsed.UTC().Format(time.RFC3339) {
			t.Fatalf("时间戳不是 UTC RFC3339 格式：%q", stamp)
		}
		// 比较完整响应，额外字段、绝对路径或原始错误都会导致失败。
		want := map[string]any{
			"status":             status,
			"version":            "0.5.0-m4",
			"database":           database,
			"workspaceDir":       map[string]any{"status": directory, "path": cfg.WorkspaceRel},
			"deepseekConfigured": true,
			"agentProvider":      "deepseek",
			"agentModel":         "deepseek-chat",
			"timestamp":          stamp,
		}
		if !reflect.DeepEqual(body, want) {
			t.Fatalf("健康检查响应 = %v，期望 %v", body, want)
		}
	}

	check(http.StatusOK, "ok", "ok", "ok")
	pingErr = fmt.Errorf("sqlite failure: %s %s", cfg.DBPath, secret)
	check(http.StatusServiceUnavailable, "degraded", "error", "ok")
	pingErr = nil

	// 只删除空目录，探测文件残留或 Windows 句柄未释放都会让删除失败。
	if err := os.Remove(cfg.WorkspaceDir); err != nil {
		t.Fatal(err)
	}
	check(http.StatusServiceUnavailable, "degraded", "ok", "error")
	if _, err := os.Stat(cfg.WorkspaceDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("探测后目录应仍不存在，Stat 返回 %v", err)
	}
	for _, private := range []string{root, secret, "sqlite failure"} {
		if strings.Contains(logs.String(), private) {
			t.Fatal("日志泄露了敏感信息")
		}
	}
}

func TestWorkspace(t *testing.T) {
	workspace := storage.Workspace{ID: "default", Name: "软件工程课程设计", Description: "共享空间", Revision: 1}
	members := []storage.Member{
		{ID: "zhangsan", Name: "张三", Role: "owner", AvatarColor: "#60a5fa"},
		{ID: "lisi", Name: "李四", Role: "member", AvatarColor: "#34d399"},
	}
	const workspaceJSON = `{"id":"default","name":"软件工程课程设计","description":"共享空间","revision":1}`
	for _, tc := range []struct {
		name    string
		members []storage.Member
		err     error
		code    int
		want    string
	}{
		{
			name:    "有序成员",
			members: members,
			code:    http.StatusOK,
			want: `{"workspace":` + workspaceJSON + `,"members":[
				{"id":"zhangsan","name":"张三","role":"owner","avatarColor":"#60a5fa"},
				{"id":"lisi","name":"李四","role":"member","avatarColor":"#34d399"}
			]}`,
		},
		{
			name: "空成员",
			code: http.StatusOK,
			want: `{"workspace":` + workspaceJSON + `,"members":[]}`,
		},
		{
			name: "默认工作空间缺失",
			err:  fmt.Errorf("查询失败: %w", storage.ErrWorkspaceNotFound),
			code: http.StatusNotFound,
			want: `{"error":{"code":"WORKSPACE_NOT_FOUND","message":"默认工作空间不存在"}}`,
		},
		{
			name: "数据库异常",
			err:  errors.New("sqlite failure: private.db"),
			code: http.StatusInternalServerError,
			want: `{"error":{"code":"INTERNAL_ERROR","message":"查询工作空间失败"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := fakeStore{workspace: workspace, members: tc.members, err: tc.err}
			got := getJSON(t, NewHandler(Deps{Store: store}), "/api/workspace", tc.code)
			var want map[string]any
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("工作空间响应 = %v，期望 %v", got, want)
			}
		})
	}
}
