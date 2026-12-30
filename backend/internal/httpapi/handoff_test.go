package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/xertionqwq/co-do/backend/internal/agent"
	"github.com/xertionqwq/co-do/backend/internal/storage"
	"github.com/xertionqwq/co-do/backend/internal/testserver"
)

func postAgentJSON(t *testing.T, handler http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return doJSONReq(t, handler, http.MethodPost, path, body)
}

func TestAgentHandoffHTTPFullLifecycleAndErrors(t *testing.T) {
	handler, _, _, hub := setupAgentTestHandler(t, agent.Options{})
	var nowSec atomic.Int64
	nowSec.Store(100)
	hub.SetClock(func() time.Time { return time.Unix(nowSec.Load(), 0) })
	hub.SetOfflineTakeoverGrace(3*time.Second, 3*time.Second)

	// 1. 张三创建关联 #general 的会话
	w := postAgentJSON(t, handler, "/api/agent/sessions", map[string]any{
		"title": "M4 移交集成验证", "operator": "zhangsan", "channelId": "general",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("创建会话失败: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Session storage.AgentSessionRecord `json:"session"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	sessID := created.Session.ID

	// 2. 空操作者 / 非法控制字符备注 / 自己申请接管 均准确返回对应错误码
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests", map[string]any{"operator": ""})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("空 operator 应 400，得到 %d %s", w.Code, w.Body.String())
	}
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests", map[string]any{
		"operator": "lisi", "reason": "bad\x00reason",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("含控制字符备注应 400，得到 %d %s", w.Code, w.Body.String())
	}
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests", map[string]any{"operator": "zhangsan"})
	if w.Code != http.StatusConflict {
		t.Fatalf("当前控制者申请接管应 409，得到 %d %s", w.Code, w.Body.String())
	}

	// 3. 李四与王五并发提交申请；李四重复提交返 409；非申请人撤回返 403；不存在的申请返 404
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests", map[string]any{
		"operator": "lisi", "reason": "我来补实验结论",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("李四申请应 201，得到 %d %s", w.Code, w.Body.String())
	}
	var lisiReq struct {
		Session storage.AgentSessionRecord `json:"session"`
		Handoff storage.AgentHandoffRecord `json:"handoff"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &lisiReq)
	if lisiReq.Session.PendingHandoffCount != 1 {
		t.Fatalf("待审计数应为 1，得到 %d", lisiReq.Session.PendingHandoffCount)
	}

	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests", map[string]any{"operator": "lisi"})
	if w.Code != http.StatusConflict {
		t.Fatalf("同人重复申请应 409，得到 %d", w.Code)
	}
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests", map[string]any{
		"operator": "wangwu", "reason": "我也可以接手",
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("王五申请应 201，得到 %d", w.Code)
	}
	var wangwuReq struct {
		Handoff storage.AgentHandoffRecord `json:"handoff"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &wangwuReq)

	// 越权撤回（王五撤回李四申请）与越权审批（李四自己同意）均 403
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests/"+lisiReq.Handoff.ID+"/resolve", map[string]any{
		"operator": "wangwu", "action": "withdraw",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("非申请人撤回应 403，得到 %d", w.Code)
	}
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests/"+lisiReq.Handoff.ID+"/resolve", map[string]any{
		"operator": "lisi", "action": "approve",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("非控制者审批应 403，得到 %d", w.Code)
	}
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests/nonexistent/resolve", map[string]any{
		"operator": "zhangsan", "action": "approve",
	})
	if w.Code != http.StatusNotFound {
		t.Fatalf("不存在申请应 404，得到 %d", w.Code)
	}

	// 4. 张三同意李四申请 -> 空闲立即生效，王五申请自动 superseded，频道收到移交卡
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff-requests/"+lisiReq.Handoff.ID+"/resolve", map[string]any{
		"operator": "zhangsan", "action": "approve",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("同意申请失败: %d %s", w.Code, w.Body.String())
	}
	var approved storage.HandoffMutationResult
	_ = json.Unmarshal(w.Body.Bytes(), &approved)
	if approved.Session.ControllerID != "lisi" || approved.Handoff.Status != "applied" ||
		len(approved.SupersededIDs) != 1 || approved.SupersededIDs[0] != wangwuReq.Handoff.ID ||
		approved.SummaryMsg == nil || approved.SummaryMsg.HandoffCard == nil {
		t.Fatalf("同意响应不符预期: %+v", approved)
	}

	// 5. GET 详情包含 handoffs，且频道消息包含可解析的 handoffCard
	reqDetail := httptest.NewRequest(http.MethodGet, "/api/agent/sessions/"+sessID, nil)
	recDetail := httptest.NewRecorder()
	handler.ServeHTTP(recDetail, reqDetail)
	if recDetail.Code != http.StatusOK {
		t.Fatalf("GET 详情失败: %d", recDetail.Code)
	}
	var detail struct {
		Session  storage.AgentSessionRecord   `json:"session"`
		Handoffs []storage.AgentHandoffRecord `json:"handoffs"`
	}
	_ = json.Unmarshal(recDetail.Body.Bytes(), &detail)
	if detail.Session.ControllerID != "lisi" || len(detail.Handoffs) != 2 || detail.Handoffs[1].Status != "superseded" {
		t.Fatalf("详情移交记录异常: %+v", detail)
	}

	// 6. 管理员强收：王五尝试强收返 403，管理员张三强收成功拿回控制权
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff", map[string]any{
		"operator": "wangwu", "mode": "takeover_owner",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("普通成员管理员强收应 403，得到 %d", w.Code)
	}
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff", map[string]any{
		"operator": "zhangsan", "mode": "takeover_owner",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("管理员强收失败: %d %s", w.Code, w.Body.String())
	}

	// 7. 真实 WebSocket 验证离线宽限期前后表现
	srv := testserver.New(t, handler)
	defer srv.Close()
	dial := func(member string) *websocket.Conn {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		c, _, err := websocket.Dial(ctx, "ws"+srv.URL[4:]+"/api/ws?memberId="+member, &websocket.DialOptions{HTTPClient: srv.Client(),
			HTTPHeader: http.Header{"Origin": []string{"http://127.0.0.1:5173"}},
		})
		if err != nil {
			t.Fatalf("dial %s: %v", member, err)
		}
		t.Cleanup(func() { _ = c.CloseNow() })
		return c
	}

	nowSec.Store(105) // 已过启动保护期
	cZhang := dial("zhangsan")
	_ = dial("lisi")

	// 张三在线时离线直收返 409 CONTROLLER_ONLINE
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff", map[string]any{
		"operator": "lisi", "mode": "takeover_offline",
	})
	if w.Code != http.StatusConflict {
		t.Fatalf("张三在线时离线直收应 409，得到 %d %s", w.Code, w.Body.String())
	}

	// 关闭张三连接并等服务端摘除，但时间未过 3s 宽限期 -> 仍返 409
	_ = cZhang.Close(websocket.StatusNormalClosure, "bye")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := hub.CheckOfflineTakeover("zhangsan", "lisi")
		if !st.ControllerOnline {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff", map[string]any{
		"operator": "lisi", "mode": "takeover_offline",
	})
	if w.Code != http.StatusConflict {
		t.Fatalf("宽限期内离线直收应 409，得到 %d %s", w.Code, w.Body.String())
	}

	// 推进时钟越过 3s 宽限期 -> 离线直收成功
	nowSec.Store(109)
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff", map[string]any{
		"operator": "lisi", "mode": "takeover_offline",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("过宽限期后离线直收应 200，得到 %d %s", w.Code, w.Body.String())
	}
	var taken storage.HandoffMutationResult
	_ = json.Unmarshal(w.Body.Bytes(), &taken)
	if taken.Session.ControllerID != "lisi" || taken.Handoff.Kind != "takeover_offline" {
		t.Fatalf("离线直收结果异常: %+v", taken)
	}

	// 8. 主动移交不能指定给不存在成员（400）或自己（409），指定王五成功（200）
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff", map[string]any{
		"operator": "lisi", "mode": "transfer", "targetMemberId": "ghost",
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法目标应 400，得到 %d", w.Code)
	}
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff", map[string]any{
		"operator": "lisi", "mode": "transfer", "targetMemberId": "lisi",
	})
	if w.Code != http.StatusConflict {
		t.Fatalf("自移交应 409，得到 %d", w.Code)
	}
	w = postAgentJSON(t, handler, "/api/agent/sessions/"+sessID+"/handoff", map[string]any{
		"operator": "lisi", "mode": "transfer", "targetMemberId": "wangwu", "reason": "交给你收尾",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("主动移交王五应 200，得到 %d %s", w.Code, w.Body.String())
	}
}
