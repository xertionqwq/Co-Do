// Package agent 管理共享会话、流式模型调用和受限的工作空间文件工具。
package agent

import (
	"context"
	"errors"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

const (
	DefaultWorkspaceID  = "default"
	DefaultMaxSteps     = 8
	DefaultMaxToolCalls = 8
)

var (
	ErrNotConfigured          = errors.New("尚未配置 DeepSeek API 密钥")
	ErrServiceClosing         = errors.New("Agent 服务正在关闭")
	ErrInvalidTitle           = errors.New("会话标题不能超过 64 个字符")
	ErrInvalidPrompt          = errors.New("提示词应为 1 至 4000 个字符")
	ErrInvalidOperator        = storage.ErrInvalidOperator
	ErrChannelNotFound        = storage.ErrChannelNotFound
	ErrSessionNotFound        = storage.ErrAgentSessionNotFound
	ErrRunNotFound            = storage.ErrAgentRunNotFound
	ErrNotSessionController   = storage.ErrNotSessionController
	ErrRunInProgress          = storage.ErrAgentRunInProgress
	ErrInvalidTargetMember    = storage.ErrInvalidTargetMember
	ErrInvalidReason          = storage.ErrInvalidReason
	ErrInvalidAction          = storage.ErrInvalidAction
	ErrInvalidMode            = storage.ErrInvalidMode
	ErrForbiddenHandoffAction = storage.ErrForbiddenHandoffAction
	ErrNotWorkspaceOwner      = storage.ErrNotWorkspaceOwner
	ErrHandoffNotFound        = storage.ErrHandoffNotFound
	ErrAlreadyController      = storage.ErrAlreadyController
	ErrHandoffAlreadyPending  = storage.ErrHandoffAlreadyPending
	ErrHandoffAlreadyScheduled = storage.ErrHandoffAlreadyScheduled
	ErrHandoffNotPending      = storage.ErrHandoffNotPending
	ErrControllerOnline       = storage.ErrControllerOnline
	ErrPresenceWarmingUp      = storage.ErrPresenceWarmingUp
	ErrRequesterOffline       = storage.ErrRequesterOffline
	ErrServiceUnavailable     = storage.ErrServiceUnavailable
)

// LLMClient 在返回前完成全部增量回调，最终结果包含完整文本和工具调用。
type LLMClient interface {
	ProviderName() string
	ModelName() string
	StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResult, error)
}

type Broadcaster interface {
	Broadcast(eventType string, payload any)
}

type FileManager interface {
	ListAgentTree(ctx context.Context) (filesvc.TreeResult, error)
	GetContent(ctx context.Context, relPath string, version int) (filesvc.FileDetail, error)
	InspectForAgent(ctx context.Context, name string) (storage.FileRecord, error)
	PutAgentText(name, body string) (string, string, error)
	AgentSnapshot(digest string, size int64) ([]byte, error)
	CheckAgentBase(name, digest string, size int64) error
	ApplyAgentBatch(ctx context.Context, in storage.ReviewInput) (storage.CommitResult, error)
}

type Options struct {
	MaxSteps               int
	RunTimeout             time.Duration
	StepTimeout            time.Duration
	ToolTimeout            time.Duration
	MaxConsecutiveToolErrs int
	DeltaFlushInterval     time.Duration
	RequireConfigured      bool
	CheckOfflineTakeover   storage.OfflineTakeoverChecker
}

type DeepSeekOptions struct {
	BaseURL              string
	Model                string
	APIKey               string `json:"-"`
	AllowInsecureForTest bool
}

func (DeepSeekOptions) String() string   { return "[REDACTED]" }
func (DeepSeekOptions) GoString() string { return "[REDACTED]" }

type CreateSessionInput struct {
	Title     string `json:"title"`
	Operator  string `json:"operator"`
	ChannelID string `json:"channelId"`
}

type StartRunInput struct {
	SessionID string `json:"sessionId"`
	Operator  string `json:"operator"`
	Prompt    string `json:"prompt"`
}

type CreateHandoffRequestInput struct {
	SessionID string `json:"sessionId"`
	Operator  string `json:"operator"`
	Reason    string `json:"reason"`
}

type ResolveHandoffRequestInput struct {
	SessionID string `json:"sessionId"`
	RequestID string `json:"requestId"`
	Operator  string `json:"operator"`
	Action    string `json:"action"`
}

type DirectHandoffInput struct {
	SessionID      string `json:"sessionId"`
	Operator       string `json:"operator"`
	Mode           string `json:"mode"`
	TargetMemberID string `json:"targetMemberId"`
	Reason         string `json:"reason"`
}

type ChatRequest struct {
	RunID    string
	Messages []ChatMessage
}

type ChatMessage struct {
	Role       string
	Content    string
	Reasoning  string
	ToolCalls  []ToolCall
	ToolCallID string
}

// ToolCall 保留参数原文，解析失败时仍能回放审计记录。
type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

type StreamDelta struct {
	Channel string
	Delta   string
}

type ChatResult struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
}
