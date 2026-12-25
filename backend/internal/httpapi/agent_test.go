package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/agent"
	"github.com/xertionqwq/co-do/backend/internal/chatsvc"
	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/objects"
	"github.com/xertionqwq/co-do/backend/internal/realtime"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func setupAgentTestHandler(t *testing.T, opts agent.Options) (http.Handler, *agent.Service, *storage.Store, *realtime.Hub) {
	t.Helper()
	root := t.TempDir()
	wsRel := "workspace_data/default"
	wsDir := filepath.Join(root, "workspace_data", "default")
	wsRoot, err := safepath.InitWorkspaceRoot(root, wsRel)
	if err != nil {
		t.Fatalf("InitWorkspaceRoot: %v", err)
	}
	if err := storage.EnsureDefaultReadme(wsRoot); err != nil {
		t.Fatalf("EnsureDefaultReadme: %v", err)
	}
	_ = wsRoot.Close()

	store, err := storage.Open(filepath.Join(root, "data", "codo.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	objStore, err := objects.New(filepath.Join(root, "data", "objects"))
	if err != nil {
		t.Fatalf("objects.New: %v", err)
	}
	fileSvc := filesvc.New(wsDir, store, objStore)
	hub := realtime.NewHub(func(ctx context.Context, memberID string) (bool, error) {
		return store.HasMember(ctx, filesvc.DefaultWorkspaceID, memberID)
	}, 5173, 8080)
	chatSvc := chatsvc.New(store, fileSvc, hub)
	agentSvc := agent.NewService(store, fileSvc, hub, agent.NewMockClient(), opts)

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = agentSvc.Close(ctx)
		hub.Close()
		_ = store.Close()
	})

	cfg := config.Config{
		RepoRoot:          root,
		Port:              8080,
		DBPath:            filepath.Join(root, "data", "codo.db"),
		ObjectsDir:        filepath.Join(root, "data", "objects"),
		WorkspaceDir:      wsDir,
		WorkspaceRel:      wsRel,
		AgentProviderMode: "mock",
		AgentProvider:     "mock",
		AgentModel:        config.DefaultMockModel,
	}
	handler := NewHandler(Deps{
		Config: cfg,
		Store:  store,
		Files:  fileSvc,
		Chat:   chatSvc,
		Agent:  agentSvc,
		Hub:    hub,
	})
	return handler, agentSvc, store, hub
}

