package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/storage"
	"github.com/xertionqwq/co-do/backend/internal/testserver"
)

const testSecret = "sk-local-secret-for-test"

func localClient(t *testing.T, handler http.HandlerFunc) *DeepSeekClient {
	t.Helper()
	server := testserver.New(t, handler)
	t.Cleanup(server.Close)
	client, err := NewDeepSeekClient(DeepSeekOptions{
		BaseURL: server.URL + "/v1///", Model: "deepseek-reasoner", APIKey: testSecret, AllowInsecureForTest: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	client.http.Transport.(*http.Transport).DialContext = server.Client().Transport.(*http.Transport).DialContext
	return client
}

func TestDeepSeekSSEAndResume(t *testing.T) {
	var requests atomic.Int32
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+testSecret {
			t.Error("请求地址、方法或鉴权异常")
		}
		var req struct {
			Model    string
			Stream   bool
			Messages []wireMessage
			Tools    []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "deepseek-reasoner" || !req.Stream || len(req.Tools) != 5 {
			t.Error("请求协议异常", err)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		m := req.Messages
		switch requests.Add(1) {
		case 1:
			if len(m) != 2 || m[0].Role != "system" || m[1].Role != "user" ||
				!strings.Contains(m[1].Content, `actor_id="zhangsan"`) || unwrapUserInput(m[1].Content) != "继续" {
				t.Errorf("残缺轮次被回放或发言人包裹异常：%+v", m)
				w.WriteHeader(400)
				return
			}
			io.WriteString(w, `: 保活

data: {"choices":[]}

data: {"choices":[{"delta":{"reasoning_content":"先读","tool_calls":[{"index":1,"id":"call_","type":"function","function":{"name":"read_","arguments":"{\"pat"}}]}}]}

`)
			w.(http.Flusher).Flush()
			io.WriteString(w, `data: {"choices":[{"delta":{"reasoning_content":"资料","content":"检查","tool_calls":[{"index":0,"id":"first","type":"function","function":{"name":"list_files","arguments":"{}"}},{"index":1,"id":"two","function":{"name":"file","arguments":"h\":\"README.md\"}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[]}

data: [DONE]

`)
		case 2:
			if len(m) != 5 || m[2].Role != "assistant" || m[2].Reasoning == nil || *m[2].Reasoning != "先读资料" ||
				m[2].Content != "检查" || len(m[2].ToolCalls) != 2 || m[2].ToolCalls[1].Function.Name != "read_file" ||
				m[2].ToolCalls[1].Function.Arguments != `{"path":"README.md"}` || m[2].ToolCalls[1].ID != "call_two" ||
				m[3].Role != "tool" || m[3].ToolCallID != "first" || m[4].Role != "tool" || m[4].ToolCallID != "call_two" ||
				!strings.Contains(m[4].Content, "共享资料甲") {
				t.Errorf("工具轮次回传异常：%+v", m)
				w.WriteHeader(400)
				return
			}
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"读完了\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Error("多余请求")
			w.WriteHeader(400)
		}
	})
	f := setup(t, client, Options{})
	ctx := t.Context()
	_, old, _, err := f.store.StartAgentRun(ctx, storage.StartAgentRunInput{
		WorkspaceID: DefaultWorkspaceID, Operator: "zhangsan", SessionID: f.session.ID, Prompt: "中断",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 一个步骤丢失结果，另一个步骤有结果但参数损坏。两者都保留在审计记录里。
	for _, e := range []storage.AppendAgentEventInput{
		{Step: 1, Kind: "assistant_message", Content: "中断的回答"},
		{Step: 1, Kind: "tool_call", ToolCallID: "a", ToolName: "read_file", ToolArgsJSON: "{}"},
		{Step: 2, Kind: "assistant_message"},
		{Step: 2, Kind: "tool_call", ToolCallID: "b", ToolName: "read_file", ToolArgsJSON: "{"},
		{Step: 2, Kind: "tool_result", ToolCallID: "b", Content: "错误"},
	} {
		e.WorkspaceID, e.SessionID, e.RunID = DefaultWorkspaceID, old.SessionID, old.ID
		if _, err := f.store.AppendAgentEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.RecoverInterruptedRuns(ctx); err != nil {
		t.Fatal(err)
	}
	f.wait(t, old, "failed")
	run := f.wait(t, f.start(t, "继续"), "completed")
	if run.StepCount != 2 || run.Summary != "读完了" || requests.Load() != 2 {
		t.Fatal(run)
	}
	var reasoning, content string
	committed := map[int]bool{}
	for _, item := range f.hub.snapshot() {
		switch item.kind {
		case "agent.delta":
			if committed[item.data["step"].(int)] {
				t.Fatal("落盘后出现迟到增量")
			}
			if item.data["channel"] == "reasoning" {
				reasoning += item.data["delta"].(string)
			} else {
				content += item.data["delta"].(string)
			}
		case "agent.event":
			e := item.data["event"].(storage.AgentEventRecord)
			if e.Kind == "assistant_message" {
				committed[e.Step] = true
			}
		}
	}
	if reasoning != "先读资料" || content != "检查读完了" {
		t.Fatal(reasoning, content)
	}
}

func TestBrokenStreamNeverWrites(t *testing.T) {
	const call = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"write","function":{"name":"write_file","arguments":"{\"path\":\"forbidden.txt\",\"content\":\"x\",\"expectedVersion\":0}"}}]}}]}

