package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestTimeoutOptions(t *testing.T) {
	for _, tc := range []struct {
		idle, limit, wantIdle, wantLimit time.Duration
	}{
		{0, 0, 45 * time.Second, 90 * time.Second},
		{-1, -1, 45 * time.Second, 90 * time.Second},
		{50 * time.Millisecond, 0, 50 * time.Millisecond, 100 * time.Millisecond},
		{time.Second, time.Millisecond, time.Second, time.Second},
		{time.Second, time.Minute, time.Second, time.Minute},
	} {
		idle, limit := normalizeStreamTimeouts(tc.idle, tc.limit)
		if idle != tc.wantIdle || limit != tc.wantLimit {
			t.Fatalf("%+v 得到 %v / %v", tc, idle, limit)
		}
	}
	for _, d := range []time.Duration{0, -1} {
		s := NewService(nil, nil, nil, NewMockClient(), Options{RunTimeout: d, StepTimeout: d, ToolTimeout: d})
		closeService(t, s)
		o := s.opts
		if o.RunTimeout != 10*time.Minute || o.StepTimeout != 3*time.Minute || o.ToolTimeout != 10*time.Second ||
			o.StreamIdleTimeout != 45*time.Second || o.StreamKeepAliveMax != 90*time.Second {
			t.Fatal("默认超时配置错误")
		}
	}
	if e := providerError("STREAM_IDLE_TIMEOUT"); e.Code != "STREAM_IDLE_TIMEOUT" || e.Message != "模型响应长时间无输出，已超时中止" ||
		!strings.Contains(providerError("STEP_TIMEOUT").Message, "单步") {
		t.Fatal("超时错误码或提示异常")
	}
	opts := Options{RunTimeout: time.Minute, StepTimeout: 2 * time.Minute, ToolTimeout: 3 * time.Minute, StreamIdleTimeout: 50 * time.Millisecond}
	opts.Runner = runnerFunc(func(_ context.Context, spec RunSpec, _ EventSink) RunOutcome {
		if spec.RunTimeout != time.Minute || spec.StepTimeout != 2*time.Minute || spec.ToolTimeout != 3*time.Minute ||
			spec.StreamIdleTimeout != 50*time.Millisecond || spec.StreamKeepAliveMax != 100*time.Millisecond {
			t.Error("运行快照未保留各层独立配置")
		}
		return RunOutcome{Summary: "完成"}
	})
	f := setup(t, NewMockClient(), opts)
	f.wait(t, f.start(t, "配置"), "completed")
}

// 逻辑时钟独立于真实定时器，手动让已启动的回调在续期或结束之后才拿锁。
func TestWatchdogOrdering(t *testing.T) {
	for _, action := range []string{"续期后旧回调", "暂停后旧回调", "先结束", "先超时", "迟到结束", "迟到进度", "迟到保活"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			start := time.Unix(0, 0)
			now := start
			w := newStreamWatchdog(time.Hour, 0, cancel, func() time.Time { return now })
			defer w.stop()
			now = start.Add(40 * time.Minute)
			switch action {
			case "续期后旧回调", "暂停后旧回调", "先结束":
				ready, release, fired := make(chan struct{}), make(chan struct{}), make(chan struct{})
				go func() {
					close(ready)
					<-release
					w.fire()
					close(fired)
				}()
				<-ready
				switch action {
				case "续期后旧回调":
					if !w.onProgress() {
						t.Error("进度续期失败")
					}
				case "暂停后旧回调":
					if !w.pause() {
						t.Error("暂停失败")
					}
				case "先结束":
					if !w.finish() {
						t.Error("有效结束帧未胜出")
					}
				}
				now = start.Add(time.Hour)
				close(release)
				<-fired
				if ctx.Err() != nil || w.isTimedOut() {
					t.Fatal("旧回调误杀")
				}
				if action == "先结束" {
					if w.onProgress() || w.onKeepAlive() {
						t.Fatal("结束后仍能续期")
					}
					return
				}
				if action == "暂停后旧回调" {
					now = start.Add(3 * time.Hour)
					w.resume()
					now = now.Add(time.Hour - time.Second)
					w.fire()
				}
				if !w.finish() {
					t.Fatal("未获得完整空闲预算")
				}
				return
			}
			now = start.Add(time.Hour)
			switch action {
			case "先超时":
				w.fire()
			case "迟到结束":
				if w.finish() {
					t.Fatal("超期结束")
				}
			case "迟到进度":
				if w.onProgress() {
					t.Fatal("超期进度")
				}
			case "迟到保活":
				if w.onKeepAlive() {
					t.Fatal("超期保活")
				}
			}
			w.stop()
			if !w.isTimedOut() || !errors.Is(context.Cause(ctx), errStreamIdle) || w.finish() || w.onProgress() || w.onKeepAlive() {
				t.Fatal("超期状态或取消原因错误")
			}
		})
	}
}

