package agent

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
)

// NativeRunner 不保存服务、文件系统或数据库引用，每次执行独立组装历史。
type NativeRunner struct{}

type execution struct {
	RunSpec
	sink     EventSink
	outcome  RunOutcome
	failures int
}

func (NativeRunner) Run(ctx context.Context, spec RunSpec, sink EventSink) RunOutcome {
	x := execution{RunSpec: spec, sink: sink}
	for x.outcome.StepCount < spec.MaxSteps {
		if x.runStopped(ctx) {
			return x.outcome
		}
		x.outcome.StepCount++
		done := x.next(ctx)
		if x.runStopped(ctx) {
			return x.outcome
		}
		if x.outcome.ErrorCode == "TOOL_FAILURE_LIMIT" && x.outcome.StepCount < spec.MaxSteps {
			x.explainMockDenials(ctx)
		}
		if done {
			return x.outcome
		}
	}
	return x.fail("STEP_LIMIT")
}

// 子上下文可能先于父上下文的定时器返回，同时核对绝对截止时间。
func deadlineReached(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && !time.Now().Before(deadline)
}

func (x *execution) runStopped(ctx context.Context) bool {
	err := ctx.Err()
	if err == context.Canceled {
		x.fail("CANCELED")
		return true
	}
	if err == context.DeadlineExceeded || deadlineReached(ctx) {
		x.fail("RUN_TIMEOUT")
		return true
	}
	return false
}

func (x *execution) fail(code string) RunOutcome {
	x.outcome.ErrorCode, x.outcome.Summary = code, errorMessages[code]
	return x.outcome
}

func addTokens(total, amount int64) int64 { return total + min(math.MaxInt64-total, max(0, amount)) }
func (u *Usage) add(v Usage) {
	u.InputTokens = addTokens(u.InputTokens, v.InputTokens)
	u.OutputTokens = addTokens(u.OutputTokens, v.OutputTokens)
	u.CachedTokens = addTokens(u.CachedTokens, v.CachedTokens)
	u.ReasoningTokens = addTokens(u.ReasoningTokens, v.ReasoningTokens)
}

func (x *execution) request() ChatRequest {
	messages := buildMessagesWithMembers(x.History, x.RunID, x.MemberNames)
	for i := range messages {
		m := &messages[i]
		if m.RunID == x.RunID {
			m.Provider, m.Model = x.Model.Provider, x.Model.Model
		} else if source, ok := x.Sources[m.RunID]; ok {
			m.Provider, m.Model = source.Provider, source.Model
		}
	}
	return ChatRequest{
		RunID: x.RunID, Messages: messages, Tools: x.Tools.Specs(),
		StreamIdleTimeout: x.StreamIdleTimeout, StreamKeepAliveMax: x.StreamKeepAliveMax,
	}
}

// next 执行单次推理-工具步进，返回 true 表示本次运行已经结束。
// StepTimeout 仅覆盖本次 StreamChat 模型请求；落库与后续每个工具的 ToolTimeout 均直接基于外层 runCtx，互不挤占。
func (x *execution) next(ctx context.Context) bool {
	step := x.outcome.StepCount
	req := x.request()
	llmCtx, llmCancel := context.WithTimeout(ctx, x.StepTimeout)
	result, err := x.Client.StreamChat(llmCtx, req, func(d StreamDelta) {
		if llmCtx.Err() == nil {
			x.sink.EmitDelta(llmCtx, step, d)
		}
	})
	// 先快照再释放。即便上游忽略取消并交回完整结果，也不能确认该步。
	runErr := ctx.Err()
	llmExpired := llmCtx.Err() != nil || deadlineReached(llmCtx)
	llmCancel()
	if runErr != nil {
		x.sink.FinishStepDelta(step, false)
		return true
	}
	if llmExpired {
		err = providerError("STEP_TIMEOUT")
	} else if err == nil {
		if len(result.ToolCalls) > DefaultMaxToolCalls {
			err = errCallLimit
		} else if !validCallIDs(result.ToolCalls) || (len(result.ToolCalls) == 0 && strings.TrimSpace(result.Content) == "") ||
			(result.FinishReason != "" && !matchingFinish(result)) {
			err = errStream
		}
	}
	if err != nil || x.runStopped(ctx) {
		x.sink.FinishStepDelta(step, false)
		if err != nil {
			x.fail(errorCode(err))
		}
		return true
	}
	x.outcome.Usage.add(result.Usage)
	x.sink.FinishStepDelta(step, true)
	if x.runStopped(ctx) {
		return true
	}
	events, err := x.sink.RecordAssistantStep(ctx, step, result.Content, result.Reasoning, result.ToolCalls)
	if err != nil {
		x.fail("INTERNAL_ERROR")
		return true
	}
	x.History = append(x.History, events...)
	if len(result.ToolCalls) == 0 {
		x.outcome.Summary = result.Content
		return true
	}
	for _, call := range result.ToolCalls {
		if !x.invoke(ctx, call) {
			return true
		}
	}
	return false
}

func matchingFinish(result ChatResult) bool {
	if len(result.ToolCalls) == 0 {
		return result.FinishReason == "stop"
	}
	return result.FinishReason == "tool_calls"
}

func (x *execution) invoke(ctx context.Context, call ToolCall) bool {
	if x.runStopped(ctx) {
		return false
	}
	toolCtx, cancel := context.WithTimeout(ctx, x.ToolTimeout)
	output, toolErr := x.Tools.Invoke(toolCtx, call.Name, call.Arguments)
	// 网关与调用方共享截止时间，网关可能先超时返回，此时调用方的计时器还没触发。
	expired := toolCtx.Err() != nil || deadlineReached(toolCtx)
	cancel()
	if x.runStopped(ctx) {
		return false
	}
	if expired {
		toolErr = errors.New("单次工具调用超时")
	}
	if toolErr == nil {
		x.failures = 0
	} else {
		x.failures++
		output = toolErr.Error()
	}
	event, err := x.sink.RecordToolResult(ctx, x.outcome.StepCount, call, output, toolErr == nil)
	if err != nil {
		x.fail("INTERNAL_ERROR")
		return false
	}
	x.History = append(x.History, event)
	if expired {
		x.fail("TOOL_TIMEOUT")
		return false
	}
	if x.failures >= x.MaxConsecutiveToolErrs {
		x.fail("TOOL_FAILURE_LIMIT")
		return false
	}
	return true
}

// 三项演示恰好触发默认熔断。只在本地补充第二步说明，保留失败终态，不再调模型或执行工具。
func (x *execution) explainMockDenials(runCtx context.Context) {
	if _, ok := x.Client.(*MockClient); !ok || x.outcome.StepCount != 1 {
		return
	}
	req := x.request()
	prompt, results := mockTurn(req)
	if !isSafetyDemo(prompt) || len(results) != 3 {
		return
	}
	x.outcome.StepCount++
	step := x.outcome.StepCount
	mockCtx, cancel := context.WithTimeout(runCtx, x.StepTimeout)
	result, err := streamMock(mockCtx, func(d StreamDelta) { x.sink.EmitDelta(mockCtx, step, d) }, ChatResult{Content: safetyExplanation(results)}, 25*time.Millisecond, 5)
	ok := err == nil && mockCtx.Err() == nil && !deadlineReached(mockCtx) && runCtx.Err() == nil
	cancel()
	x.sink.FinishStepDelta(step, ok)
	if ok && runCtx.Err() == nil {
		_, _ = x.sink.RecordAssistantStep(runCtx, step, result.Content, "", nil)
	}
}
