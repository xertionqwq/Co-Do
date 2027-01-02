package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/agent"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

const maxAgentPromptBodyBytes = 64 * 1024

// AgentService 由 agent.Service 实现，提供会话、运行、取消与控制权移交能力。
type AgentService interface {
	ListModels() ([]agent.AgentModelProfile, string)
	UpdateSessionModel(ctx context.Context, sessionID, operator, modelID string) (storage.UpdateAgentSessionModelResult, error)
	ListSessions(ctx context.Context, scope string) ([]storage.AgentSessionRecord, error)
	RenameSession(context.Context, agent.RenameSessionInput) (storage.SessionChange, error)
	ArchiveSession(context.Context, agent.SessionActionInput) (storage.SessionChange, error)
	RestoreSession(context.Context, agent.SessionActionInput) (storage.SessionChange, error)
	DeleteSession(context.Context, agent.SessionActionInput) (storage.SessionChange, error)
	CreateSession(ctx context.Context, in agent.CreateSessionInput) (storage.AgentSessionRecord, error)
	SessionDetail(context.Context, string, int64, int) (storage.AgentDetail, error)
	ListChangesets(context.Context, string) (storage.ChangesetSnapshot, error)
	ChangesetDiff(context.Context, string, string, string) (agent.ChangesetDiff, error)
	CommitChangeset(context.Context, storage.ReviewInput) (storage.CommitResult, error)
	DiscardChangeset(context.Context, storage.ReviewInput) (storage.DiscardResult, error)
	CompactSession(context.Context, agent.CompactSessionInput) (agent.CompactSessionResult, error)
	StepTimeout() time.Duration
	StartRun(ctx context.Context, in agent.StartRunInput) (storage.AgentRunRecord, storage.AgentEventRecord, error)
	CancelRun(ctx context.Context, runID, operator string) (string, error)
	CreateHandoffRequest(ctx context.Context, in agent.CreateHandoffRequestInput) (storage.AgentSessionRecord, storage.AgentHandoffRecord, error)
	ResolveHandoffRequest(ctx context.Context, in agent.ResolveHandoffRequestInput) (storage.HandoffMutationResult, error)
	DirectHandoff(ctx context.Context, in agent.DirectHandoffInput) (storage.HandoffMutationResult, error)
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

	handleAgent("GET /api/agent/models", d.listAgentModels)
	handleAgent("PATCH /api/agent/sessions/{id}/model", d.updateAgentSessionModel)
	handleAgent("GET /api/agent/sessions", d.listAgentSessions)
	handleAgent("POST /api/agent/sessions", d.createAgentSession)
	handleAgent("GET /api/agent/sessions/{id}", d.getAgentSessionDetail)
	handleAgent("PATCH /api/agent/sessions/{id}", d.renameAgentSession)
	handleAgent("POST /api/agent/sessions/{id}/archive", d.archiveAgentSession)
	handleAgent("POST /api/agent/sessions/{id}/restore", d.restoreAgentSession)
	handleAgent("DELETE /api/agent/sessions/{id}", d.deleteAgentSession)
	handleAgent("GET /api/agent/sessions/{id}/changesets", d.listChangesets)
	handleAgent("GET /api/agent/sessions/{id}/changesets/{changesetId}/diff", d.changesetDiff)
	handleAgent("POST /api/agent/sessions/{id}/changesets/{changesetId}/commit", d.reviewChangeset)
	handleAgent("POST /api/agent/sessions/{id}/changesets/{changesetId}/discard", d.reviewChangeset)
	handleAgent("POST /api/agent/sessions/{id}/compact", d.compactAgentSession)
	handleAgent("POST /api/agent/sessions/{id}/runs", d.startAgentRun)
	handleAgent("POST /api/agent/runs/{runId}/cancel", d.cancelAgentRun)
	handleAgent("POST /api/agent/sessions/{id}/handoff-requests", d.createAgentHandoffRequest)
	handleAgent("POST /api/agent/sessions/{id}/handoff-requests/{requestId}/resolve", d.resolveAgentHandoffRequest)
	handleAgent("POST /api/agent/sessions/{id}/handoff", d.directAgentHandoff)
}