const stopFrame = "data: {\"choices\":[{\"delta\":{\"content\":\"完成\"},\"finish_reason\":\"stop\"}]}\n\n" + doneFrame

// 在 synctest 的虚拟时间内逐帧读取，首响头耗时 3 秒，之后每个分片耗时 6 秒。
type timedFrames []string

func (frames timedFrames) RoundTrip(r *http.Request) (*http.Response, error) {
	<-time.After(3 * time.Second)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(&frameReader{ctx: r.Context(), frames: frames})}, nil
}

type frameReader struct {
	ctx    context.Context
	frames []string
}

func (r *frameReader) Read(p []byte) (int, error) {
	if len(r.frames) == 0 {
		return 0, io.EOF
	}
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	case <-time.After(6 * time.Second):
	}
	n := copy(p, r.frames[0])
	r.frames = r.frames[1:]
	return n, nil
}

func timedClient(frames ...string) *OpenAICompatClient {
	return &OpenAICompatClient{provider: "test", model: "timed", key: testSecret, endpoint: "https://example.org/", http: &http.Client{Transport: timedFrames(frames)}}
}

func TestStreamFrameBudgets(t *testing.T) {
	const idle = 10 * time.Second
	for _, frame := range []string{
		": 排队\n", "\n", "data: {\"choices\":[]}\n", "data: {\"usage\":{}}\n",
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1}}\n",
		"data: {\"choices\":[{\"delta\":{}}]}\n",
		"data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"\",\"reasoning_content\":null}}]}\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0}]}}]}\n",
	} {
		t.Run(strings.TrimSpace(frame), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				got, err := timedClient(frame, frame, frame, stopFrame).StreamChat(t.Context(), ChatRequest{StreamIdleTimeout: idle}, nil)
				// 首响在 3s，保活在 9s、15s。它们必须续期，但不得越过 20s。
				if errorCode(err) != "STREAM_IDLE_TIMEOUT" || time.Since(start) != 2*idle || got.Usage != (Usage{}) {
					t.Fatal(time.Since(start), got, err)
				}
				got, err = timedClient(frame, stopFrame).StreamChat(t.Context(), ChatRequest{StreamIdleTimeout: idle}, nil)
				if err != nil || got.Content != "完成" {
					t.Fatal(got, err)
				}
			})
		})
	}
	for _, frame := range []string{"event: message\n", "id: 1\n", "retry: 3\n", "unknown: x\n", "data: {\"choices\":[\n"} {
		t.Run(frame, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				_, err := timedClient(frame, stopFrame).StreamChat(t.Context(), ChatRequest{StreamIdleTimeout: idle}, nil)
				if errorCode(err) != "STREAM_IDLE_TIMEOUT" || time.Since(start) != 13*time.Second {
					t.Fatal(time.Since(start), err)
				}
			})
		})
	}
}

