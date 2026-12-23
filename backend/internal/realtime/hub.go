// Package realtime 管理工作空间的实时连接与在线成员。
package realtime

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type OnlineMember struct {
	MemberID    string `json:"memberId"`
	Connections int    `json:"connections"`
}

type Event struct {
	Type      string `json:"type"`
	Seq       int64  `json:"seq"`
	Timestamp string `json:"timestamp"`
	Payload   any    `json:"payload"`
}

type MemberValidator func(ctx context.Context, memberID string) (bool, error)

type OfflineTakeoverState struct {
	HubAvailable      bool
	StartupProtected  bool
	ControllerOnline  bool
	ControllerInGrace bool
	RequesterOnline   bool
}

type Hub struct {
	ctx            context.Context
	cancel         context.CancelFunc
	validateMember MemberValidator
	allowedPorts   []int
	pingInterval   time.Duration
	pingTimeout    time.Duration

	mu            sync.Mutex
	closed        bool
	seq           int64
	clients       map[*client]struct{}
	memberCounts  map[string]int
	connections   sync.WaitGroup
	now           func() time.Time
	startedAt     time.Time
	startupGrace  time.Duration
	offlineGrace  time.Duration
	lastOfflineAt map[string]time.Time
}

type client struct {
	id       string
	memberID string // 注册后由 Hub.mu 保护
	conn     *websocket.Conn
	ctx      context.Context
	cancel   context.CancelFunc
	send     chan []byte
	done     chan struct{}
	once     sync.Once
}

func NewHub(validateMember MemberValidator, allowedPorts ...int) *Hub {
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{
		ctx:            ctx,
		cancel:         cancel,
		validateMember: validateMember,
		allowedPorts:   slices.Clone(allowedPorts),
		pingInterval:   25 * time.Second,
		pingTimeout:    10 * time.Second,
		clients:        make(map[*client]struct{}),
		memberCounts:   make(map[string]int),
		now:            time.Now,
		startedAt:      time.Now(),
		startupGrace:   3 * time.Second,
		offlineGrace:   3 * time.Second,
		lastOfflineAt:  make(map[string]time.Time),
	}
}

func (h *Hub) SetOfflineTakeoverGrace(startupGrace, offlineGrace time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.startupGrace, h.offlineGrace = startupGrace, offlineGrace
}