func writeAgentServiceError(w http.ResponseWriter, err error) {
	if writeReviewError(w, err) {
		return
	}
	var tooLarge *http.MaxBytesError
	var provider *agent.ProviderError
	switch {
	case errors.Is(err, agent.ErrInvalidFocus):
		writeError(w, http.StatusBadRequest, "INVALID_FOCUS", agent.ErrInvalidFocus.Error())
	case errors.As(err, &provider):
		provider = provider.Public()
		status := http.StatusBadGateway
		switch provider.Code {
		case "CANCELED":
			status = http.StatusConflict
		case "SERVICE_SHUTDOWN", "AUTH_FAILED", "QUOTA_EXHAUSTED":
			status = http.StatusServiceUnavailable
		case "RATE_LIMITED":
			status = http.StatusTooManyRequests
		case "CONTEXT_TOO_LONG":
			status = http.StatusRequestEntityTooLarge
		case "STEP_TIMEOUT", "STREAM_IDLE_TIMEOUT", "RUN_TIMEOUT":
			status = http.StatusGatewayTimeout
		case "INTERNAL_ERROR":
			status = http.StatusInternalServerError
		}
		writeError(w, status, provider.Code, provider.Message)
	case errors.Is(err, agent.ErrInvalidModel):
		writeError(w, http.StatusBadRequest, "INVALID_MODEL", agent.ErrInvalidModel.Error())
	case errors.Is(err, agent.ErrForbiddenModelChange):
		writeError(w, http.StatusForbidden, "FORBIDDEN_MODEL_CHANGE", agent.ErrForbiddenModelChange.Error())
	case errors.Is(err, agent.ErrSnapshotChanged):
		writeError(w, http.StatusConflict, "AGENT_SESSION_CHANGED", agent.ErrSnapshotChanged.Error())
	case errors.Is(err, agent.ErrInvalidRevision):
		writeError(w, http.StatusBadRequest, "INVALID_REVISION", err.Error())
	case errors.Is(err, agent.ErrForbiddenSessionAction):
		writeError(w, http.StatusForbidden, "FORBIDDEN_SESSION_ACTION", err.Error())
	case errors.Is(err, agent.ErrSessionArchived):
		writeError(w, http.StatusConflict, "AGENT_SESSION_ARCHIVED", err.Error())
	case errors.Is(err, agent.ErrSessionNotArchived):
		writeError(w, http.StatusConflict, "AGENT_SESSION_NOT_ARCHIVED", err.Error())
	case errors.Is(err, agent.ErrPendingChangeset):
		writeError(w, http.StatusConflict, "AGENT_PENDING_CHANGESET", err.Error())
	case errors.Is(err, agent.ErrInvalidTitle):
		writeError(w, http.StatusBadRequest, "INVALID_TITLE", err.Error())
	case errors.Is(err, agent.ErrInvalidPrompt):
		writeError(w, http.StatusBadRequest, "INVALID_PROMPT", err.Error())
	case errors.Is(err, agent.ErrInvalidOperator):
		writeError(w, http.StatusBadRequest, "INVALID_OPERATOR", "操作者必须是当前工作空间成员且不可为空")
	case errors.Is(err, agent.ErrInvalidTargetMember):
		writeError(w, http.StatusBadRequest, "INVALID_TARGET_MEMBER", err.Error())
	case errors.Is(err, agent.ErrInvalidReason):
		writeError(w, http.StatusBadRequest, "INVALID_REASON", err.Error())
	case errors.Is(err, agent.ErrInvalidAction):
		writeError(w, http.StatusBadRequest, "INVALID_ACTION", err.Error())
	case errors.Is(err, agent.ErrInvalidMode):
		writeError(w, http.StatusBadRequest, "INVALID_MODE", err.Error())
	case errors.Is(err, errInvalidRequest), errors.Is(err, storage.ErrInvalidSessionScope):
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", errInvalidRequest.Error())
	case errors.Is(err, agent.ErrNotSessionController):
		writeError(w, http.StatusForbidden, "NOT_SESSION_CONTROLLER", "仅当前会话控制者可执行该操作")
	case errors.Is(err, agent.ErrForbiddenHandoffAction):
		writeError(w, http.StatusForbidden, "FORBIDDEN_HANDOFF_ACTION", err.Error())
	case errors.Is(err, agent.ErrNotWorkspaceOwner):
		writeError(w, http.StatusForbidden, "NOT_WORKSPACE_OWNER", err.Error())
	case errors.Is(err, agent.ErrSessionNotFound):
		writeError(w, http.StatusNotFound, "AGENT_SESSION_NOT_FOUND", "Agent 会话不存在")
	case errors.Is(err, agent.ErrRunNotFound):
		writeError(w, http.StatusNotFound, "AGENT_RUN_NOT_FOUND", "Agent 运行任务不存在")
	case errors.Is(err, agent.ErrHandoffNotFound):
		writeError(w, http.StatusNotFound, "HANDOFF_NOT_FOUND", err.Error())
	case errors.Is(err, agent.ErrChannelNotFound):
		writeError(w, http.StatusNotFound, "CHANNEL_NOT_FOUND", "关联讨论频道不存在")
	case errors.Is(err, agent.ErrRunInProgress):
		writeError(w, http.StatusConflict, "AGENT_RUN_IN_PROGRESS", "当前会话已有任务正在运行")
	case errors.Is(err, agent.ErrAlreadyController):
		writeError(w, http.StatusConflict, "ALREADY_CONTROLLER", err.Error())
	case errors.Is(err, agent.ErrHandoffAlreadyPending):
		writeError(w, http.StatusConflict, "HANDOFF_ALREADY_PENDING", err.Error())
	case errors.Is(err, agent.ErrHandoffAlreadyScheduled):
		writeError(w, http.StatusConflict, "HANDOFF_ALREADY_SCHEDULED", err.Error())
	case errors.Is(err, agent.ErrHandoffNotPending):
		writeError(w, http.StatusConflict, "HANDOFF_NOT_PENDING", err.Error())
	case errors.Is(err, agent.ErrControllerOnline):
		writeError(w, http.StatusConflict, "CONTROLLER_ONLINE", err.Error())
	case errors.Is(err, agent.ErrPresenceWarmingUp):
		writeError(w, http.StatusConflict, "PRESENCE_WARMING_UP", err.Error())
	case errors.Is(err, agent.ErrRequesterOffline):
		writeError(w, http.StatusConflict, "REQUESTER_OFFLINE", err.Error())
	case errors.Is(err, agent.ErrNotConfigured):
		writeError(w, http.StatusServiceUnavailable, "AGENT_NOT_CONFIGURED", agent.ErrNotConfigured.Error())
	case errors.Is(err, agent.ErrServiceUnavailable):
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", err.Error())
	case errors.Is(err, agent.ErrServiceClosing):
		writeError(w, http.StatusServiceUnavailable, "SERVICE_CLOSING", "服务正在停机，暂不接受新任务")
	case errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "请求体超过大小限制")
	default:
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "Agent 操作失败")
	}
}

