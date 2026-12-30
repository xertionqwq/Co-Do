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
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/config"
)

type DeepSeekClient = OpenAICompatClient
type OpenAICompatClient struct {
	provider, reasoning string
	includeUsage        bool
	endpoint            string
	model               string
	key                 string
	http                *http.Client
}

func (OpenAICompatClient) String() string   { return "OpenAICompatClient{[REDACTED]}" }
func (OpenAICompatClient) GoString() string { return "OpenAICompatClient{[REDACTED]}" }

func NewDeepSeekClient(opts DeepSeekOptions) (*DeepSeekClient, error) {
	opts.Provider = "deepseek"
	if strings.TrimSpace(opts.BaseURL) == "" {
		opts.BaseURL = config.DefaultDeepSeekBaseURL
	}
	if strings.TrimSpace(opts.Model) == "" {
		opts.Model = config.DefaultDeepSeekModel
	}
	if opts.ReasoningMode == "" {
		opts.ReasoningMode = "turn_tools"
	}
	return NewOpenAICompatClient(opts)
}

func NewOpenAICompatClient(opts OpenAICompatOptions) (*OpenAICompatClient, error) {
	base, model := strings.TrimSpace(opts.BaseURL), strings.TrimSpace(opts.Model)
	if model == "" || opts.Provider == "" {
		return nil, errors.New("模型档案无效")
	}
	if opts.ReasoningMode == "" {
		opts.ReasoningMode = "none"
	}
	switch opts.ReasoningMode {
	case "none", "turn_tools", "history_all":
	default:
		return nil, errors.New("思考模式无效")
	}
	dial := config.DialProviderContext
	validated, err := config.ValidateProviderBaseURL(base)
	if err != nil {
		// 只有显式开启的本地测试服务器可以绕过正式地址校验。
		u, parseErr := url.Parse(base)
		if !opts.AllowInsecureForTest || parseErr != nil || !net.ParseIP(u.Hostname()).IsLoopback() ||
			u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, err
		}
		validated = base
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	endpoint, err := url.JoinPath(validated, "chat/completions")
	if err != nil {
		return nil, errors.New("模型服务地址无效")
	}

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext:           dial,
			ResponseHeaderTimeout: 30 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		},
	}
	return &OpenAICompatClient{
		provider: opts.Provider, reasoning: opts.ReasoningMode, includeUsage: opts.IncludeUsage,
		endpoint: endpoint, model: model, key: strings.TrimSpace(opts.APIKey), http: client,
	}, nil
}

func (c *OpenAICompatClient) ProviderName() string { return c.provider }
func (c *OpenAICompatClient) ModelName() string    { return c.model }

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

type callKey struct {
	run  string
	step int
	id   string
}

var validWireID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// 先预留整份请求的合法编号，防止新分配的 tc_N 抢占后续原始编号。
func wireIDs(messages []ChatMessage) map[callKey]string {
	used := map[string]bool{}
	var keys []callKey
	for _, m := range messages {
		for _, call := range m.ToolCalls {
			keys = append(keys, callKey{m.RunID, m.Step, call.ID})
			if validWireID.MatchString(call.ID) {
				used[call.ID] = true
			}
		}
	}
	ids := make(map[callKey]string, len(keys))
	claimed := map[string]bool{}
	next := 1
	for _, key := range keys {
		id := key.id
		if !used[id] || claimed[id] {
			for {
				id = "tc_" + strconv.Itoa(next)
				next++
				if !used[id] {
					break
				}
			}
		}
		claimed[id] = true
		ids[key] = id
	}
	return ids
}

func (c *OpenAICompatClient) encodeMessages(req ChatRequest) []wireMessage {
	ids := wireIDs(req.Messages)
	out := make([]wireMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		w := wireMessage{Role: m.Role, Content: m.Content}
		if m.Role == "tool" {
			w.ToolCallID = ids[callKey{m.RunID, m.Step, m.ToolCallID}]
		}
		if m.Role == "assistant" && m.Reasoning != "" && m.Provider == c.provider && m.Model == c.model {
			if c.reasoning == "history_all" || c.reasoning == "turn_tools" && m.RunID == req.RunID && len(m.ToolCalls) > 0 {
				w.Reasoning = &m.Reasoning
			}
		}
		for _, call := range m.ToolCalls {
			f := wireCall{ID: ids[callKey{m.RunID, m.Step, call.ID}], Type: "function"}
			f.Function.Name, f.Function.Arguments = call.Name, call.Arguments
			w.ToolCalls = append(w.ToolCalls, f)
		}
		out = append(out, w)
	}
	return out
}

func (c *OpenAICompatClient) StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (ChatResult, error) {
	if c.key == "" {
		return ChatResult{}, ErrNotConfigured
	}
	payload := map[string]any{"model": c.model, "stream": true, "messages": c.encodeMessages(req)}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, spec := range req.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": spec})
		}
		payload["tools"] = tools
	}
	if c.includeUsage {
		payload["stream_options"] = map[string]bool{"include_usage": true}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return ChatResult{}, providerError("UPSTREAM_ERROR")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return ChatResult{}, providerError("NETWORK_ERROR")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := c.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ChatResult{}, ctx.Err()
		}
		return ChatResult{}, providerError("NETWORK_ERROR")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ChatResult{}, statusError(resp.StatusCode, resp.Body)
	}
	return c.readStream(ctx, resp.Body, onDelta)
}

func statusError(code int, body io.Reader) error {
	switch code {
	case 401:
		return providerError("AUTH_FAILED")
	case 402:
		return providerError("QUOTA_EXHAUSTED")
	case 429:
		var packet struct{ Error struct{ Code, Type string } }
		if json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&packet) == nil && (packet.Error.Code == "insufficient_quota" || packet.Error.Type == "insufficient_quota") {
			return providerError("QUOTA_EXHAUSTED")
		}
		return providerError("RATE_LIMITED")
	default:
		return providerError("UPSTREAM_ERROR")
	}
}