func TestProgressWithoutDelta(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 保活上限等于 idle，任一分片没有重置进度都会超时。
		req := ChatRequest{StreamIdleTimeout: 10 * time.Second, StreamKeepAliveMax: 10 * time.Second}
		client := timedClient(
			`data: {"choices":[{"delta":{"content":" "}}]}`+"\n",
			`data: {"choices":[{"delta":{"reasoning_content":" "}}]}`+"\n",
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call"}]}}]}`+"\n",
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"list_files"}}]}}]}`+"\n",
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{"}}]}}]}`+"\n",
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]}}]}`+"\n",
			`data: {"choices":[{"finish_reason":"tool_calls"}]}`+"\n",
			`data: {"usage":{"prompt_tokens":8}}`+"\n"+doneFrame,
		)
		got, err := client.StreamChat(t.Context(), req, nil)
		if err != nil || got.Content != " " || got.Reasoning != " " || got.Usage.InputTokens != 8 || len(got.ToolCalls) != 1 || got.ToolCalls[0].Arguments != "{}" {
			t.Fatal(got, err)
		}
	})
}

func TestHTTPMultilineFrames(t *testing.T) {
	for _, tc := range []struct{ name, body, code string }{
		{"合法多行", "data: {\"choices\":[\ndata: {\"delta\":{\"content\":\"完成\"},\"finish_reason\":\"stop\"}]}\n\n" + doneFrame, ""},
		{"残缺遇空行", "data: {\"choices\":[\n\ndata: {\"finish_reason\":\"stop\"}]}\n" + doneFrame, "INVALID_STREAM"},
		{"结束前仍残缺", strings.TrimSuffix(stopFrame, doneFrame) + "data: {\"choices\":[\n" + doneFrame, "INVALID_STREAM"},
		{"重复结束原因", strings.TrimSuffix(stopFrame, doneFrame) + stopFrame, "INVALID_STREAM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := localClient(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, tc.body) })
			tr := client.http.Transport.(*http.Transport)
			if tr.ResponseHeaderTimeout != 0 || tr.TLSHandshakeTimeout != 10*time.Second || tr.IdleConnTimeout != 90*time.Second {
				t.Fatal("传输层超时配置异常")
			}
			got, err := client.StreamChat(t.Context(), ChatRequest{}, nil)
			if tc.code == "" {
				if err != nil || got.Content != "完成" {
					t.Fatal(got, err)
				}
			} else if errorCode(err) != tc.code || got.Content != "" {
				t.Fatal(got, err)
			}
		})
	}
}

func writeFrame(path string) string {
	args := fmt.Sprintf(`{"path":%q,"content":"已确认","expectedVersion":0}`, path)
	return fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"write","function":{"name":"write_file","arguments":%q}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":5,"prompt_cache_hit_tokens":4,"completion_tokens_details":{"reasoning_tokens":3}}}`+"\n\n", args)
}

func waitStreamSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("未到达流式请求同步点")
	}
}

// 读完请求体后，服务端可以通过请求上下文观察客户端是否真正断开连接。
func awaitDisconnect(t *testing.T, r *http.Request) {
	t.Helper()
	select {
	case <-r.Context().Done():
	case <-time.After(5 * time.Second):
		t.Error("客户端未中断底层请求")
	}
}

func TestHTTPStreamInterruption(t *testing.T) {
	for _, phase := range []string{"响应头", "SSE", "429", "400", "413"} {
		for _, code := range []string{"STREAM_IDLE_TIMEOUT", "CANCELED", "SERVICE_SHUTDOWN"} {
			t.Run(phase+"/"+code, func(t *testing.T) {
				ready, disconnected := make(chan struct{}), make(chan struct{})
				var requests atomic.Int32
				client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
					if requests.Add(1) != 1 {
						t.Error("发生重试")
						return
					}
					io.Copy(io.Discard, r.Body)
					switch phase {
					case "SSE":
						io.WriteString(w, writeFrame("forbidden.txt"))
						w.(http.Flusher).Flush()
					case "429", "400", "413":
						status, _ := strconv.Atoi(phase)
						w.WriteHeader(status)
						io.WriteString(w, `{"error":{"code":"`+testSecret)
						w.(http.Flusher).Flush()
					}
					close(ready)
					awaitDisconnect(t, r)
					close(disconnected)
				})
				opts := Options{StepTimeout: 3 * time.Second}
				if code == "STREAM_IDLE_TIMEOUT" {
					opts.StreamIdleTimeout = 150 * time.Millisecond
				}
				f := setup(t, client, opts)
				run := f.start(t, "等待")
				waitStreamSignal(t, ready)
				status := "canceled"
				switch code {
				case "CANCELED":
					if _, err := f.CancelRun(t.Context(), run.ID, "zhangsan"); err != nil {
						t.Fatal(err)
					}
				case "SERVICE_SHUTDOWN":
					closeService(t, f.Service)
				default:
					status = "failed"
				}
				got := f.wait(t, run, status)
				waitStreamSignal(t, disconnected)
				d, err := f.SessionDetail(t.Context(), run.SessionID, 0, 10)
				if got.ErrorCode != code || got.Summary != errorMessages[code] || got.InputTokens != 0 || requests.Load() != 1 ||
					err != nil || len(d.Runs) != 1 || d.Runs[0] != got || d.Session.Status != "idle" || d.PendingChangeset != nil ||
					len(d.Events) != 1 || len(f.hub.matching("agent.run.finished")) != 1 || strings.Contains(fmt.Sprint(d, f.hub.snapshot()), testSecret) {
					t.Fatal(got, err, "终态、脱敏或草稿异常")
				}
			})
		}
	}
}

