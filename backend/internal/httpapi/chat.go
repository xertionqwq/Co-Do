package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/xertionqwq/co-do/backend/internal/chatsvc"
	"github.com/xertionqwq/co-do/backend/internal/realtime"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

// ChatService 由 chatsvc.Service 实现。
type ChatService interface {
	ListChannels(ctx context.Context) ([]storage.ChannelRecord, error)
	CreateChannel(ctx context.Context, in chatsvc.CreateChannelInput) (storage.ChannelRecord, error)
	ListMessages(ctx context.Context, channelID string, afterID *int64, limit int) ([]storage.MessageRecord, bool, error)
	SendMessage(ctx context.Context, in chatsvc.SendMessageInput) (storage.MessageRecord, error)
}

// RealtimeHub 由 realtime.Hub 实现，统一提供在线快照、非阻塞事件广播与 WS 升级。
type RealtimeHub interface {
	OnlineMembers() []realtime.OnlineMember
	Broadcast(eventType string, payload any)
	ServeWS(w http.ResponseWriter, r *http.Request)
}

func (d Deps) registerChatRoutes(mux *http.ServeMux) {
	handleChat := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if d.Chat == nil {
				writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "聊天服务暂不可用")
				return
			}
			if err := fn(w, r); err != nil {
				writeChatServiceError(w, err)
			}
		})
	}

	handleChat("GET /api/channels", d.listChannels)
	handleChat("POST /api/channels", d.createChannel)
	handleChat("GET /api/channels/messages", d.listMessages)
	handleChat("POST /api/channels/messages", d.sendMessage)

	mux.HandleFunc("GET /api/presence", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if d.Hub == nil {
			writeJSON(w, http.StatusOK, map[string]any{"onlineMembers": []realtime.OnlineMember{}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"onlineMembers": d.Hub.OnlineMembers()})
	})

	mux.HandleFunc("GET /api/ws", func(w http.ResponseWriter, r *http.Request) {
		if d.Hub == nil {
			writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "实时服务暂不可用")
			return
		}
		d.Hub.ServeWS(w, r)
	})
}

func writeChatServiceError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, chatsvc.ErrInvalidChannelName):
		writeError(w, http.StatusBadRequest, "INVALID_CHANNEL_NAME", err.Error())
	case errors.Is(err, chatsvc.ErrInvalidMessage):
		writeError(w, http.StatusBadRequest, "INVALID_MESSAGE", err.Error())
	case errors.Is(err, chatsvc.ErrTooManyFileRefs):
		writeError(w, http.StatusBadRequest, "TOO_MANY_FILE_REFS", err.Error())
	case errors.Is(err, chatsvc.ErrInvalidFileRef):
		writeError(w, http.StatusBadRequest, "INVALID_FILE_REF", err.Error())
	case errors.Is(err, chatsvc.ErrInvalidOperator):
		writeError(w, http.StatusBadRequest, "INVALID_OPERATOR", "操作者不是当前工作空间成员")
	case errors.Is(err, errInvalidRequest):
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", errInvalidRequest.Error())
	case errors.Is(err, chatsvc.ErrChannelNotFound):
		writeError(w, http.StatusNotFound, "CHANNEL_NOT_FOUND", "讨论频道不存在")
	case errors.Is(err, chatsvc.ErrReplyNotFound):
		writeError(w, http.StatusNotFound, "REPLY_NOT_FOUND", "被回复的消息不存在或不属于当前频道")
	case errors.Is(err, chatsvc.ErrFileNotFound):
		writeError(w, http.StatusNotFound, "FILE_NOT_FOUND", "被引用的共享文件不存在或已被删除")
	case errors.Is(err, chatsvc.ErrVersionNotFound):
		writeError(w, http.StatusNotFound, "VERSION_NOT_FOUND", "被引用的文件版本不存在")
	case errors.Is(err, chatsvc.ErrChannelAlreadyExists):
		writeError(w, http.StatusConflict, "CHANNEL_ALREADY_EXISTS", "频道名称已存在")
	case errors.Is(err, chatsvc.ErrPathConflict):
		writeError(w, http.StatusConflict, "PATH_CONFLICT", "不能将目录作为文件引用")
	case errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "请求体超过大小限制")
	default:
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "聊天操作失败")
	}
}

func (d Deps) listChannels(w http.ResponseWriter, r *http.Request) error {
	channels, err := d.Chat.ListChannels(r.Context())
	if err != nil {
		return err
	}
	if channels == nil {
		channels = []storage.ChannelRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": channels})
	return nil
}

func (d Deps) createChannel(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Operator    string `json:"operator"`
	}
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	ch, err := d.Chat.CreateChannel(r.Context(), chatsvc.CreateChannelInput{
		Name:        in.Name,
		Description: in.Description,
		Operator:    in.Operator,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"channel": ch})
	return nil
}

func (d Deps) listMessages(w http.ResponseWriter, r *http.Request) error {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return errInvalidRequest
	}
	channelID := q.Get("channelId")
	if channelID == "" {
		return chatsvc.ErrChannelNotFound
	}
	var afterID *int64
	if q.Has("afterId") {
		v, err := strconv.ParseInt(q.Get("afterId"), 10, 64)
		if err != nil || v < 0 {
			return errInvalidRequest
		}
		afterID = &v
	}
	limit := 100
	if q.Has("limit") {
		v, err := strconv.Atoi(q.Get("limit"))
		if err != nil || v <= 0 {
			return errInvalidRequest
		}
		limit = v
	}
	messages, hasMore, err := d.Chat.ListMessages(r.Context(), channelID, afterID, limit)
	if err != nil {
		return err
	}
	if messages == nil {
		messages = []storage.MessageRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"channelId": channelID,
		"messages":  messages,
		"hasMore":   hasMore,
	})
	return nil
}

func (d Deps) sendMessage(w http.ResponseWriter, r *http.Request) error {
	var in chatsvc.SendMessageInput
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	msg, err := d.Chat.SendMessage(r.Context(), in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"message": msg})
	return nil
}

// broadcastFileChanged 在 M1 文件写操作持久化成功后非阻塞推送 file.changed 事件。
func (d Deps) broadcastFileChanged(action, path string, version int, operator string) {
	if d.Hub == nil {
		return
	}
	if operator == "" {
		operator = "zhangsan"
	}
	payload := map[string]any{
		"action":   action,
		"path":     path,
		"operator": operator,
	}
	if version > 0 {
		payload["version"] = version
	}
	d.Hub.Broadcast("file.changed", payload)
}
