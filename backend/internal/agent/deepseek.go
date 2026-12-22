package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/config"
)

type DeepSeekClient struct {
	endpoint string
	model    string
	key      string
	http     *http.Client
}

func (DeepSeekClient) String() string   { return "DeepSeekClient{[REDACTED]}" }
func (DeepSeekClient) GoString() string { return "DeepSeekClient{[REDACTED]}" }

func NewDeepSeekClient(opts DeepSeekOptions) (*DeepSeekClient, error) {
	base := strings.TrimSpace(opts.BaseURL)
	if base == "" {
		base = config.DefaultDeepSeekBaseURL
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = config.DefaultDeepSeekModel
	}
	validated, err := config.ValidateDeepSeekBaseURL(base)
	if err != nil {
		// 只有显式开启的本地测试服务器可以绕过正式地址校验。
		u, parseErr := url.Parse(base)
		if !opts.AllowInsecureForTest || parseErr != nil || !net.ParseIP(u.Hostname()).IsLoopback() ||
			u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, err
		}
		validated = base
	}
	endpoint, err := url.JoinPath(validated, "chat/completions")
	if err != nil {
		return nil, errors.New("模型服务地址无效")
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			ResponseHeaderTimeout: 30 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
	}
	return &DeepSeekClient{endpoint: endpoint, model: model, key: strings.TrimSpace(opts.APIKey), http: client}, nil
}

func (*DeepSeekClient) ProviderName() string { return "deepseek" }
func (c *DeepSeekClient) ModelName() string  { return c.model }

// 上游的工具调用多包了一层函数对象。索引仅在流式响应中使用。
type wireCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type wireMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Reasoning  *string    `json:"reasoning_content,omitempty"`
	ToolCalls  []wireCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

func (c *DeepSeekClient) encodeMessages(messages []ChatMessage) []wireMessage {
	out := make([]wireMessage, 0, len(messages))
	thinking := strings.Contains(strings.ToLower(c.model), "reasoner")
	for _, m := range messages {
		w := wireMessage{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID}
		if len(m.ToolCalls) > 0 && (thinking || m.Reasoning != "") {
			w.Reasoning = &m.Reasoning
		}
		for _, call := range m.ToolCalls {
			f := wireCall{ID: call.ID, Type: "function"}
			f.Function.Name, f.Function.Arguments = call.Name, call.Arguments
			w.ToolCalls = append(w.ToolCalls, f)
		}
		out = append(out, w)
	}
	return out
}

func (c *DeepSeekClient) StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResult, error) {
	if c.key == "" {
		return ChatResult{}, ErrNotConfigured
	}
	body, err := json.Marshal(map[string]any{
		"model": c.model, "stream": true, "messages": c.encodeMessages(req.Messages), "tools": toolSchemas,
	})
	if err != nil {
		return ChatResult{}, errors.New("模型请求编码失败")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return ChatResult{}, errors.New("无法创建模型请求")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := c.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ChatResult{}, ctx.Err()
		}
		return ChatResult{}, errors.New("无法连接 DeepSeek 服务")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ChatResult{}, statusError(resp.StatusCode)
	}
	return c.readStream(ctx, resp.Body, onDelta)
}

// 错误只取自本地白名单，不转发请求、响应体或底层网络错误。
func statusError(code int) error {
	switch code {
	case 401:
		return errors.New("DeepSeek 鉴权失败，请检查密钥")
	case 402:
		return errors.New("DeepSeek 账户余额不足")
	case 429:
		return errors.New("DeepSeek 请求频率受限，请稍后重试")
	default:
		if code >= 500 && code < 600 {
			return errors.New("DeepSeek 上游服务异常")
		}
		return errors.New("DeepSeek 请求被拒绝")
	}
}

var (
	errStream    = errors.New("模型响应不完整或格式错误")
	errCallLimit = errors.New("单步工具调用超过 8 次上限")
)

type streamChoice struct {
	Index        int         `json:"index"`
	Delta        wireMessage `json:"delta"`
	FinishReason string      `json:"finish_reason"`
}

type streamState struct {
	content   strings.Builder
	reasoning strings.Builder
	calls     [DefaultMaxToolCalls]struct {
		id, name, args strings.Builder
	}
	count  int
	finish string
}

