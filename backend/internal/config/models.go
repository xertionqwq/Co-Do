package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// AgentModelProfile 只承载可公开的能力与凭证别名。
type AgentModelProfile struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Label         string `json:"label"`
	Protocol      string `json:"protocol"`
	ReasoningMode string `json:"reasoningMode"`
	IncludeUsage  bool   `json:"includeUsage"`
	ContextWindow int    `json:"contextWindow,omitempty"`
	CredentialRef string `json:"credentialRef"`
	Configured    bool   `json:"configured"`
	IsDefault     bool   `json:"isDefault"`
}

func mockProfile() AgentModelProfile {
	return AgentModelProfile{ID: "mock:" + DefaultMockModel, Provider: "mock", Model: DefaultMockModel, Label: "演示 Mock", Protocol: "mock", ReasoningMode: "none", Configured: true, IsDefault: true}
}

type modelInput struct {
	id, provider, model, label, protocol, reasoning, ref, base, env string
	usage                                                           *bool
	window                                                          int
	preferred                                                       bool
}

var (
	errModels    = errors.New("模型配置无效，请检查字段、模型编号、凭证引用与默认项")
	keyName      = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*_API_KEY$`)
	providerName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

// 逐个读字段，避免标准反序列化静默接受重复键或大小写变体。
func (m *modelInput) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return errModels
	}
	fields := map[string]any{"id": &m.id, "provider": &m.provider, "model": &m.model, "label": &m.label, "protocol": &m.protocol,
		"reasoningMode": &m.reasoning, "includeUsage": &m.usage, "contextWindow": &m.window, "credentialRef": &m.ref,
		"baseURL": &m.base, "apiKeyEnv": &m.env, "isDefault": &m.preferred}
	for d.More() {
		tok, err := d.Token()
		k, ok := tok.(string)
		var v json.RawMessage
		if err != nil || !ok || fields[k] == nil || d.Decode(&v) != nil || string(v) == "null" || json.Unmarshal(v, fields[k]) != nil {
			return errModels
		}
		delete(fields, k)
	}
	return nil
}

// loadModels 将配置输入拆分为公开 AgentModelProfile 目录与内部 Secrets 映射，并按模式优先级选出默认模型。
func loadModels(cfg Config, get func(string, string) string, model, key string) (Config, Secrets, error) {
	sec := Secrets{APIKeys: map[string]string{}, BaseURLs: map[string]string{}}
	mode := cfg.AgentProviderMode
	inputs := []modelInput{}
	if mode == "deepseek" || mode == "auto" && key != "" {
		inputs = append(inputs, modelInput{provider: "deepseek", model: model, base: cfg.DeepSeekBaseURL, env: "DEEPSEEK_API_KEY", reasoning: "turn_tools"})
		sec.DeepSeekAPIKey = key
	}
	if mode == "auto" {
		if name := strings.TrimSpace(get("OPENAI_MODEL", "")); name != "" {
			base := strings.TrimSpace(get("OPENAI_BASE_URL", ""))
			if base == "" {
				base = "https://api.openai.com/v1"
			}
			inputs = append(inputs, modelInput{provider: "openai", model: name, base: base, env: "OPENAI_API_KEY"})
		}
		if raw := strings.TrimSpace(get("CODO_AGENT_MODELS_JSON", "")); raw != "" {
			var custom []modelInput
			if !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &custom) != nil || custom == nil {
				return Config{}, Secrets{}, errModels
			}
			inputs = append(inputs, custom...)
		}
	}
	seen := map[string]bool{}
	refs := map[string]string{}
	selected, preferred := -1, -1
	for i, m := range inputs {
		id := m.provider + ":" + m.model
		if !providerName.MatchString(m.provider) || m.provider == "mock" || m.model == "" || m.model != strings.TrimSpace(m.model) ||
			seen[id] || m.id != "" && m.id != id || m.window < 0 || !keyName.MatchString(m.env) ||
			m.protocol != "" && m.protocol != "openai-compat" {
			return Config{}, Secrets{}, errModels
		}
		seen[id] = true
		if m.reasoning == "" {
			m.reasoning = "none"
		}
		switch m.reasoning {
		case "none", "turn_tools", "history_all":
		default:
			return Config{}, Secrets{}, errModels
		}
		if m.label == "" {
			m.label = m.model
		}
		if m.ref == "" {
			m.ref = "workspace:" + m.provider
		}
		if strings.TrimSpace(m.ref) != m.ref {
			return Config{}, Secrets{}, errModels
		}
		if prev, ok := refs[m.ref]; ok && prev != m.env {
			return Config{}, Secrets{}, errModels
		}
		refs[m.ref] = m.env
		base, err := ValidateProviderBaseURL(m.base)
		if err != nil {
			return Config{}, Secrets{}, err
		}
		sec.BaseURLs[id] = base
		secret, known := sec.APIKeys[m.ref]
		if !known {
			secret = strings.TrimSpace(get(m.env, ""))
			sec.APIKeys[m.ref] = secret
		}
		cfg.Models = append(cfg.Models, AgentModelProfile{
			ID: id, Provider: m.provider, Model: m.model, Label: m.label, Protocol: "openai-compat",
			ReasoningMode: m.reasoning, IncludeUsage: m.usage == nil || *m.usage,
			ContextWindow: m.window, CredentialRef: m.ref, Configured: secret != "",
		})
		if m.preferred {
			if preferred >= 0 {
				return Config{}, Secrets{}, errModels
			}
			preferred = i
		}
		if selected < 0 && (secret != "" || mode == "deepseek") {
			selected = i
		}
	}
	// 显式可用默认项优先，其次按 DeepSeek、OpenAI、数组顺序选择。
	if preferred >= 0 && cfg.Models[preferred].Configured {
		selected = preferred
	}
	// auto 保留旧会话的演示档案，真实模型调用失败时不会改用它。
	if mode == "auto" || mode == "mock" {
		mock := mockProfile()
		mock.IsDefault = selected < 0
		if mock.IsDefault {
			selected = len(cfg.Models)
		}
		cfg.Models = append(cfg.Models, mock)
	}
	// 公开别名、标签等字段也可能被误填成密钥或内部配置。
	for _, p := range cfg.Models {
		base := sec.BaseURLs[p.ID]
		for _, value := range []string{p.ID, p.Label, p.CredentialRef} {
			for ref, env := range refs {
				secret := sec.APIKeys[ref]
				hasSecret := secret != "" && (value == secret || len(secret) >= 8 && strings.Contains(value, secret))
				if strings.Contains(value, env) || hasSecret {
					return Config{}, Secrets{}, errModels
				}
			}
			if base != "" && strings.Contains(value, base) {
				return Config{}, Secrets{}, errModels
			}
		}
	}
	cfg.Models[selected].IsDefault = true
	cfg.AgentProvider, cfg.AgentModel = cfg.Models[selected].Provider, cfg.Models[selected].Model
	return cfg, sec, nil
}

// 除标准私网/环回/链路本地外，同步屏蔽运营商级 NAT 共享地址段（RFC 6598）防止内网 SSRF。
var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.Zone() == "" && ip.IsGlobalUnicast() && !ip.IsPrivate() && !sharedSpace.Contains(ip)
}

// DialProviderContext 仅拨已检查的数字地址，TLS 仍由 Transport 对原域名验证。
func DialProviderContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errModels
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, errors.New("模型域名解析失败")
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return nil, errors.New("禁止连接非公网地址")
		}
	}
	dialer := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	for _, ip := range ips {
		conn, e := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if e == nil {
			return conn, nil
		}
	}
	return nil, errors.New("模型连接失败")
}