// SetClock 从新时钟的当前时刻开始计算启动保护期。时钟只读时间，不得阻塞或回调 Hub。
func (h *Hub) SetClock(fn func() time.Time) {
	if fn == nil {
		fn = time.Now
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	start := fn()
	if len(h.lastOfflineAt) > 0 {
		old := h.now()
		for id, at := range h.lastOfflineAt {
			h.lastOfflineAt[id] = start.Add(at.Sub(old))
		}
	}
	h.now, h.startedAt = fn, start
}

// CheckOfflineTakeover 在同一把锁下读取双方状态，不做成员查询。
func (h *Hub) CheckOfflineTakeover(controllerID, requesterID string) OfflineTakeoverState {
	if h == nil {
		return OfflineTakeoverState{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return OfflineTakeoverState{}
	}
	now := h.now()
	online := h.memberCounts[controllerID] > 0
	at, disconnected := h.lastOfflineAt[controllerID]
	return OfflineTakeoverState{
		HubAvailable:      true,
		StartupProtected:  now.Sub(h.startedAt) < h.startupGrace,
		ControllerOnline:  online,
		ControllerInGrace: !online && disconnected && now.Sub(at) < h.offlineGrace,
		RequesterOnline:   h.memberCounts[requesterID] > 0,
	}
}

func (h *Hub) OnlineMembers() []OnlineMember {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.snapshotLocked()
}

func (h *Hub) snapshotLocked() []OnlineMember {
	members := make([]OnlineMember, 0, len(h.memberCounts))
	for _, id := range slices.Sorted(maps.Keys(h.memberCounts)) {
		members = append(members, OnlineMember{MemberID: id, Connections: h.memberCounts[id]})
	}
	return members
}

func (h *Hub) allowOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if len(r.Header.Values("Origin")) != 1 || origin == "" || origin == "null" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if u.User != nil || u.Path != "" || strings.ContainsAny(origin, "?#") {
		return false
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return false
	}
	port := 80
	if u.Scheme == "https" {
		port = 443
	}
	if p := u.Port(); p != "" {
		port, err = strconv.Atoi(p)
		if err != nil || port < 1 || port > 65535 || u.Host != net.JoinHostPort(host, p) {
			return false
		}
	} else if u.Host != host && u.Host != "[::1]" {
		return false
	}
	if slices.Contains(h.allowedPorts, port) {
		return true
	}
	_, p, err := net.SplitHostPort(r.Host)
	if err != nil {
		return false
	}
	requestPort, err := strconv.Atoi(p)
	return err == nil && port == requestPort
}

func (h *Hub) validMember(ctx context.Context, id string) bool {
	if strings.TrimSpace(id) == "" || h.validateMember == nil {
		return false
	}
	ok, err := h.validateMember(ctx, id)
	return err == nil && ok
}

const invalidMember = "操作者不是当前工作空间成员"

func reject(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}

func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	closed := h.closed
	h.mu.Unlock()
	if closed {
		reject(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "实时服务已关闭")
		return
	}
	if !h.allowOrigin(r) {
		reject(w, http.StatusForbidden, "ORIGIN_FORBIDDEN", "仅允许本地环回来源建立实时连接")
		return
	}
	memberID := r.URL.Query().Get("memberId")
	if !h.validMember(r.Context(), memberID) {
		reject(w, http.StatusBadRequest, "INVALID_OPERATOR", invalidMember)
		return
	}

	// 已在升级前严格校验 Origin，包括空值和 IPv6 环回地址。
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(16 << 10)
	connCtx, cancel := context.WithCancel(h.ctx)
	c := &client{
		id:       rand.Text(),
		memberID: memberID,
		conn:     conn,
		ctx:      connCtx,
		cancel:   cancel,
		send:     make(chan []byte, 64),
		done:     make(chan struct{}),
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		c.closeNow()
		return
	}
	h.connections.Add(1)
	h.clients[c] = struct{}{}
	h.incrementLocked(memberID)
	// 注册和首包入队同锁，其他广播无法抢在 connected 之前。
	c.send <- h.encodeLocked("connected", map[string]any{
		"clientId": c.id, "memberId": memberID, "onlineMembers": h.snapshotLocked(),
	})
	slow := h.presenceLocked(c)
	h.mu.Unlock()
	h.closeClients(slow)

	go h.writeLoop(c)
	h.readLoop(c)
}

func (h *Hub) readLoop(c *client) {
	defer h.unregister(c)
	for {
		kind, raw, err := c.conn.Read(c.ctx)
		if err != nil {
			return
		}
		var frame struct {
			Type    string `json:"type"`
			Payload struct {
				MemberID string `json:"memberId"`
			} `json:"payload"`
		}
		if kind != websocket.MessageText || json.Unmarshal(raw, &frame) != nil || frame.Type != "identity.switch" {
			continue
		}
		h.switchIdentity(c, frame.Payload.MemberID)
	}
}

func (h *Hub) switchIdentity(c *client, id string) {
	// 成员查询可能访问数据库，返回后再确认连接仍在线。
	valid := h.validMember(c.ctx, id)
	h.mu.Lock()
	if _, ok := h.clients[c]; !ok {
		h.mu.Unlock()
		return
	}
	changed := valid && id != c.memberID
	if changed {
		h.decrementLocked(c.memberID)
		c.memberID = id
		h.incrementLocked(id)
	}
	var reply []byte
	if valid {
		reply = h.encodeLocked("identity.switched", map[string]string{"memberId": id})
	} else {
		reply = h.encodeLocked("error", map[string]string{"code": "INVALID_OPERATOR", "message": invalidMember})
	}
	var slow []*client
	if !c.enqueue(reply) {
		h.removeLocked(c)
		slow = append(slow, c)
	}
	if changed || len(slow) > 0 {
		slow = append(slow, h.presenceLocked(nil)...)
	}
	h.mu.Unlock()
	h.closeClients(slow)
}