// 即使上游将鉴权信息拆成多帧回显，也在触发回调前中止，不把完整密钥发给围观者。
func (c *DeepSeekClient) appendPart(dst *strings.Builder, part string) bool {
	if part == "" {
		return true
	}
	start := max(0, dst.Len()-len(c.key)+1)
	dst.WriteString(part)
	return !strings.Contains(dst.String()[start:], c.key)
}

func (c *DeepSeekClient) consume(s *streamState, data string, emit func(StreamDelta)) error {
	var packet struct {
		Choices []streamChoice   `json:"choices"`
		Error   *json.RawMessage `json:"error"`
	}
	if !utf8.ValidString(data) || json.Unmarshal([]byte(data), &packet) != nil || packet.Error != nil || packet.Choices == nil {
		return errStream
	}
	if len(packet.Choices) == 0 {
		return nil
	}
	if len(packet.Choices) != 1 || packet.Choices[0].Index != 0 || s.finish != "" {
		return errStream
	}
	part := packet.Choices[0]
	d := part.Delta
	if d.Reasoning != nil && *d.Reasoning != "" {
		if !c.appendPart(&s.reasoning, *d.Reasoning) {
			return errStream
		}
		if emit != nil {
			emit(StreamDelta{Channel: "reasoning", Delta: *d.Reasoning})
		}
	}
	if d.Content != "" {
		if !c.appendPart(&s.content, d.Content) {
			return errStream
		}
		if emit != nil {
			emit(StreamDelta{Channel: "content", Delta: d.Content})
		}
	}
	for _, fragment := range d.ToolCalls {
		if fragment.Index == nil || *fragment.Index < 0 || (fragment.Type != "" && fragment.Type != "function") {
			return errStream
		}
		i := *fragment.Index
		if i >= DefaultMaxToolCalls {
			return errCallLimit
		}
		s.count = max(s.count, i+1)
		call := &s.calls[i]
		if !c.appendPart(&call.id, fragment.ID) || !c.appendPart(&call.name, fragment.Function.Name) ||
			!c.appendPart(&call.args, fragment.Function.Arguments) {
			return errStream
		}
	}
	s.finish = part.FinishReason
	switch s.finish {
	case "", "stop", "tool_calls":
		return nil
	case "length":
		return errors.New("模型输出达到长度上限，响应已截断")
	case "content_filter":
		return errors.New("模型输出被内容过滤器拦截")
	default:
		return errStream
	}
}

// 收到结束标记才交出工具调用；任何断流都只返回空结果。
func (c *DeepSeekClient) readStream(ctx context.Context, body io.Reader, emit func(StreamDelta)) (ChatResult, error) {
	const maxEvent = 1 << 20
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maxEvent)
	var state streamState
	var pending strings.Builder
	done := false
	for scanner.Scan() {
		if ctx.Err() != nil {
			return ChatResult{}, ctx.Err()
		}
		line := scanner.Text()
		if line == "" && pending.Len() != 0 {
			return ChatResult{}, errStream
		}
		raw, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "[DONE]" {
			done = true
			break
		}
		// 兼容多行数据事件，也接受省略空行的单行数据帧。
		if pending.Len() != 0 {
			pending.WriteByte('\n')
		}
		pending.WriteString(raw)
		if pending.Len() > maxEvent {
			return ChatResult{}, errStream
		}
		if !json.Valid([]byte(pending.String())) {
			continue
		}
		if err := c.consume(&state, pending.String(), emit); err != nil {
			return ChatResult{}, err
		}
		pending.Reset()
	}
	if ctx.Err() != nil {
		return ChatResult{}, ctx.Err()
	}
	if scanner.Err() != nil || !done || pending.Len() != 0 || state.finish == "" ||
		(state.finish == "tool_calls") != (state.count > 0) {
		return ChatResult{}, errStream
	}
	var calls []ToolCall
	for i := 0; i < state.count; i++ {
		call := &state.calls[i]
		calls = append(calls, ToolCall{ID: call.id.String(), Name: call.name.String(), Arguments: call.args.String()})
	}
	if !validCallIDs(calls) {
		return ChatResult{}, errStream
	}
	return ChatResult{
		Content: state.content.String(), Reasoning: state.reasoning.String(),
		ToolCalls: calls, FinishReason: state.finish,
	}, nil
}