func doJSONReq(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestAgentHTTPFlowAndGuards(t *testing.T) {
	handler, _, _, _ := setupAgentTestHandler(t, agent.Options{})

	// 1. 拒绝空 operator 创建会话（绝不默认张三）
	rec := doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions", map[string]any{
		"title":     "未授权会话",
		"channelId": "general",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("空 operator 创建会话期望 400，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 2. 张三正常创建会话关联 #小组讨论
	rec = doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions", map[string]any{
		"title":     "实验报告整理",
		"operator":  "zhangsan",
		"channelId": "general",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("创建会话期望 201，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		Session storage.AgentSessionRecord `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}
	sessID := createResp.Session.ID
	if sessID == "" || createResp.Session.ControllerID != "zhangsan" || createResp.Session.CreatorID != "zhangsan" {
		t.Fatalf("会话记录不符合预期: %+v", createResp.Session)
	}

	// 3. 李四非控制者尝试发起 Run 必须返回 403
	rec = doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions/"+sessID+"/runs", map[string]any{
		"operator": "lisi",
		"prompt":   "越权启动",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非控制者启动期望 403，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 4. 张三启动生成笔记任务（Mock 引擎将读 README 并生成 docs/agent-note.md 草稿）
	rec = doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions/"+sessID+"/runs", map[string]any{
		"operator": "zhangsan",
		"prompt":   "请阅读 README.md 并生成 docs/agent-note.md 笔记",
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("启动 Run 期望 202，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 轮询等待 Run 完成
	deadline := time.Now().Add(8 * time.Second)
	var detail struct {
		Session storage.AgentSessionRecord `json:"session"`
		Runs    []storage.AgentRunRecord   `json:"runs"`
		Events  []storage.AgentEventRecord `json:"events"`
		HasMore bool                       `json:"hasMore"`
	}
	for time.Now().Before(deadline) {
		r := doJSONReq(t, handler, http.MethodGet, "/api/agent/sessions/"+sessID, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("查询会话详情失败: %d %s", r.Code, r.Body.String())
		}
		if err := json.Unmarshal(r.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		if len(detail.Runs) > 0 && detail.Runs[0].Status != "running" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(detail.Runs) != 1 || detail.Runs[0].Status != "completed" || detail.Session.Status != "idle" {
		t.Fatalf("Run 未在预期内正常完成: session=%+v runs=%+v", detail.Session, detail.Runs)
	}
	if detail.Session.PendingChangeCount != 1 || detail.Session.PendingChangesetID == "" {
		t.Fatalf("笔记应进入待审草稿: %+v", detail.Session)
	}
	if len(detail.Events) < 3 {
		t.Fatalf("期望产生用户消息+工具调用+助手回复轨迹，实际 %d 条", len(detail.Events))
	}

	// 5. 验证 afterEventId 增量查询
	lastID := detail.Events[len(detail.Events)-1].ID
	incRec := doJSONReq(t, handler, http.MethodGet, "/api/agent/sessions/"+sessID+"?afterEventId="+strconv.FormatInt(lastID, 10), nil)
	if incRec.Code != http.StatusOK {
		t.Fatalf("增量查询失败: %d", incRec.Code)
	}
	var incDetail struct {
		Pending *storage.AgentChangesetSummary `json:"pendingChangeset"`
		Events []storage.AgentEventRecord `json:"events"`
	}
	if err := json.Unmarshal(incRec.Body.Bytes(), &incDetail); err != nil {
		t.Fatal(err)
	}
	if incDetail.Pending == nil || incDetail.Pending.ID != detail.Session.PendingChangesetID {
		t.Fatal("事件游标不应截断待审快照")
	}
	if len(incDetail.Events) != 0 {
		t.Fatalf("afterEventId 等于最大 ID 时应返回空，实际 %d", len(incDetail.Events))
	}

	// 6. 验证群聊 #小组讨论 仅收到唯一 1 条带 agentCard 的摘要消息
	chatRec := doJSONReq(t, handler, http.MethodGet, "/api/channels/messages?channelId=general", nil)
	if chatRec.Code != http.StatusOK {
		t.Fatalf("读取频道消息失败: %d", chatRec.Code)
	}
	var chatResp struct {
		Messages []storage.MessageRecord `json:"messages"`
	}
	if err := json.Unmarshal(chatRec.Body.Bytes(), &chatResp); err != nil {
		t.Fatal(err)
	}
	cardCount := 0
	for _, m := range chatResp.Messages {
		if m.AgentCard != nil && m.AgentCard.RunID == detail.Runs[0].ID {
			cardCount++
		}
	}
	if cardCount != 1 {
		t.Fatalf("关联频道期望恰好 1 条 Agent 摘要卡，实际 %d", cardCount)
	}

	// 7. 验证慢速运行并发冲突 409 与中途取消 200
	slowRec := doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions/"+sessID+"/runs", map[string]any{
		"operator": "zhangsan",
		"prompt":   "慢速测试",
	})
	if slowRec.Code != http.StatusAccepted {
		t.Fatalf("启动慢速测试期望 202，实际 %d: %s", slowRec.Code, slowRec.Body.String())
	}
	var slowResp struct {
		Run storage.AgentRunRecord `json:"run"`
	}
	_ = json.Unmarshal(slowRec.Body.Bytes(), &slowResp)

	dupRec := doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions/"+sessID+"/runs", map[string]any{
		"operator": "zhangsan",
		"prompt":   "重复并发请求",
	})
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("运行期间重复启动期望 409，实际 %d: %s", dupRec.Code, dupRec.Body.String())
	}

	// 非控制者取消应返回 403
	forbidCancel := doJSONReq(t, handler, http.MethodPost, "/api/agent/runs/"+slowResp.Run.ID+"/cancel", map[string]any{
		"operator": "lisi",
	})
	if forbidCancel.Code != http.StatusForbidden {
		t.Fatalf("非控制者取消期望 403，实际 %d", forbidCancel.Code)
	}

	// 控制者取消应返回 200 并最终落地 canceled
	cancelRec := doJSONReq(t, handler, http.MethodPost, "/api/agent/runs/"+slowResp.Run.ID+"/cancel", map[string]any{
		"operator": "zhangsan",
	})
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("控制者取消期望 200，实际 %d: %s", cancelRec.Code, cancelRec.Body.String())
	}
	cancelDeadline := time.Now().Add(5 * time.Second)
	var finalStatus string
	for time.Now().Before(cancelDeadline) {
		r := doJSONReq(t, handler, http.MethodGet, "/api/agent/sessions/"+sessID, nil)
		_ = json.Unmarshal(r.Body.Bytes(), &detail)
		for _, run := range detail.Runs {
			if run.ID == slowResp.Run.ID {
				finalStatus = run.Status
			}
		}
		if finalStatus != "" && finalStatus != "running" {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if finalStatus != "canceled" {
		t.Fatalf("取消后终态期望 canceled，实际 %q", finalStatus)
	}
}

func TestAgentRequireConfiguredReturns503WithoutCreatingRun(t *testing.T) {
	handler, _, _, _ := setupAgentTestHandler(t, agent.Options{RequireConfigured: true})

	rec := doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions", map[string]any{
		"title":    "缺 Key 测试",
		"operator": "zhangsan",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("创建会话失败: %d %s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		Session storage.AgentSessionRecord `json:"session"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createResp)

	runRec := doJSONReq(t, handler, http.MethodPost, "/api/agent/sessions/"+createResp.Session.ID+"/runs", map[string]any{
		"operator": "zhangsan",
		"prompt":   "你好",
	})
	if runRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("强制 deepseek 缺 Key 期望 503，实际 %d: %s", runRec.Code, runRec.Body.String())
	}

	detailRec := doJSONReq(t, handler, http.MethodGet, "/api/agent/sessions/"+createResp.Session.ID, nil)
	var detail struct {
		Runs []storage.AgentRunRecord `json:"runs"`
	}
	_ = json.Unmarshal(detailRec.Body.Bytes(), &detail)
	if len(detail.Runs) != 0 {
		t.Fatalf("503 拒绝时不得创建 Run，实际创建了 %d 条", len(detail.Runs))
	}
}
