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
	"sync"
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
			ResponseHeaderTimeout: 0,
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

// 编码和估算共享同一条思考回放规则，切换模型后不沿用旧思考。
func sendsReasoning(m ChatMessage, runID, provider, model, mode string) bool {
	return m.Role == "assistant" && m.Reasoning != "" && m.Provider == provider && m.Model == model &&
		(mode == "history_all" || mode == "turn_tools" && m.RunID == runID && len(m.ToolCalls) > 0)
}

func wireTools(specs []ToolSpec) []map[string]any {
	tools := make([]map[string]any, 0, len(specs))
	for _, spec := range specs {
		tools = append(tools, map[string]any{"type": "function", "function": spec})
	}
	return tools
}

func (c *OpenAICompatClient) encodeMessages(req ChatRequest) []wireMessage {
	ids := wireIDs(req.Messages)
	out := make([]wireMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		w := wireMessage{Role: m.Role, Content: m.Content}
		if m.Role == "tool" {
			w.ToolCallID = ids[callKey{m.RunID, m.Step, m.ToolCallID}]
		}
		if sendsReasoning(m, req.RunID, c.provider, c.model, c.reasoning) {
			w.Reasoning = &m.Reasoning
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

var errStreamIdle = errors.New("模型流式响应空闲超时")

type watchdogState uint8

const (
	watchdogActive watchdogState = iota
	watchdogFinished
	watchdogTimedOut
)

// streamWatchdog 管理单次 HTTP/SSE 请求的协议感知空闲看门狗。
// Go 的 Timer.Reset 无法撤回已经启动等待锁的旧回调，因此所有状态转换与续期都在单把互斥锁内
// 结合三态互斥（active/finished/timedOut）和绝对 deadline 裁决：终态不可逆，旧回调与超期帧均不得越权。
type streamWatchdog struct {
	mu                     sync.Mutex
	now                    func() time.Time
	cancel                 context.CancelCauseFunc
	timer                  *time.Timer
	idle, keepAliveMax     time.Duration
	lastProgress, deadline time.Time
	state                  watchdogState
	paused                 bool
}

func newStreamWatchdog(idle, keepAliveMax time.Duration, cancel context.CancelCauseFunc, now func() time.Time) *streamWatchdog {
	idle, keepAliveMax = normalizeStreamTimeouts(idle, keepAliveMax)
	w := &streamWatchdog{idle: idle, keepAliveMax: keepAliveMax, cancel: cancel, now: now}
	w.mu.Lock()
	w.lastProgress = now()
	w.deadline = w.lastProgress.Add(idle)
	w.timer = time.AfterFunc(idle, w.fire)
	w.mu.Unlock()
	return w
}

func (w *streamWatchdog) timeoutLocked() {
	w.state = watchdogTimedOut
	w.timer.Stop()
	w.cancel(errStreamIdle)
}

// 即使计时器回调尚未获得调度，迟到的进度、保活和结束帧也不能复活请求。
func (w *streamWatchdog) activeLocked(now time.Time) bool {
	if w.state != watchdogActive || w.paused {
		return false
	}
	if !now.Before(w.deadline) {
		w.timeoutLocked()
		return false
	}
	return true
}

func (w *streamWatchdog) fire() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == watchdogActive && !w.paused && !w.now().Before(w.deadline) {
		w.timeoutLocked()
	}
}

func (w *streamWatchdog) progressLocked(now time.Time) {
	w.lastProgress = now
	w.deadline = now.Add(w.idle)
	w.timer.Reset(w.idle)
}

func (w *streamWatchdog) onProgress() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if !w.activeLocked(now) {
		return false
	}
	w.progressLocked(now)
	return true
}

func (w *streamWatchdog) onKeepAlive() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if !w.activeLocked(now) {
		return false
	}
	next := now.Add(w.idle)
	if limit := w.lastProgress.Add(w.keepAliveMax); limit.Before(next) {
		next = limit
	}
	if !next.After(now) {
		w.timeoutLocked()
		return false
	}
	w.deadline = next
	w.timer.Reset(next.Sub(now))
	return true
}

// pause 在同步触发 onDelta 本地推流（可能受 waitDeltaSlot 突发限流等待）前暂停空闲计时，
// 避免把本地背压误判为上游无输出；暂停期间外层 StepTimeout 与 RunTimeout 仍持续兜底。
func (w *streamWatchdog) pause() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.activeLocked(w.now()) {
		return false
	}
	w.paused = true
	w.timer.Stop()
	return true
}

func (w *streamWatchdog) resume() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == watchdogActive && w.paused {
		w.paused = false
		w.progressLocked(w.now())
	}
}

func (w *streamWatchdog) finish() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.activeLocked(w.now()) {
		return false
	}
	w.state = watchdogFinished
	w.timer.Stop()
	return true
}

func (w *streamWatchdog) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == watchdogActive {
		w.state = watchdogFinished
		w.timer.Stop()
	}
}

func (w *streamWatchdog) isTimedOut() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state == watchdogTimedOut
}

