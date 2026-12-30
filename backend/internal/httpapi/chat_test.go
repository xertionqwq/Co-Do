package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/xertionqwq/co-do/backend/internal/chatsvc"
	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/objects"
	"github.com/xertionqwq/co-do/backend/internal/realtime"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
	"github.com/xertionqwq/co-do/backend/internal/testserver"
)

func setupFullM2Server(t *testing.T) (*httptest.Server, *realtime.Hub) {
	t.Helper()
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "workspace_data", "default")
	if err := os.MkdirAll(wsDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(filepath.Join(tmp, "data", "codo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	root, err := safepath.OpenWorkspaceRoot(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.EnsureDefaultReadme(root); err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	_ = root.Close()

	objStore, err := objects.New(filepath.Join(tmp, "data", "objects"))
	if err != nil {
		t.Fatal(err)
	}
	fileSvc := filesvc.New(wsDir, store, objStore)
	hub := realtime.NewHub(func(ctx context.Context, memberID string) (bool, error) {
		return store.HasMember(ctx, filesvc.DefaultWorkspaceID, memberID)
	}, 5173)
	chatSvc := chatsvc.New(store, fileSvc, hub)

	h := NewHandler(Deps{
		Config: config.Config{WorkspaceDir: wsDir, WorkspaceRel: "workspace_data/default"},
		Store:  store,
		Files:  fileSvc,
		Chat:   chatSvc,
		Hub:    hub,
	})
	srv := testserver.New(t, h)
	t.Cleanup(func() {
		hub.Close()
		srv.Close()
	})
	return srv, hub
}

func waitEventType(t *testing.T, conn *websocket.Conn, want string) realtime.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for i := 0; i < 15; i++ {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read ws waiting for %s failed: %v", want, err)
		}
		var ev realtime.Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatalf("unmarshal ws failed: %v", err)
		}
		if ev.Type == want {
			return ev
		}
	}
	t.Fatalf("event %q not received", want)
	return realtime.Event{}
}

func TestM2ChatFileRefAndRealtimeBroadcast(t *testing.T) {
	srv, _ := setupFullM2Server(t)

	// 1. 建 WS 连接（李四在线监听）
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/ws?memberId=lisi"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: srv.Client(),
		HTTPHeader: http.Header{"Origin": []string{"http://127.0.0.1:5173"}},
	})
	if err != nil {
		t.Fatalf("dial ws failed: %v", err)
	}
	defer conn.CloseNow()
	_ = waitEventType(t, conn, "connected")

	// 2. 新建频道并验证 WS 广播 channel.created + 重名返 409
	resp, err := srv.Client().Post(srv.URL+"/api/channels", "application/json",
		strings.NewReader(`{"name":"实验答辩","description":"答辩资料同步","operator":"zhangsan"}`))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create channel failed: resp=%v err=%v", resp, err)
	}
	var chResp struct {
		Channel storage.ChannelRecord `json:"channel"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&chResp)
	_ = resp.Body.Close()
	_ = waitEventType(t, conn, "channel.created")

	dupResp, err := srv.Client().Post(srv.URL+"/api/channels", "application/json",
		strings.NewReader(`{"name":" 实验答辩 ","operator":"zhangsan"}`))
	if err != nil || dupResp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate channel expected 409, got resp=%v err=%v", dupResp, err)
	}
	_ = dupResp.Body.Close()

	// 3. 发送带 README.md 文件引用的消息（自动同步纳管并锚定 v1），李四实时收到 message.created
	msgResp, err := srv.Client().Post(srv.URL+"/api/channels/messages", "application/json",
		strings.NewReader(`{"channelId":"general","senderId":"zhangsan","content":"请查看初稿","fileRefs":[{"path":"README.md"}]}`))
	if err != nil || msgResp.StatusCode != http.StatusCreated {
		t.Fatalf("send message failed: resp=%v err=%v", msgResp, err)
	}
	var sent struct {
		Message storage.MessageRecord `json:"message"`
	}
	_ = json.NewDecoder(msgResp.Body).Decode(&sent)
	_ = msgResp.Body.Close()
	if len(sent.Message.FileRefs) != 1 || sent.Message.FileRefs[0].Path != "README.md" || sent.Message.FileRefs[0].Version != 1 {
		t.Fatalf("unexpected anchored fileRefs: %+v", sent.Message.FileRefs)
	}
	_ = waitEventType(t, conn, "message.created")

	// 4. 跨频道回复应被拒 404，越界路径引用应被拒 400
	badReply, _ := srv.Client().Post(srv.URL+"/api/channels/messages", "application/json",
		strings.NewReader(`{"channelId":"`+chResp.Channel.ID+`","senderId":"lisi","content":"cross","replyToId":1}`))
	if badReply.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-channel reply expected 404, got %d", badReply.StatusCode)
	}
	_ = badReply.Body.Close()

	badRef, _ := srv.Client().Post(srv.URL+"/api/channels/messages", "application/json",
		strings.NewReader(`{"channelId":"general","senderId":"lisi","content":"bad","fileRefs":[{"path":"../escape.txt"}]}`))
	if badRef.StatusCode != http.StatusBadRequest {
		t.Fatalf("escape fileRef expected 400, got %d", badRef.StatusCode)
	}
	_ = badRef.Body.Close()

	// 5. M1 编辑保存 README.md 升级为 v2，李四的 WS 必须收到 file.changed 广播
	putReq, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/files/text",
		strings.NewReader(`{"path":"README.md","content":"# V2 更新","expectedVersion":1,"operator":"zhangsan"}`))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := srv.Client().Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT file failed: resp=%v err=%v", putResp, err)
	}
	_ = putResp.Body.Close()

	fcEv := waitEventType(t, conn, "file.changed")
	rawPayload, _ := json.Marshal(fcEv.Payload)
	if !strings.Contains(string(rawPayload), `"README.md"`) || !strings.Contains(string(rawPayload), `"updated"`) {
		t.Fatalf("unexpected file.changed payload: %s", rawPayload)
	}
}
