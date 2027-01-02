// Package agent 管理共享会话、流式模型调用和受限的工作空间文件工具。
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

const (
	DefaultWorkspaceID  = "default"
	DefaultMaxSteps     = 12
	DefaultMaxToolCalls = 8

	// 四层正交默认超时：总运行预算 > 单次模型请求硬上限 > 流式空闲看门狗（保活静默默认 2 倍空闲） > 单次工具独立超时。
	DefaultRunTimeout        = 10 * time.Minute
	DefaultStepTimeout       = 3 * time.Minute
	DefaultStreamIdleTimeout = 45 * time.Second
	DefaultToolTimeout       = 10 * time.Second
)

var (
	ErrNotConfigured           = errors.New("目标模型尚未配置可用凭证")
	ErrInvalidModel            = errors.New("模型编号无效")
	ErrForbiddenModelChange    = storage.ErrForbiddenModelChange
	ErrSnapshotChanged         = storage.ErrAgentSnapshotChanged
	ErrServiceClosing          = errors.New("Agent 服务正在关闭")
	ErrInvalidTitle            = errors.New("会话标题须为 1 至 64 个有效字符，且不能含控制字符")
	ErrInvalidPrompt           = errors.New("提示词应为 1 至 4000 个字符")
	ErrInvalidOperator         = storage.ErrInvalidOperator
	ErrChannelNotFound         = storage.ErrChannelNotFound
	ErrInvalidRevision         = storage.ErrInvalidRevision
	ErrForbiddenSessionAction  = storage.ErrForbiddenSessionAction
	ErrSessionArchived         = storage.ErrAgentSessionArchived
	ErrSessionNotArchived      = storage.ErrAgentSessionNotArchived
	ErrPendingChangeset        = storage.ErrAgentPendingChangeset
	ErrSessionNotFound         = storage.ErrAgentSessionNotFound
	ErrRunNotFound             = storage.ErrAgentRunNotFound
	ErrNotSessionController    = storage.ErrNotSessionController
	ErrRunInProgress           = storage.ErrAgentRunInProgress
	ErrInvalidTargetMember     = storage.ErrInvalidTargetMember
	ErrInvalidReason           = storage.ErrInvalidReason
	ErrInvalidAction           = storage.ErrInvalidAction
	ErrInvalidMode             = storage.ErrInvalidMode
	ErrForbiddenHandoffAction  = storage.ErrForbiddenHandoffAction
	ErrNotWorkspaceOwner       = storage.ErrNotWorkspaceOwner
	ErrHandoffNotFound         = storage.ErrHandoffNotFound
	ErrAlreadyController       = storage.ErrAlreadyController
	ErrHandoffAlreadyPending   = storage.ErrHandoffAlreadyPending
	ErrHandoffAlreadyScheduled = storage.ErrHandoffAlreadyScheduled
	ErrHandoffNotPending       = storage.ErrHandoffNotPending
	ErrControllerOnline        = storage.ErrControllerOnline
	ErrPresenceWarmingUp       = storage.ErrPresenceWarmingUp
	ErrRequesterOffline        = storage.ErrRequesterOffline
	ErrServiceUnavailable      = storage.ErrServiceUnavailable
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

// normalizeStreamTimeouts 统一归一化流式空闲超时与保活累计静默上限：
// idle<=0 回退 45s；keepAliveMax<=0 自动按 2*idle 缩放（方便短时单测）；且保证 keepAliveMax >= idle。
func normalizeStreamTimeouts(idle, keepAliveMax time.Duration) (time.Duration, time.Duration) {
	if idle <= 0 {
		idle = DefaultStreamIdleTimeout
	}
	if keepAliveMax <= 0 {
		keepAliveMax = 2 * idle
	}
	return idle, max(idle, keepAliveMax)
}

type Options struct {
	Resolver               ModelResolver
	Runner                 Runner
	MaxSteps               int
	RunTimeout             time.Duration
	StepTimeout            time.Duration
	StreamIdleTimeout      time.Duration
	StreamKeepAliveMax     time.Duration
	ToolTimeout            time.Duration
	MaxConsecutiveToolErrs int
	DeltaFlushInterval     time.Duration
	RequireConfigured      bool
	CheckOfflineTakeover   storage.OfflineTakeoverChecker
}

type DeepSeekOptions = OpenAICompatOptions
type OpenAICompatOptions struct {
	Provider             string
	ReasoningMode        string
	IncludeUsage         bool
	BaseURL              string
	Model                string
	APIKey               string `json:"-"`
	AllowInsecureForTest bool   `json:"-"`
}

func (OpenAICompatOptions) String() string   { return "[REDACTED]" }
func (OpenAICompatOptions) GoString() string { return "[REDACTED]" }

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
	Purpose                               string `json:"-"` // 只供本地客户端区分普通推理与摘要
	StreamIdleTimeout, StreamKeepAliveMax time.Duration
	Tools                                 []ToolSpec
	RunID                                 string
	Messages                              []ChatMessage
}

