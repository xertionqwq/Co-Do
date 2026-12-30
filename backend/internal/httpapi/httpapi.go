// Package httpapi 提供健康检查、工作空间元数据和共享文件版本接口。
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

// Store 只包含两个只读接口需要的操作。
type Store interface {
	Ping(ctx context.Context) error
	GetDefaultWorkspace(ctx context.Context) (storage.Workspace, []storage.Member, error)
}

type Deps struct {
	Config   config.Config
	Store    Store
	Files    FileService
	Chat     ChatService
	Agent    AgentService
	Hub      RealtimeHub
	ProbeDir func(string) error
}

func NewHandler(deps Deps) http.Handler {
	if deps.ProbeDir == nil {
		deps.ProbeDir = safepath.ProbeDirWritable
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", deps.health)
	mux.HandleFunc("GET /api/workspace", deps.workspace)
	deps.registerFileRoutes(mux)
	deps.registerChatRoutes(mux)
	deps.registerAgentRoutes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		mux.ServeHTTP(w, r)
		// 只记录注册的路由和耗时，避免带出请求参数。
		log.Printf("路由 %q 耗时 %s", r.Pattern, time.Since(start))
	})
}

func (d Deps) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	// 两项独立探测，数据库异常时仍要报告目录状态。
	database, directory := "ok", "ok"
	if err := d.Store.Ping(ctx); err != nil {
		database = "error"
	}
	if err := d.ProbeDir(d.Config.WorkspaceDir); err != nil {
		directory = "error"
	}

	code, status := http.StatusOK, "ok"
	if database == "error" || directory == "error" {
		code, status = http.StatusServiceUnavailable, "degraded"
	}
	agentProvider := d.Config.AgentProvider
	if agentProvider == "" {
		agentProvider = "mock"
	}
	agentModel := d.Config.AgentModel
	if agentModel == "" {
		agentModel = config.DefaultMockModel
	}
	body := map[string]any{
		"status":   status,
		"version":  "0.5.0-m4",
		"database": database,
		"workspaceDir": map[string]string{
			"status": directory,
			"path":   d.Config.WorkspaceRel,
		},
		"deepseekConfigured": d.Config.DeepSeekConfigured,
		"agentProvider":      agentProvider,
		"agentModel":         agentModel,
		"timestamp":          time.Now().UTC().Format(time.RFC3339),
	}
	for _, model := range d.Config.Models {
		if model.IsDefault && model.CredentialRef != "" {
			body["credentialRef"] = model.CredentialRef
			break
		}
	}
	writeJSON(w, code, body)
}

func (d Deps) workspace(w http.ResponseWriter, r *http.Request) {
	workspace, members, err := d.Store.GetDefaultWorkspace(r.Context())
	if errors.Is(err, storage.ErrWorkspaceNotFound) {
		writeError(w, http.StatusNotFound, "WORKSPACE_NOT_FOUND", "默认工作空间不存在")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "查询工作空间失败")
		return
	}
	if members == nil {
		members = []storage.Member{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspace": workspace, "members": members})
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Print("写入 JSON 响应失败")
	}
}
