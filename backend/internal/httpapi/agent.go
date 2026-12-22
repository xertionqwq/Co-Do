package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/agent"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

const maxAgentPromptBodyBytes = 64 * 1024

// AgentService 由 agent.Service 实现，提供会话、运行与取消控制能力。
type AgentService interface {
	ListSessions(ctx context.Context) ([]storage.AgentSessionRecord, error)
	CreateSession(ctx context.Context, in agent.CreateSessionInput) (storage.AgentSessionRecord, error)
	GetSessionDetail(ctx context.Context, sessionID string, afterEventID int64, limit int) (storage.AgentSessionRecord, []storage.AgentRunRecord, []storage.AgentEventRecord, bool, error)
	StartRun(ctx context.Context, in agent.StartRunInput) (storage.AgentRunRecord, storage.AgentEventRecord, error)
	CancelRun(ctx context.Context, runID, operator string) (string, error)
}

func (d Deps) registerAgentRoutes(mux *http.ServeMux) {
	handleAgent := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if d.Agent == nil {
				writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Agent 服务暂不可用")
				return
			}
			if err := fn(w, r); err != nil {
				writeAgentServiceError(w, err)
			}
		})
	}

	handleAgent("GET /api/agent/sessions", d.listAgentSessions)
	handleAgent("POST /api/agent/sessions", d.createAgentSession)
	handleAgent("GET /api/agent/sessions/{id}", d.getAgentSessionDetail)
	handleAgent("POST /api/agent/sessions/{id}/runs", d.startAgentRun)
	handleAgent("POST /api/agent/runs/{runId}/cancel", d.cancelAgentRun)
}

func writeAgentServiceError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.Is(err, agent.ErrInvalidTitle):
		writeError(w, http.StatusBadRequest, "INVALID_TITLE", err.Error())
	case errors.Is(err, agent.ErrInvalidPrompt):
		writeError(w, http.StatusBadRequest, "INVALID_PROMPT", err.Error())
	case errors.Is(err, agent.ErrInvalidOperator):
		writeError(w, http.StatusBadRequest, "INVALID_OPERATOR", "操作者必须是当前工作空间成员且不可为空")
	case errors.Is(err, errInvalidRequest):
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", errInvalidRequest.Error())
	case errors.Is(err, agent.ErrNotSessionController):
		writeError(w, http.StatusForbidden, "NOT_SESSION_CONTROLLER", "仅当前会话控制者可发起或取消任务")
	case errors.Is(err, agent.ErrSessionNotFound):
		writeError(w, http.StatusNotFound, "AGENT_SESSION_NOT_FOUND", "Agent 会话不存在")
	case errors.Is(err, agent.ErrRunNotFound):
		writeError(w, http.StatusNotFound, "AGENT_RUN_NOT_FOUND", "Agent 运行任务不存在")
	case errors.Is(err, agent.ErrChannelNotFound):
		writeError(w, http.StatusNotFound, "CHANNEL_NOT_FOUND", "关联讨论频道不存在")
	case errors.Is(err, agent.ErrRunInProgress):
		writeError(w, http.StatusConflict, "AGENT_RUN_IN_PROGRESS", "当前会话已有任务正在运行")
	case errors.Is(err, agent.ErrNotConfigured):
		writeError(w, http.StatusServiceUnavailable, "AGENT_NOT_CONFIGURED", "当前配置强制使用 DeepSeek，但未配置 DEEPSEEK_API_KEY")
	case errors.Is(err, agent.ErrServiceClosing):
		writeError(w, http.StatusServiceUnavailable, "SERVICE_CLOSING", "服务正在停机，暂不接受新任务")
	case errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "请求体超过大小限制")
	default:
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "Agent 操作失败")
	}
}

func (d Deps) listAgentSessions(w http.ResponseWriter, r *http.Request) error {
	sessions, err := d.Agent.ListSessions(r.Context())
	if err != nil {
		return err
	}
	if sessions == nil {
		sessions = []storage.AgentSessionRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
	return nil
}

func (d Deps) createAgentSession(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Title     string `json:"title"`
		Operator  string `json:"operator"`
		ChannelID string `json:"channelId"`
	}
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	sess, err := d.Agent.CreateSession(r.Context(), agent.CreateSessionInput{
		Title:     in.Title,
		Operator:  strings.TrimSpace(in.Operator),
		ChannelID: strings.TrimSpace(in.ChannelID),
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"session": sess})
	return nil
}

func (d Deps) getAgentSessionDetail(w http.ResponseWriter, r *http.Request) error {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		return agent.ErrSessionNotFound
	}
	var afterEventID int64
	if raw := strings.TrimSpace(r.URL.Query().Get("afterEventId")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return errInvalidRequest
		}
		afterEventID = v
	}
	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return errInvalidRequest
		}
		limit = v
	}

	sess, runs, events, hasMore, err := d.Agent.GetSessionDetail(r.Context(), sessionID, afterEventID, limit)
	if err != nil {
		return err
	}
	if runs == nil {
		runs = []storage.AgentRunRecord{}
	}
	if events == nil {
		events = []storage.AgentEventRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session": sess,
		"runs":    runs,
		"events":  events,
		"hasMore": hasMore,
	})
	return nil
}

func (d Deps) startAgentRun(w http.ResponseWriter, r *http.Request) error {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		return agent.ErrSessionNotFound
	}
	var in struct {
		Operator string `json:"operator"`
		Prompt   string `json:"prompt"`
	}
	if err := readFileJSON(w, r, maxAgentPromptBodyBytes, &in); err != nil {
		return err
	}
	run, event, err := d.Agent.StartRun(r.Context(), agent.StartRunInput{
		SessionID: sessionID,
		Operator:  strings.TrimSpace(in.Operator),
		Prompt:    in.Prompt,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"run":   run,
		"event": event,
	})
	return nil
}

func (d Deps) cancelAgentRun(w http.ResponseWriter, r *http.Request) error {
	runID := strings.TrimSpace(r.PathValue("runId"))
	if runID == "" {
		return agent.ErrRunNotFound
	}
	var in struct {
		Operator string `json:"operator"`
	}
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	status, err := d.Agent.CancelRun(r.Context(), runID, strings.TrimSpace(in.Operator))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runId":  runID,
		"status": status,
	})
	return nil
}