func TestSharedClientConcurrentRuns(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		switch requests.Add(1) {
		case 1:
			io.WriteString(w, ": 排队\n\n")
			w.(http.Flusher).Flush()
			close(entered)
			select {
			case <-release:
				io.WriteString(w, stopFrame)
			case <-r.Context().Done():
				t.Error("另一请求超时干扰正常请求")
			}
		case 2:
			awaitDisconnect(t, r)
		default:
			t.Error("请求重复")
		}
	})
	long := setup(t, client, Options{StreamIdleTimeout: 5 * time.Second})
	short := setup(t, client, Options{StreamIdleTimeout: 150 * time.Millisecond, StepTimeout: 2 * time.Second})
	first := long.start(t, "排队")
	waitStreamSignal(t, entered)
	failed := short.wait(t, short.start(t, "静默"), "failed")
	close(release)
	success := long.wait(t, first, "completed")
	if failed.ErrorCode != "STREAM_IDLE_TIMEOUT" || success.Summary != "完成" || requests.Load() != 2 {
		t.Fatal(failed, success)
	}
}

func TestIdleRetainsConfirmedStep(t *testing.T) {
	var requests atomic.Int32
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		switch requests.Add(1) {
		case 1:
			io.WriteString(w, writeFrame("confirmed.txt")+doneFrame)
		case 2:
			io.WriteString(w, writeFrame("forbidden.txt"))
			w.(http.Flusher).Flush()
			awaitDisconnect(t, r)
		default:
			t.Error("超时后重试")
		}
	})
	f := setup(t, client, Options{MaxSteps: 2, StreamIdleTimeout: 200 * time.Millisecond, StepTimeout: 3 * time.Second})
	got := f.wait(t, f.start(t, "写入草稿"), "failed")
	if got.ErrorCode != "STREAM_IDLE_TIMEOUT" || got.ErrorMessage != errorMessages[got.ErrorCode] || got.StepCount != 2 || requests.Load() != 2 ||
		got.InputTokens != 12 || got.OutputTokens != 5 || got.CachedTokens != 4 || got.ReasoningTokens != 3 {
		t.Fatal(got)
	}
	d, err := f.SessionDetail(t.Context(), got.SessionID, 0, 20)
	frames := f.hub.matching("agent.event")
	if err != nil || len(d.Runs) != 1 || d.Runs[0] != got || len(d.Events) != 4 || len(frames) != 4 || !d.Events[3].ToolOK ||
		d.PendingChangeset == nil || len(d.PendingChangeset.Items) != 1 || d.PendingChangeset.Items[0].Path != "confirmed.txt" {
		t.Fatal(d, err)
	}
	for i, kind := range []string{"user_message", "assistant_message", "tool_call", "tool_result"} {
		if d.Events[i].Kind != kind || frames[i]["event"] != d.Events[i] {
			t.Fatal(d.Events[i], frames[i])
		}
	}
	body, err := f.readFile(t.Context(), got.SessionID, "confirmed.txt", 1, 100)
	if err != nil || !strings.Contains(body, "已确认") {
		t.Fatal(body, err)
	}
}

// 实际 HTTP 连接上先排队，再连续传输工具参数。两段各自持续超过 idle，且全程没有文本回调。
func TestHTTPQueuedToolStream(t *testing.T) {
	const count = 12
	part := strings.Repeat("x", 4096)
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		send := func(frame string) bool {
			select {
			case <-r.Context().Done():
				return false
			case <-ticker.C:
			}
			io.WriteString(w, frame+"\n\n")
			w.(http.Flusher).Flush()
			return true
		}
		for range count {
			if !send(": 排队") {
				return
			}
		}
		if !send(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call","function":{"name":"read_file","arguments":"{\"path\":\""}}]}}]}`) {
			return
		}
		for range count {
			if !send(fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":%q}}]}}]}`, part)) {
				return
			}
		}
		io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n"+doneFrame)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := client.StreamChat(ctx, ChatRequest{StreamIdleTimeout: 300 * time.Millisecond, StreamKeepAliveMax: 850 * time.Millisecond}, nil)
	if err != nil || len(got.ToolCalls) != 1 || got.ToolCalls[0].Arguments != `{"path":"`+strings.Repeat(part, count)+`"}` {
		t.Fatal("长工具参数续期失败", err)
	}
}
