package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestWindowBudgetAndCalibration(t *testing.T) {
	for w, want := range map[int]int{1: 0, 1024: 341, 3072: 1024, 4096: 1024, 128000: 16384} {
		if got := outputReserve(w); got != want {
			t.Errorf("%d: %d", w, got)
		}
	}
	if textTokens("12345678你a😀好") != 8 || textTokens("1234567") != 2 || textTokens("") != 0 {
		t.Fatal("混排估算错误")
	}
	x := execution{RunSpec: RunSpec{RunID: "now", Model: AgentModelProfile{Provider: "a", Model: "m", ContextWindow: 16000}}}
	system := ChatMessage{Role: "system", Content: systemPrompt}
	b := x.budget(system, fileTools())
	noTools := x.budget(system, nil)
	wire, _ := json.Marshal(map[string]any{"tools": wireTools(fileTools())})
	if b.rawFixed != x.messageTokens(system)+textTokens(string(wire)) || noTools.rawFixed != x.messageTokens(system) || b.available+b.rawFixed != 12000 {
		t.Fatal(b, noTools)
	}
	for _, mode := range []string{"none", "turn_tools", "history_all"} {
		x.Model.ReasoningMode = mode
		for _, run := range []string{"now", "old"} {
			for _, model := range []string{"m", "other"} {
				m := ChatMessage{RunID: run, Role: "assistant", Provider: "a", Model: model, ToolCalls: []ToolCall{{ID: "a"}}}
				base := x.messageTokens(m)
				m.Reasoning = "长思考"
				keep := model == "m" && (mode == "history_all" || mode == "turn_tools" && run == "now")
				if (x.messageTokens(m) > base) != keep {
					t.Fatal(mode, run, model)
				}
			}
		}
	}
	x.rawEstAtLastReq = 1000
	for _, tc := range []struct {
		actual int64
		want   float64
	}{{1, .85}, {0, .85}, {2000, 2}, {2000, 2}, {5000, 2.5}} {
		x.calibrate(tc.actual)
		if x.tokenScale != tc.want || x.budget(system, fileTools()).rawFixed != b.rawFixed {
			t.Fatal(tc, x.tokenScale)
		}
	}
}

func TestUnusableWindowDoesNotStartStep(t *testing.T) {
	for _, window := range []int{1, 4096, 9000} {
		client := scriptedModel(func(context.Context, ChatRequest, func(StreamDelta)) (ChatResult, error) {
			t.Error("超窗仍调用模型")
			return ChatResult{}, nil
		})
		c := singleModel(client)
		c.profiles[0].ContextWindow = window
		f := setup(t, client, Options{Resolver: c})
		r := f.wait(t, f.start(t, strings.Repeat("大", 4000)), "failed")
		if r.StepCount != 0 || r.ErrorCode != "CONTEXT_TOO_LONG" {
			t.Fatal(r)
		}
	}
}

func TestContextLengthStatusAndBound(t *testing.T) {
	for _, status := range []int{400, 413} {
		for _, tc := range []struct {
			raw   string
			match bool
		}{
			{`{"code":"context_length_exceeded"}`, true},
			{`{"type":"context_window_exceeded"}`, true},
			{`{"code":400,"message":"Your input exceeds the context window of this model."}`, true},
			{`{"message":"This model's maximum context length is 8192 tokens. However, you requested 9999 tokens."}`, true},
			{`{"message":"context length exceeded"}`, true},
			{`{"message":"request entity too large"}`, false},
			{`{"message":"invalid context length parameter"}`, false},
			{`{"code":"invalid_request_error","message":"` + testSecret + `"}`, false},
			{`{"message":"` + strings.Repeat("x", 65536) + `","code":"context_length_exceeded"}`, false},
		} {
			body := `{"error":` + tc.raw + `}`
			r := strings.NewReader(body)
			err := statusError(status, r)
			if len(body)-r.Len() > 65536 || (errorCode(err) == "CONTEXT_TOO_LONG") != tc.match || !tc.match && errorCode(err) != "UPSTREAM_ERROR" || strings.Contains(err.Error(), testSecret) {
				t.Fatal(status, err)
			}
		}
	}
}

func TestCompactionPurposeStaysLocal(t *testing.T) {
	client := localClient(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(strings.ToLower(string(raw)), "purpose") || strings.Contains(string(raw), `"tools"`) {
			t.Error(string(raw))
		}
		w.WriteHeader(413)
		io.WriteString(w, `{"error":{"code":"context_length_exceeded","message":"`+testSecret+`"}}`)
	})
	_, err := client.StreamChat(t.Context(), ChatRequest{Purpose: "compaction"}, nil)
	if errorCode(err) != "CONTEXT_TOO_LONG" || strings.Contains(err.Error(), testSecret) {
		t.Fatal(err)
	}
}
