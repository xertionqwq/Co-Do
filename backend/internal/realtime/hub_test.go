package realtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func testValidator(ctx context.Context, id string) (bool, error) {
	switch id {
	case "zhangsan", "lisi", "wangwu":
		return true, nil
	default:
		return false, nil
	}
}

func dialWS(t *testing.T, serverURL, memberID, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(serverURL, "http") + "/api/ws?memberId=" + memberID
	headers := http.Header{}
	if origin != "" {
		headers.Set("Origin", origin)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
}

func readEvent(t *testing.T, conn *websocket.Conn) Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("conn.Read failed: %v", err)
	}
	var ev Event
	if err := json.Unmarshal(raw, &ev); err != nil {
		t.Fatalf("unmarshal event failed: %v raw=%s", err, raw)
	}
	return ev
}

func readUntilType(t *testing.T, conn *websocket.Conn, wantType string) Event {
	t.Helper()
	for i := 0; i < 12; i++ {
		ev := readEvent(t, conn)
		if ev.Type == wantType {
			return ev
		}
	}
	t.Fatalf("did not receive event type %q", wantType)
	return Event{}
}

func TestHubOriginAndMemberValidation(t *testing.T) {
	hub := NewHub(testValidator, 5173)
	defer hub.Close()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	// 1. 非法 Origin 必须返回 403
	for _, badOrigin := range []string{"", "null", "https://evil.com", "http://127.0.0.1:9999", "http://127.0.0.1:5173/extra"} {
		conn, resp, err := dialWS(t, srv.URL, "zhangsan", badOrigin)
		if err == nil {
			_ = conn.CloseNow()
			t.Fatalf("origin %q should be rejected", badOrigin)
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("origin %q expected 403, got resp=%v err=%v", badOrigin, resp, err)
		}
	}

	// 2. 合法环回 Origin（含 IPv6 [::1]）+ 非法成员必须返回 400
	for _, goodOrigin := range []string{"http://127.0.0.1:5173", "http://localhost:5173", "http://[::1]:5173"} {
		conn, resp, err := dialWS(t, srv.URL, "ghost", goodOrigin)
		if err == nil {
			_ = conn.CloseNow()
			t.Fatalf("invalid member should be rejected")
		}
		if resp == nil || resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("origin %q invalid member expected 400, got resp=%v err=%v", goodOrigin, resp, err)
		}
	}
}

func TestHubPresenceIdentitySwitchAndClose(t *testing.T) {
	hub := NewHub(testValidator, 5173)
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	c1, _, err := dialWS(t, srv.URL, "zhangsan", "http://127.0.0.1:5173")
	if err != nil {
		t.Fatalf("dial c1 failed: %v", err)
	}
	ev := readEvent(t, c1)
	if ev.Type != "connected" {
		t.Fatalf("expected connected first event, got %s", ev.Type)
	}

	// 张三再开第二个连接，引用计数升为 2
	c1b, _, err := dialWS(t, srv.URL, "zhangsan", "http://localhost:5173")
	if err != nil {
		t.Fatalf("dial c1b failed: %v", err)
	}
	_ = readEvent(t, c1b) // connected
	_ = readUntilType(t, c1, "presence.updated")

	// 李四上线
	c2, _, err := dialWS(t, srv.URL, "lisi", "http://[::1]:5173")
	if err != nil {
		t.Fatalf("dial c2 failed: %v", err)
	}
	_ = readEvent(t, c2) // connected
	_ = readUntilType(t, c1, "presence.updated")

	// 关掉张三其中一个连接，张三应仍在线（connections=1）
	_ = c1b.Close(websocket.StatusNormalClosure, "bye")
	_ = readUntilType(t, c1, "presence.updated")
	foundZhangsan := false
	for _, om := range hub.OnlineMembers() {
		if om.MemberID == "zhangsan" && om.Connections == 1 {
			foundZhangsan = true
		}
	}
	if !foundZhangsan {
		t.Fatalf("expected zhangsan still online with 1 connection, got %+v", hub.OnlineMembers())
	}

	// 李四热切换为王五
	ctx := context.Background()
	if err := c2.Write(ctx, websocket.MessageText, []byte(`{"type":"identity.switch","payload":{"memberId":"wangwu"}}`)); err != nil {
		t.Fatalf("switch write failed: %v", err)
	}
	_ = readUntilType(t, c2, "identity.switched")
	_ = readUntilType(t, c1, "presence.updated")

	// 切换至非法身份，收到 error 事件且连接保持不断
	if err := c2.Write(ctx, websocket.MessageText, []byte(`{"type":"identity.switch","payload":{"memberId":"ghost"}}`)); err != nil {
		t.Fatalf("invalid switch write failed: %v", err)
	}
	errEv := readUntilType(t, c2, "error")
	if errEv.Type != "error" {
		t.Fatalf("expected error event, got %+v", errEv)
	}

	// 慢消费者隔离测试：再连一个不读数据的客户端 cSlow，连续广播 90 条消息绝不阻塞且 c1 正常收到
	cSlow, _, err := dialWS(t, srv.URL, "lisi", "http://127.0.0.1:5173")
	if err != nil {
		t.Fatalf("dial cSlow failed: %v", err)
	}
	defer cSlow.CloseNow()

	for i := 0; i < 90; i++ {
		hub.Broadcast("test.burst", map[string]int{"i": i})
	}
	gotBurst := readUntilType(t, c1, "test.burst")
	if gotBurst.Type != "test.burst" {
		t.Fatalf("c1 should still receive broadcasts")
	}

	// Hub.Close 必须在 1 秒内完成关闭且后续新连接返 503
	start := time.Now()
	hub.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("hub.Close took too long: %s", elapsed)
	}
	if len(hub.OnlineMembers()) != 0 {
		t.Fatalf("expected 0 online members after close, got %+v", hub.OnlineMembers())
	}
	_, resp, err := dialWS(t, srv.URL, "zhangsan", "http://127.0.0.1:5173")
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 after hub close, got resp=%v err=%v", resp, err)
	}
	_ = c1.CloseNow()
	_ = c2.CloseNow()
}
