package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const doneFrame = "data: [DONE]\n\n"
const toolFrame = `data: {"choices":[{"delta":{"reasoning_content":"分析","tool_calls":[{"index":0,"id":"abc","function":{"name":"list_files","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":5,"prompt_cache_hit_tokens":4,"completion_tokens_details":{"reasoning_tokens":3}}}

` + doneFrame

func TestDynamicToolsAndUsage(t *testing.T) {
	for _, usage := range []bool{true, false} {
		client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
			var payload struct {
				Tools []struct {
					Type     string
					Function ToolSpec
				}
				Options *struct {
					Include bool `json:"include_usage"`
				} `json:"stream_options"`
			}
			if e := json.NewDecoder(r.Body).Decode(&payload); e != nil || len(payload.Tools) != 1 || payload.Tools[0].Type != "function" || payload.Tools[0].Function.Name != "read_file" ||
				(payload.Options != nil) != usage || usage && !payload.Options.Include {
				t.Error("动态工具表或用量开关不一致", e)
			}
			io.WriteString(w, `data: {"choices":[{"delta":{"content":"回答"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1}}

data: {"choices":[],"usage":{"prompt_tokens":9,"completion_tokens":6,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":2}}}

`+doneFrame)
		})
		client.includeUsage = usage
		res, e := client.StreamChat(t.Context(), ChatRequest{Tools: fileTools()[1:2]}, nil)
		if e != nil || res.Content != "回答" || res.Usage != (Usage{9, 6, 3, 2}) {
			t.Fatal(res, e)
		}
		res, e = client.readStream(t.Context(), strings.NewReader(toolFrame), nil)
		if e != nil || res.Usage != (Usage{12, 5, 4, 3}) {
			t.Fatal(res, e)
		}
	}
}

func TestStreamGuards(t *testing.T) {
	client := &OpenAICompatClient{key: testSecret}
	for _, field := range []string{"content", "reasoning_content"} {
		var stream, got strings.Builder
		safe := strings.Repeat("安", 16)
		for _, part := range []string{safe + testSecret[:4], testSecret[4 : len(testSecret)-1], testSecret[len(testSecret)-1:]} {
			fmt.Fprintf(&stream, "data: {\"choices\":[{\"delta\":{%q:%q}}]}\n\n", field, part)
		}
		_, err := client.readStream(t.Context(), strings.NewReader(stream.String()), func(d StreamDelta) { got.WriteString(d.Delta) })
		if errorCode(err) != "INVALID_STREAM" || got.String() != safe {
			t.Fatal(field, err, got.String())
		}
	}
	for _, raw := range []string{testSecret, `\u0073` + testSecret[1:]} {
		args := `{"nested":[{"content":"` + raw + `"}]}`
		frame := fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"write_file","arguments":%q}}]},"finish_reason":"tool_calls"}]}

`, args)
		res, err := client.readStream(t.Context(), strings.NewReader(frame+doneFrame), nil)
		if errorCode(err) != "INVALID_STREAM" || len(res.ToolCalls) != 0 {
			t.Fatal("工具参数未拦截", err)
		}
	}
	var state streamState
	part := strings.Repeat("a", 512<<10)
	for _, field := range []string{"content", "reasoning_content", "content", "reasoning_content"} {
		if e := client.consume(&state, fmt.Sprintf(`{"choices":[{"delta":{%q:%q}}]}`, field, part), nil); e != nil {
			t.Fatal(e)
		}
	}
	if err := client.consume(&state, `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"x"}}]}}]}`, nil); errorCode(err) != "INVALID_STREAM" {
		t.Fatal(err)
	}
}

func TestProviderFailuresNoRetry(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, code string
	}{
		{401, "", "AUTH_FAILED"}, {402, "", "QUOTA_EXHAUSTED"}, {429, `{"error":{"code":"insufficient_quota"}}`, "QUOTA_EXHAUSTED"}, {429, `{"error":{"type":"insufficient_quota"}}`, "QUOTA_EXHAUSTED"},
		{429, "", "RATE_LIMITED"}, {503, "", "UPSTREAM_ERROR"}, {403, "", "UPSTREAM_ERROR"},
		{200, "", "INVALID_STREAM"}, {200, "data: {\"choices\":[{\"finish_reason\":\"length\"}]}\n", "OUTPUT_TRUNCATED"}, {200, "data: {\"choices\":[{\"finish_reason\":\"content_filter\"}]}\n", "CONTENT_FILTERED"},
	} {
		var count atomic.Int32
		client := localClient(t, func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body+testSecret)
		})
		_, e := client.StreamChat(t.Context(), ChatRequest{}, nil)
		var pe *ProviderError
		if !errors.As(e, &pe) || pe.Code != tc.code || strings.Contains(pe.Message, testSecret) || count.Load() != 1 {
			t.Fatal(tc, e, count.Load())
		}
	}
	c, err := NewOpenAICompatClient(OpenAICompatOptions{Provider: "team", Model: "chat", BaseURL: "https://example.org", APIKey: testSecret})
	if err != nil {
		t.Fatal(err)
	}
	tr := c.http.Transport.(*http.Transport)
	for _, dest := range []string{"[::1]:443", "192.168.0.1:443"} {
		if _, e := tr.DialContext(t.Context(), "tcp", dest); e == nil || !strings.Contains(e.Error(), "禁止") {
			t.Fatal(dest, e)
		}
	}
	c.endpoint = "https://127.0.0.1/v1"
	if _, e := c.StreamChat(t.Context(), ChatRequest{}, nil); errorCode(e) != "NETWORK_ERROR" {
		t.Fatal(e)
	}
	for _, err := range []error{errors.New(testSecret), &ProviderError{Code: "AUTH_FAILED", Message: testSecret}, &ProviderError{Code: testSecret, Message: testSecret}} {
		f := setup(t, scriptedModel(func(context.Context, ChatRequest, func(StreamDelta)) (ChatResult, error) { return ChatResult{}, err }), Options{})
		r := f.wait(t, f.start(t, "测试"), "failed")
		if r.ErrorCode == "" || strings.Contains(fmt.Sprint(r, f.hub.snapshot()), testSecret) {
			t.Fatal("错误信息泄露")
		}
	}
}