`
	const finish = `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

`
	const done = "data: [DONE]\n\n"
	for name, tail := range map[string]string{
		"异常断流": finish, "缺少结束原因": done, "长度截断": strings.Replace(finish, "tool_calls", "length", 1) + done,
		"内容过滤":  strings.Replace(finish, "tool_calls", "content_filter", 1) + done,
		"错误停止":  strings.Replace(finish, "tool_calls", "stop", 1) + done,
		"超长数据行": finish + "data: " + strings.Repeat("x", 1<<20) + "\n\n" + done,
	} {
		t.Run(name, func(t *testing.T) {
			client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, call+tail)
			})
			f := setup(t, client, Options{})
			f.wait(t, f.start(t, "写入"), "failed")
			if _, err := os.Stat(filepath.Join(f.dir, "forbidden.txt")); !errors.Is(err, os.ErrNotExist) ||
				len(f.hub.matching("file.changed")) != 0 || len(f.hub.matching("agent.event")) != 1 {
				t.Fatal("残缺调用被执行或落盘")
			}
		})
	}
}

func TestDeepSeekRedactionAndRedirects(t *testing.T) {
	if _, err := NewDeepSeekClient(DeepSeekOptions{BaseURL: "http://127.0.0.1", APIKey: testSecret}); err == nil {
		t.Fatal("正式模式未校验端点")
	}
	var redirected atomic.Bool
	target := testserver.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Store(true)
	}))
	defer target.Close()
	for code, expected := range map[int]string{401: "鉴权", 402: "余额", 429: "频率", 503: "上游", 307: "拒绝", 400: "拒绝"} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", target.URL)
				w.WriteHeader(code)
				io.WriteString(w, "私密原文 "+r.Header.Get("Authorization"))
			})
			f := setup(t, client, Options{})
			run := f.wait(t, f.start(t, "测试"), "failed")
			closeService(t, f.Service)
			if !strings.Contains(run.ErrorMessage, expected) {
				t.Fatal("缺少受控错误提示")
			}
			_, runs, events, _, err := f.GetSessionDetail(t.Context(), f.session.ID, 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := fmt.Sprintf("%+v %#v %+v %+v %+v %+v", client, client, DeepSeekOptions{APIKey: testSecret}, runs, events, f.hub.snapshot())
			for _, secret := range []string{testSecret, "私密原文", "Bearer "} {
				if strings.Contains(snapshot, secret) {
					t.Fatal("鉴权信息或上游响应体泄露")
				}
			}
		})
	}
	if redirected.Load() {
		t.Fatal("发生自动重定向")
	}
}

func TestDeepSeekCancelDuringStream(t *testing.T) {
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"足够越过密钥滑窗并触发取消的片段\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result, err := client.StreamChat(ctx, ChatRequest{}, func(StreamDelta) { cancel() })
	if !errors.Is(err, context.Canceled) || len(result.ToolCalls) != 0 {
		t.Fatal(result, err)
	}
}

func TestDeepSeekRejectsEchoedSecret(t *testing.T) {
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		for _, fragment := range []string{testSecret[:8], testSecret[8:]} {
			fmt.Fprintf(w, `data: {"choices":[{"delta":{"content":%q}}]}`+"\n\n", fragment)
		}
		io.WriteString(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	})
	var emitted strings.Builder
	result, err := client.StreamChat(t.Context(), ChatRequest{}, func(d StreamDelta) { emitted.WriteString(d.Delta) })
	if err == nil || emitted.Len() != 0 || result.Content != "" {
		t.Fatal("未阻止上游分片回显密钥")
	}
}