func (d Deps) listAgentSessions(w http.ResponseWriter, r *http.Request) error {
	q, err := sessionQuery(r, "scope")
	if err != nil {
		return err
	}
	scope := "active"
	if q.Has("scope") {
		scope = q.Get("scope")
		if scope != "active" && scope != "archived" && scope != "all" {
			return errInvalidRequest
		}
	}
	sessions, err := d.Agent.ListSessions(r.Context(), scope)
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

	detail, err := d.Agent.SessionDetail(r.Context(), sessionID, afterEventID, limit)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, detail)
	return nil
}

func (d Deps) compactAgentSession(w http.ResponseWriter, r *http.Request) error {
	var in agent.CompactSessionInput
	if err := readFileJSON(w, r, maxAgentPromptBodyBytes, &in); err != nil {
		return err
	}
	in.SessionID = strings.TrimSpace(r.PathValue("id"))
	if in.SessionID == "" {
		return agent.ErrSessionNotFound
	}
	// 单次延长同步摘要响应的写期限，不改变其他路由的默认超时。
	err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d.Agent.StepTimeout() + 15*time.Second))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	result, err := d.Agent.CompactSession(r.Context(), in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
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

func (d Deps) createAgentHandoffRequest(w http.ResponseWriter, r *http.Request) error {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		return agent.ErrSessionNotFound
	}
	var in struct {
		Operator string `json:"operator"`
		Reason   string `json:"reason"`
	}
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	sess, handoff, err := d.Agent.CreateHandoffRequest(r.Context(), agent.CreateHandoffRequestInput{
		SessionID: sessionID,
		Operator:  strings.TrimSpace(in.Operator),
		Reason:    in.Reason,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"session": sess,
		"handoff": handoff,
	})
	return nil
}

func (d Deps) resolveAgentHandoffRequest(w http.ResponseWriter, r *http.Request) error {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	requestID := strings.TrimSpace(r.PathValue("requestId"))
	if sessionID == "" {
		return agent.ErrSessionNotFound
	}
	if requestID == "" {
		return agent.ErrHandoffNotFound
	}
	var in struct {
		Operator string `json:"operator"`
		Action   string `json:"action"`
	}
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	res, err := d.Agent.ResolveHandoffRequest(r.Context(), agent.ResolveHandoffRequestInput{
		SessionID: sessionID,
		RequestID: requestID,
		Operator:  strings.TrimSpace(in.Operator),
		Action:    strings.TrimSpace(in.Action),
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (d Deps) directAgentHandoff(w http.ResponseWriter, r *http.Request) error {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		return agent.ErrSessionNotFound
	}
	var in struct {
		Operator       string `json:"operator"`
		Mode           string `json:"mode"`
		TargetMemberID string `json:"targetMemberId"`
		Reason         string `json:"reason"`
	}
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	res, err := d.Agent.DirectHandoff(r.Context(), agent.DirectHandoffInput{
		SessionID:      sessionID,
		Operator:       strings.TrimSpace(in.Operator),
		Mode:           strings.TrimSpace(in.Mode),
		TargetMemberID: strings.TrimSpace(in.TargetMemberID),
		Reason:         in.Reason,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (d Deps) listAgentModels(w http.ResponseWriter, r *http.Request) error {
	models, id := d.Agent.ListModels()
	writeJSON(w, http.StatusOK, map[string]any{"models": models, "defaultModelId": id})
	return nil
}

func (d Deps) updateAgentSessionModel(w http.ResponseWriter, r *http.Request) error {
	sessionID := strings.TrimSpace(r.PathValue("id"))
	if sessionID == "" {
		return agent.ErrSessionNotFound
	}
	var in struct {
		Operator string `json:"operator"`
		ModelID  string `json:"modelId"`
	}
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	result, err := d.Agent.UpdateSessionModel(r.Context(), sessionID, strings.TrimSpace(in.Operator), strings.TrimSpace(in.ModelID))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}