func (c *OpenAICompatClient) StreamChat(ctx context.Context, req ChatRequest, onDelta func(StreamDelta)) (result ChatResult, err error) {
	if c.key == "" {
		return ChatResult{}, ErrNotConfigured
	}
	payload := map[string]any{"model": c.model, "stream": true, "messages": c.encodeMessages(req)}
	if len(req.Tools) > 0 {
		payload["tools"] = wireTools(req.Tools)
	}
	if c.includeUsage {
		payload["stream_options"] = map[string]bool{"include_usage": true}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return ChatResult{}, providerError("UPSTREAM_ERROR")
	}
	streamCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := newStreamWatchdog(req.StreamIdleTimeout, req.StreamKeepAliveMax, cancel, time.Now)
	// 等待响应头、读取错误体和解析 SSE 共用裁决，父级取消始终优先。
	defer func() {
		watchdog.stop()
		if parentErr := ctx.Err(); parentErr != nil {
			result, err = ChatResult{}, parentErr
		} else if watchdog.isTimedOut() {
			result, err = ChatResult{}, providerError("STREAM_IDLE_TIMEOUT")
		}
	}()
	request, err := http.NewRequestWithContext(streamCtx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return ChatResult{}, providerError("NETWORK_ERROR")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := c.http.Do(request)
	if err != nil {
		return ChatResult{}, providerError("NETWORK_ERROR")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := statusError(resp.StatusCode, resp.Body)
		if !watchdog.finish() {
			return ChatResult{}, errStreamIdle
		}
		return ChatResult{}, err
	}
	if !watchdog.onKeepAlive() {
		return ChatResult{}, errStreamIdle
	}
	return c.readStreamWatched(streamCtx, resp.Body, onDelta, watchdog)
}

// 只识别明确的上下文超限信号，普通参数错误和 HTTP 请求体过大仍按上游错误处理。
var contextLengthMessage = regexp.MustCompile(`(?i)(` +
	`maximum context length (is|of) [0-9,]+ tokens|` +
	`context (length|window|limit)( [^.!?]{0,48})? (exceed(ed|s)?|too long|too large)|` +
	`exceed(s|ed)? (the |this model's )?(maximum |available )?context (length|window|limit)|` +
	`prompt is too long|context_length_exceeded|上下文(长度|窗口)?(超出|超过|过长))`)

func statusError(code int, body io.Reader) error {
	switch code {
	case 400, 413:
		var packet struct {
			Error struct{ Code, Type, Message any }
		}
		if json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&packet) == nil {
			// 部分兼容服务使用数值 code，仍应独立检查 type 和 message。
			for _, field := range []any{packet.Error.Code, packet.Error.Type} {
				v, _ := field.(string)
				switch strings.ToLower(v) {
				case "context_length_exceeded", "context_window_exceeded", "context_too_long", "max_context_length_exceeded":
					return providerError("CONTEXT_TOO_LONG")
				}
			}
			if msg, _ := packet.Error.Message.(string); contextLengthMessage.MatchString(msg) {
				return providerError("CONTEXT_TOO_LONG")
			}
		}
		return providerError("UPSTREAM_ERROR")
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
	watchdog                         *streamWatchdog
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

func (s *streamState) keepAlive() error {
	if s.watchdog != nil && !s.watchdog.onKeepAlive() {
		return errStreamIdle
	}
	return nil
}

func (c *OpenAICompatClient) consume(s *streamState, data string, emit func(StreamDelta)) error {
	var packet struct {
		Usage   *wireUsage       `json:"usage"`
		Choices []streamChoice   `json:"choices"`
		Error   *json.RawMessage `json:"error"`
	}
	if !utf8.ValidString(data) || json.Unmarshal([]byte(data), &packet) != nil || packet.Error != nil || (packet.Choices == nil && packet.Usage == nil) {
		return errStream
	}
	if packet.Usage != nil {
		s.usage = packet.Usage.tokens()
	}
	if len(packet.Choices) == 0 {
		return s.keepAlive()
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
	progress := d.Content != "" || (d.Reasoning != nil && *d.Reasoning != "")
	for _, fragment := range d.ToolCalls {
		if fragment.Index == nil || *fragment.Index < 0 || (fragment.Type != "" && fragment.Type != "function") {
			return errStream
		}
		i := *fragment.Index
		if i >= DefaultMaxToolCalls {
			return errCallLimit
		}
		if fragment.ID == "" && fragment.Function.Name == "" && fragment.Function.Arguments == "" {
			continue
		}
		progress = true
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
	case "":
	case "stop", "tool_calls":
		progress = true
	case "length":
		return providerError("OUTPUT_TRUNCATED")
	case "content_filter":
		return providerError("CONTENT_FILTERED")
	default:
		return errStream
	}
	if !progress {
		return s.keepAlive()
	}
	if s.watchdog != nil && !s.watchdog.onProgress() {
		return errStreamIdle
	}
	c.emitSafe(&s.reasoning, &s.reasoningSent, "reasoning", false, emit)
	c.emitSafe(&s.content, &s.contentSent, "content", false, emit)
	return nil
}

func (c *OpenAICompatClient) readStream(ctx context.Context, body io.Reader, emit func(StreamDelta)) (ChatResult, error) {
	return c.readStreamWatched(ctx, body, emit, nil)
}

// 收到结束标记才交出工具调用；任何断流都只返回空结果。
func (c *OpenAICompatClient) readStreamWatched(ctx context.Context, body io.Reader, emit func(StreamDelta), watchdog *streamWatchdog) (ChatResult, error) {
	const maxEvent = 1 << 20
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maxEvent)
	state := streamState{watchdog: watchdog}
	// 只暂停实际发生的同步推流。滑窗暂存和空心跳不能借机获得新的静默预算。
	streamEmit := emit
	if watchdog != nil && emit != nil {
		streamEmit = func(d StreamDelta) {
			if watchdog.pause() {
				defer watchdog.resume()
				emit(d)
			}
		}
	}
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
		if line == "" || strings.HasPrefix(line, ":") {
			if err := state.keepAlive(); err != nil {
				return ChatResult{}, err
			}
			continue
		}
		raw, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "[DONE]" {
			if watchdog != nil && !watchdog.finish() {
				return ChatResult{}, errStreamIdle
			}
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
		if err := c.consume(&state, pending.String(), streamEmit); err != nil {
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