func (h *Hub) writeLoop(c *client) {
	defer h.unregister(c)
	ticker := time.NewTicker(h.pingInterval)
	defer ticker.Stop()
	for {
		var err error
		select {
		case <-c.done:
			return
		case <-c.ctx.Done():
			return
		case raw := <-c.send:
			ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
			err = c.conn.Write(ctx, websocket.MessageText, raw)
			cancel()
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(c.ctx, h.pingTimeout)
			err = c.conn.Ping(ctx)
			cancel()
		}
		if err != nil {
			return
		}
	}
}

func (h *Hub) encodeLocked(eventType string, payload any) []byte {
	h.seq++
	raw, err := json.Marshal(Event{
		Type:      eventType,
		Seq:       h.seq,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Payload:   payload,
	})
	if err != nil {
		return nil
	}
	return raw
}

func (c *client) enqueue(raw []byte) bool {
	select {
	case c.send <- raw:
		return true
	default:
		return false
	}
}

func (h *Hub) Broadcast(eventType string, payload any) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	slow := h.broadcastLocked(eventType, payload, nil)
	if len(slow) > 0 {
		slow = append(slow, h.presenceLocked(nil)...)
	}
	h.mu.Unlock()
	h.closeClients(slow)
}

func (h *Hub) broadcastLocked(eventType string, payload any, except *client) []*client {
	raw := h.encodeLocked(eventType, payload)
	if raw == nil {
		return nil
	}
	var slow []*client
	for c := range h.clients {
		if c != except && !c.enqueue(raw) {
			h.removeLocked(c)
			slow = append(slow, c)
		}
	}
	return slow
}

func (h *Hub) presenceLocked(except *client) []*client {
	var slow []*client
	// 若快照本身也挤满队列，摘除后向所有剩余连接补发最新计数。
	for len(h.clients) > 0 {
		payload := map[string]any{"onlineMembers": h.snapshotLocked()}
		dropped := h.broadcastLocked("presence.updated", payload, except)
		if len(dropped) == 0 {
			break
		}
		slow = append(slow, dropped...)
		except = nil
	}
	return slow
}

func (h *Hub) incrementLocked(id string) {
	h.memberCounts[id]++
	delete(h.lastOfflineAt, id)
}

func (h *Hub) decrementLocked(id string) {
	h.memberCounts[id]--
	if h.memberCounts[id] == 0 {
		delete(h.memberCounts, id)
		h.lastOfflineAt[id] = h.now()
	}
}

func (h *Hub) removeLocked(c *client) {
	delete(h.clients, c)
	h.decrementLocked(c.memberID)
}

func (h *Hub) unregister(c *client) {
	h.mu.Lock()
	if _, ok := h.clients[c]; !ok {
		h.mu.Unlock()
		return
	}
	h.removeLocked(c)
	slow := h.presenceLocked(nil)
	h.mu.Unlock()
	h.closeClients(append(slow, c))
}

func (c *client) closeNow() {
	c.once.Do(func() {
		c.cancel()
		close(c.done) // send 始终保持打开，避免并发发送 panic。
		_ = c.conn.CloseNow()
	})
}

// 只有从 clients 摘除连接的一方负责关闭和销账。
func (h *Hub) closeClients(clients []*client) {
	for _, c := range clients {
		go func() {
			defer h.connections.Done()
			c.closeNow()
		}()
	}
}

func (h *Hub) Close() {
	h.mu.Lock()
	if !h.closed {
		h.closed = true
		clients := slices.Collect(maps.Keys(h.clients))
		clear(h.clients)
		clear(h.memberCounts)
		h.cancel()
		h.mu.Unlock()
		h.closeClients(clients)
	} else {
		h.mu.Unlock()
	}
	// 也等已经摘除、仍在关闭中的慢连接。
	h.connections.Wait()
}