var (
	errStream    = providerError("INVALID_STREAM")
	errCallLimit = providerError("TOOL_CALL_LIMIT")
)

type wireUsage struct {
	Input    int64 `json:"prompt_tokens"`
	Output   int64 `json:"completion_tokens"`
	CacheHit int64 `json:"prompt_cache_hit_tokens"`
	Prompt   struct {
		Cached *int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	Completion struct {
		Reasoning int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (w wireUsage) tokens() Usage {
	cached := w.CacheHit
	if w.Prompt.Cached != nil {
		cached = *w.Prompt.Cached
	}
	return Usage{InputTokens: max(0, w.Input), OutputTokens: max(0, w.Output), CachedTokens: max(0, cached), ReasoningTokens: max(0, w.Completion.Reasoning)}
}

type streamChoice struct {
	Index        int         `json:"index"`
	Delta        wireMessage `json:"delta"`
	FinishReason string      `json:"finish_reason"`
}

type streamState struct {
	size, contentSent, reasoningSent int
	usage                            Usage
	content                          strings.Builder
	reasoning                        strings.Builder
	calls                            [DefaultMaxToolCalls]struct {
		id, name, args strings.Builder
	}
	count  int
	finish string
}

// 即使上游将鉴权信息拆成多帧回显，也在触发回调前中止，不把完整密钥发给围观者。
func (c *OpenAICompatClient) appendPart(dst *strings.Builder, part string) bool {
	if part == "" {
		return true
	}
	start := max(0, dst.Len()-len(c.key)+1)
	dst.WriteString(part)
	return !strings.Contains(dst.String()[start:], c.key)
}

// 未完流始终保留可能与下一片拼成密钥的尾部，且不切开 UTF-8 字符。
func (c *OpenAICompatClient) emitSafe(dst *strings.Builder, sent *int, channel string, done bool, emit func(StreamDelta)) {
	if emit == nil {
		return
	}
	n := dst.Len()
	if !done {
		n -= len(c.key) - 1
	}
	if n <= *sent {
		return
	}
	part := bytePrefix(dst.String()[*sent:], n-*sent)
	if part != "" {
		*sent += len(part)
		emit(StreamDelta{Channel: channel, Delta: part})
	}
}

// 逐个检查解码后的字符串，包括嵌套对象、重复键与转义字符。
func (c *OpenAICompatClient) echoesKey(raw string) bool {
	if strings.Contains(raw, c.key) {
		return true
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	for {
		tok, err := d.Token()
		if err != nil {
			return false
		}
		if value, ok := tok.(string); ok && strings.Contains(value, c.key) {
			return true
		}
	}
}

func (c *OpenAICompatClient) consume(s *streamState, data string, emit func(StreamDelta)) error {
	var packet struct {
		Usage   *wireUsage       `json:"usage"`
		Choices []streamChoice   `json:"choices"`
		Error   *json.RawMessage `json:"error"`
	}
	if !utf8.ValidString(data) || json.Unmarshal([]byte(data), &packet) != nil || packet.Error != nil || packet.Choices == nil {
		return errStream
	}
	if packet.Usage != nil {
		s.usage = packet.Usage.tokens()
	}
	if len(packet.Choices) == 0 {
		return nil
	}
	if len(packet.Choices) != 1 || packet.Choices[0].Index != 0 || s.finish != "" {
		return errStream
	}
	part := packet.Choices[0]
	d := part.Delta
	const maxStepBytes = 2 << 20
	s.size += len(d.Content)
	if d.Reasoning != nil {
		s.size += len(*d.Reasoning)
	}
	for _, fragment := range d.ToolCalls {
		s.size += len(fragment.Function.Arguments)
	}
	if s.size > maxStepBytes {
		return errStream
	}
	if d.Reasoning != nil && !c.appendPart(&s.reasoning, *d.Reasoning) {
		return errStream
	}
	if !c.appendPart(&s.content, d.Content) {
		return errStream
	}
	c.emitSafe(&s.reasoning, &s.reasoningSent, "reasoning", false, emit)
	c.emitSafe(&s.content, &s.contentSent, "content", false, emit)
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
		if call.id.Len()+len(fragment.ID) > maxStepBytes || call.name.Len()+len(fragment.Function.Name) > maxStepBytes {
			return errStream
		}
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
		return providerError("OUTPUT_TRUNCATED")
	case "content_filter":
		return providerError("CONTENT_FILTERED")
	default:
		return errStream
	}
}

// 收到结束标记才交出工具调用；任何断流都只返回空结果。
func (c *OpenAICompatClient) readStream(ctx context.Context, body io.Reader, emit func(StreamDelta)) (ChatResult, error) {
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
		if c.echoesKey(call.args.String()) {
			return ChatResult{}, errStream
		}
		calls = append(calls, ToolCall{ID: call.id.String(), Name: call.name.String(), Arguments: call.args.String()})
	}
	if !validCallIDs(calls) {
		return ChatResult{}, errStream
	}
	c.emitSafe(&state.reasoning, &state.reasoningSent, "reasoning", true, emit)
	c.emitSafe(&state.content, &state.contentSent, "content", true, emit)
	if ctx.Err() != nil {
		return ChatResult{}, ctx.Err()
	}
	return ChatResult{
		Usage: state.usage, Content: state.content.String(), Reasoning: state.reasoning.String(),
		ToolCalls: calls, FinishReason: state.finish,
	}, nil
}
