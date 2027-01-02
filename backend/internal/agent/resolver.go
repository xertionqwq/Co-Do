package agent

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

// 建好目录后只读。公开方法只返回档案副本，密钥由对应的客户端私有持有。
type catalog struct {
	profiles     []AgentModelProfile
	defaultModel AgentModelProfile
	clients      map[string]LLMClient
}

// NewModelResolver 在启动时一次构造客户端，运行期间不再读环境或密钥映射。
func NewModelResolver(cfg config.Config, sec config.Secrets) (ModelResolver, error) {
	c := &catalog{profiles: slices.Clone(cfg.Models), clients: map[string]LLMClient{}}
	for i, p := range c.profiles {
		switch p.Protocol {
		case "mock":
			c.clients[p.ID] = NewMockClient()
		case "openai-compat":
			key := sec.APIKeys[p.CredentialRef]
			if cfg.AgentProviderMode == "mock" || cfg.AgentProviderMode == "deepseek" && p.Provider != "deepseek" {
				return nil, errors.New("模型与指定模式不一致")
			}
			if p.Configured && strings.TrimSpace(key) != "" {
				client, err := NewOpenAICompatClient(OpenAICompatOptions{
					Provider: p.Provider, Model: p.Model, BaseURL: sec.BaseURLs[p.ID], APIKey: key,
					IncludeUsage: p.IncludeUsage, ReasoningMode: p.ReasoningMode,
				})
				if err != nil {
					return nil, err
				}
				c.clients[p.ID] = client
			}
		default:
			return nil, errors.New("模型协议无效")
		}
		c.profiles[i].Configured = c.clients[p.ID] != nil
		if p.IsDefault {
			c.defaultModel = c.profiles[i]
		}
	}
	if c.defaultModel.ID == "" {
		return nil, errors.New("缺少默认模型")
	}
	return c, nil
}

func (c *catalog) ListModels() ([]AgentModelProfile, string) {
	return slices.Clone(c.profiles), c.defaultModel.ID
}

func (c *catalog) DefaultModel() AgentModelProfile { return c.defaultModel }
func (c *catalog) Resolve(provider, model string) (ResolvedModel, error) {
	for _, p := range c.profiles {
		if p.Provider == provider && p.Model == model && p.Configured && c.clients[p.ID] != nil {
			return ResolvedModel{p, c.clients[p.ID]}, nil
		}
	}
	// 历史会话可能指向当前模式禁用的模型，绝不借用其他档案的客户端。
	return ResolvedModel{}, ErrNotConfigured
}

func legacyResolver(client LLMClient, requireConfigured bool) ModelResolver {
	if requireConfigured && (client == nil || client.ProviderName() == "mock") {
		// 旧入口曾用 Mock 占位，缺密钥时会话仍应记录目标档案。
		p := AgentModelProfile{ID: "deepseek:" + config.DefaultDeepSeekModel, Provider: "deepseek", Model: config.DefaultDeepSeekModel,
			Label: config.DefaultDeepSeekModel, Protocol: "openai-compat", ReasoningMode: "turn_tools", IncludeUsage: true, CredentialRef: "workspace:deepseek", IsDefault: true}
		return &catalog{profiles: []AgentModelProfile{p}, defaultModel: p}
	}
	return singleModel(client)
}

func singleModel(client LLMClient) *catalog {
	p := AgentModelProfile{Protocol: "openai-compat", ReasoningMode: "none", IsDefault: true}
	if client != nil {
		p.Provider, p.Model, p.Configured = client.ProviderName(), client.ModelName(), true
		if c, ok := client.(*OpenAICompatClient); ok {
			p.IncludeUsage, p.ReasoningMode, p.Configured = c.includeUsage, c.reasoning, c.key != ""
		}
		if p.Provider == "mock" {
			p.Protocol = "mock"
		} else {
			p.CredentialRef = "workspace:" + p.Provider
		}
	}
	p.ID, p.Label = p.Provider+":"+p.Model, p.Model
	return &catalog{profiles: []AgentModelProfile{p}, defaultModel: p, clients: map[string]LLMClient{p.ID: client}}
}

func (s *Service) ListModels() ([]AgentModelProfile, string) { return s.resolver.ListModels() }

// UpdateSessionModel 校验控制者/管理员权限后更新会话默认模型并广播 agent.session.updated。
// 若会话正在运行，仅标记 effectiveOn="next_run" 供下轮生效，绝不热切换活跃 Run 的模型或凭证。
func (s *Service) UpdateSessionModel(ctx context.Context, sessionID, operator, id string) (storage.UpdateAgentSessionModelResult, error) {
	var zero storage.UpdateAgentSessionModelResult
	if s.isClosing() {
		return zero, ErrServiceClosing
	}
	if strings.TrimSpace(operator) == "" {
		return zero, ErrInvalidOperator
	}
	snapshot, err := s.store.GetAgentSession(ctx, DefaultWorkspaceID, sessionID)
	if err != nil {
		return zero, err
	}
	if snapshot.ArchivedAt != "" {
		return zero, ErrSessionArchived
	}
	models, _ := s.ListModels()
	for _, p := range models {
		if p.ID != id {
			continue
		}
		if !p.Configured {
			return zero, ErrNotConfigured
		}
		result, err := s.store.UpdateAgentSessionModel(ctx, storage.UpdateAgentSessionModelInput{
			WorkspaceID: DefaultWorkspaceID, SessionID: sessionID, Operator: operator, Provider: p.Provider, Model: p.Model,
		})
		if err == nil {
			s.broadcast("agent.session.updated", map[string]any{"sessionId": sessionID, "session": result.Session, "effectiveOn": result.EffectiveOn})
		}
		return result, err
	}
	return zero, ErrInvalidModel
}
