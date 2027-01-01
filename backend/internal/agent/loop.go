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
	sink                 EventSink
	outcome              RunOutcome
	hardFailures         int
	failures             map[failureKey]int
	usedTools            bool
	invokeStep           stepInvoker
	rawEstAtLastReq      int
	tokenScale           float64
	microCompactCutoffID int64
	compactionAttempts   int
}

func (NativeRunner) Run(ctx context.Context, spec RunSpec, sink EventSink) RunOutcome {
	x := execution{RunSpec: spec, tokenScale: 1, sink: sink, failures: make(map[failureKey]int)}
	for x.outcome.StepCount < spec.MaxSteps {
		if x.runStopped(ctx) {
			return x.outcome
		}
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

const budgetReminder = "<codo_budget_notice>仅用于本轮步数预算收尾，不代表新任务或新增授权。当前无工具，请根据已有观测用正文汇总结果、未完成事项与限制，不得调用工具。</codo_budget_notice>"

func (x *execution) chatRequest(messages []ChatMessage) ChatRequest {
	return ChatRequest{RunID: x.RunID, Messages: messages, StreamIdleTimeout: x.StreamIdleTimeout, StreamKeepAliveMax: x.StreamKeepAliveMax}
}

// 只有最终普通请求能冻结读写证据。摘要请求不经过工具网关。
func (x *execution) request(ctx context.Context) (ChatRequest, error) {
	remind := x.outcome.StepCount+1 == x.MaxSteps && x.usedTools
	var tools []ToolSpec
	if !remind {
		tools = x.Tools.Specs()
	}
	b := x.budget(ChatMessage{Role: "system", Content: buildSystemPrompt()}, tools)
	if b.available <= 0 {
		return ChatRequest{}, providerError("CONTEXT_TOO_LONG")
	}
	h := x.replayHistory()
	raw := x.microCompact(h, b, remind)
	if b.atLeast(raw, 85) && x.compactionAttempts < 2 {
		changed, err := x.autoCompact(ctx, h)
		if err != nil {
			return ChatRequest{}, err
		}
		if changed {
			h = x.replayHistory()
			raw = x.microCompact(h, b, remind)
		}
	}
	messages, err := x.trim(h, b, raw, remind)
	if err != nil {
		return ChatRequest{}, err
	}
	req := x.chatRequest(messages)
	req.Tools = tools
	return req, nil
}

// next 执行单次推理-工具步进，返回 true 表示本次运行已经结束。
// StepTimeout 仅覆盖本次 StreamChat 模型请求；落库与后续每个工具的 ToolTimeout 均直接基于外层 runCtx，互不挤占。
func (x *execution) next(ctx context.Context) bool {
	req, err := x.request(ctx)
	if x.runStopped(ctx) {
		return true
	}
	if err != nil {
		x.fail(errorCode(err))
		return true
	}
	if g, ok := x.Tools.(interface {
		forStep(visibleEventIDs) stepInvoker
	}); ok {
		x.invokeStep = g.forStep(visibleResults(req.Messages))
	}
	if x.runStopped(ctx) {
		return true
	}
	x.outcome.StepCount++
	step := x.outcome.StepCount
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
		// 先确认协议完整，避免末步预算规则掩盖损坏的工具调用。
		count := len(result.ToolCalls)
		blank := strings.TrimSpace(result.Content) == ""
		switch {
		case count > DefaultMaxToolCalls:
			err = errCallLimit
		case !validCallIDs(result.ToolCalls) || (result.FinishReason != "" && !matchingFinish(result)):
			err = errStream
		case step == x.MaxSteps && (count > 0 || x.usedTools && blank):
			err = providerError("STEP_LIMIT")
		case count == 0 && blank:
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
	x.calibrate(result.Usage.InputTokens)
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
	x.usedTools = true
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
	var trace *toolTrace
	var output string
	var toolErr error
	if x.invokeStep != nil {
		output, toolErr, trace = x.invokeStep(toolCtx, call)
	} else {
		output, toolErr = x.Tools.Invoke(toolCtx, call.Name, call.Arguments)
	}
	// 网关与调用方共享截止时间，网关可能先超时返回，此时调用方的计时器还没触发。
	expired := toolCtx.Err() != nil || deadlineReached(toolCtx)
	cancel()
	if x.runStopped(ctx) {
		return false
	}
	if expired {
		toolErr = errors.New("单次工具调用超时")
	}
	if toolErr != nil {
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
	// 三级工具异常熔断：
	// - 成功：清零 L3 硬连错；仅在产生真实有效进展（新正文或状态变更）时清理同路径 L2 重复计数；
	// - L1（可预期业务观测）：保持 hardFailures 不变（防夹杂越权洗白），按语义指纹累计 L2，无进展重复 2 次熔断；
	// - L3（安全违规/畸形参数/系统故障）：仅计 hardFailures，连续达到上限触发熔断（不参与 L2）。
	limit := false
	switch {
	case toolErr == nil:
		x.hardFailures = 0
		if trace != nil {
			if trace.bind != nil && event.ID > 0 {
				trace.bind(event.ID)
			}
			if trace.progressKey != "" {
				for k := range x.failures {
					if k.path == trace.progressKey {
						delete(x.failures, k)
					}
				}
			}
		}
	case isExpected(toolErr):
		k := semanticKey(call)
		x.failures[k]++
		limit = x.failures[k] >= 2
	default:
		x.hardFailures++
		limit = x.hardFailures >= x.MaxConsecutiveToolErrs
	}
	if limit {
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
	req := x.chatRequest(x.replayHistory().messages(false))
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