type ChatMessage struct {
	toolOK                 bool  // 回放时按调用编号配对，只有成功的整写允许折叠正文
	resultID               int64 // 仅用于从最终保留的工具消息提取可见事件，不参与模型编码
	RunID, Provider, Model string
	Step                   int
	Role                   string
	Content                string
	Reasoning              string
	ToolCalls              []ToolCall
	ToolCallID             string
}

// ToolCall 保留参数原文，解析失败时仍能回放审计记录。
type ToolCall = storage.AgentToolCall

type StreamDelta struct {
	Channel string
	Delta   string
}

type ChatResult struct {
	Usage        Usage
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
}

// AgentModelProfile 为可对外暴露的模型公开档案（不含密钥、内部环境变量名或上游地址）。
type AgentModelProfile = config.AgentModelProfile

// ResolvedModel 表示经解析锁定的单次运行模型快照，由外壳在启动事务前生成并贯穿整轮 Run。
type ResolvedModel struct {
	Profile AgentModelProfile
	Client  LLMClient
}

// ModelResolver 管理启动时固化的只读模型目录，负责公开目录查询与按 (provider, model) 解析客户端。
type ModelResolver interface {
	ListModels() ([]AgentModelProfile, string)
	DefaultModel() AgentModelProfile
	Resolve(provider, model string) (ResolvedModel, error)
}

// ToolSpec 描述单个授权工具的动态 Schema，由 ToolGateway 按 Run 返回独立副本。
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// ToolGateway 是按单次 Run 绑定的受控工具能力句柄（Capability）：
// 会话身份、活跃 Run 与撤销信号均由协作外壳闭包固定，取消或终态后立即拒止调用。
type ToolGateway interface {
	Specs() []ToolSpec
	Invoke(ctx context.Context, name, rawArgsJSON string) (string, error)
}

// Runner 是可替换的 Agent 执行引擎接口（默认内置 NativeRunner，未来可无缝扩展外部进程引擎）。
// 实现方不得持有 *Service、*storage.Store、完整 FileManager 或密钥集合。
type Runner interface {
	Run(context.Context, RunSpec, EventSink) RunOutcome
}

// RunSpec 汇总单次运行所需的不可变快照输入，确保运行中切换会话默认模型绝不热影响当前 Run。
type RunSpec struct {
	Sources                                    map[string]storage.RunModel
	WorkspaceID, SessionID, RunID, TriggeredBy string
	Model                                      AgentModelProfile
	Client                                     LLMClient
	History                                    []storage.AgentEventRecord
	MemberNames                                map[string]string
	Tools                                      ToolGateway
	RunTimeout, StepTimeout, ToolTimeout       time.Duration
	StreamIdleTimeout, StreamKeepAliveMax      time.Duration
	MaxSteps, MaxConsecutiveToolErrs           int
}

// Usage 累计单次 Run 内所有已确认模型请求的非负 Token 消耗（Cached/Reasoning 为明细项，不重复计入总量）。
type Usage struct {
	InputTokens, OutputTokens, CachedTokens, ReasoningTokens int64
}

// RunOutcome 是 Runner 同步归还给协作外壳的终态结果，由外壳统一裁决落盘与广播。
type RunOutcome struct {
	Summary   string
	StepCount int
	Usage     Usage
	ErrorCode string
}

// EventSink 是执行引擎向协作外壳上报增量与审计事件的唯一通道：
// 流式字块经短时内存缓冲推给 WS（不落盘），助手步与工具结果则同步先落 SQLite 再广播。
type EventSink interface {
	EmitDelta(ctx context.Context, step int, delta StreamDelta)
	FinishStepDelta(step int, flush bool)
	RecordAssistantStep(ctx context.Context, step int, content, reasoning string, calls []ToolCall) ([]storage.AgentEventRecord, error)
	RecordCompaction(ctx context.Context, content, metaJSON string) (storage.AgentEventRecord, error)
	RecordToolResult(ctx context.Context, step int, call ToolCall, output string, ok bool) (storage.AgentEventRecord, error)
}
