package agent

import (
	"context"
	"errors"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type execution struct {
	service     *Service
	run         storage.AgentRunRecord
	events      []storage.AgentEventRecord
	memberNames map[string]string
	step        int
	failures    int
}

var errToolFuse = errors.New("连续工具调用失败，已熔断")

func (x *execution) loop(ctx context.Context) (string, error) {
	s := x.service
	events, err := s.store.ListAgentSessionEvents(ctx, DefaultWorkspaceID, x.run.SessionID)
	if err != nil {
		return "", errors.New("读取会话历史失败")
	}
	x.events = events
	x.memberNames = s.loadMemberNames(ctx)
	for x.step < x.run.MaxSteps {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		x.step++
		stepCtx, cancel := context.WithTimeout(ctx, s.opts.StepTimeout)
		result, err := x.next(stepCtx)
		expired := stepCtx.Err() != nil
		cancel()
		if expired {
			return "", errors.New("单步运行超时")
		}
		if err != nil {
			if errors.Is(err, errToolFuse) && x.step < x.run.MaxSteps {
				x.explainMockDenials(ctx)
			}
			return "", err
		}
		if len(result.ToolCalls) == 0 {
			return result.Content, nil
		}
	}
	return "", errors.New("已达到最大步数上限")
}

func (x *execution) next(ctx context.Context) (ChatResult, error) {
	s := x.service
	req := ChatRequest{RunID: x.run.ID, Messages: buildMessagesWithMembers(x.events, x.run.ID, x.memberNames)}
	if ctx.Err() != nil {
		return ChatResult{}, ctx.Err()
	}
	buf := deltaBuffer{task: x, ctx: ctx}
	result, err := s.client.StreamChat(ctx, req, buf.add)
	buf.close()
	if ctx.Err() != nil {
		return ChatResult{}, ctx.Err()
	}
	if err != nil {
		// 内置客户端的错误已脱敏，其他适配器的底层错误不进入审计记录。
		if _, ok := s.client.(*DeepSeekClient); ok {
			return ChatResult{}, err
		}
		return ChatResult{}, errors.New("模型调用失败")
	}
	if len(result.ToolCalls) > DefaultMaxToolCalls {
		return ChatResult{}, errCallLimit
	}
	if !validCallIDs(result.ToolCalls) || (len(result.ToolCalls) == 0 && strings.TrimSpace(result.Content) == "") ||
		(result.FinishReason != "" && !matchingFinish(result)) {
		return ChatResult{}, errStream
	}
	if err := x.assistant(ctx, result); err != nil {
		return ChatResult{}, err
	}
	// 先完整记录调用集合。若中途取消，重建时不会误把前几个结果当作完整的一轮。
	for _, call := range result.ToolCalls {
		err := x.record(ctx, storage.AppendAgentEventInput{
			Kind: "tool_call", Role: "assistant", ToolCallID: call.ID, ToolName: call.Name,
			ToolArgsJSON: call.Arguments, ToolOK: true,
		})
		if err != nil {
			return ChatResult{}, err
		}
	}
	for _, call := range result.ToolCalls {
		if err := x.invoke(ctx, call); err != nil {
			return ChatResult{}, err
		}
	}
	return result, nil
}

func matchingFinish(result ChatResult) bool {
	if len(result.ToolCalls) == 0 {
		return result.FinishReason == "stop"
	}
	return result.FinishReason == "tool_calls"
}

func (x *execution) assistant(ctx context.Context, result ChatResult) error {
	return x.record(ctx, storage.AppendAgentEventInput{
		Kind: "assistant_message", Role: "assistant", Content: result.Content, Reasoning: result.Reasoning, ToolOK: true,
	})
}

func (x *execution) record(ctx context.Context, in storage.AppendAgentEventInput) error {
	in.WorkspaceID, in.SessionID, in.RunID = DefaultWorkspaceID, x.run.SessionID, x.run.ID
	in.ActorID, in.Step = "agent", x.step
	e, err := x.service.store.AppendAgentEvent(ctx, in)
	if err != nil {
		return errors.New("保存运行事件失败")
	}
	x.events = append(x.events, e)
	x.service.broadcastEvent(e)
	return nil
}

func (x *execution) invoke(ctx context.Context, call ToolCall) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	opts := x.service.opts
	toolCtx, cancel := context.WithTimeout(ctx, opts.ToolTimeout)
	output, toolErr := x.service.executeTool(toolCtx, x.run.SessionID, x.run.ID, x.run.TriggeredBy, call)
	expired := toolCtx.Err() != nil
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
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
	err := x.record(ctx, storage.AppendAgentEventInput{
		Kind: "tool_result", Role: "tool", ToolCallID: call.ID, ToolName: call.Name,
		Content: output, ToolOK: toolErr == nil,
	})
	if err != nil {
		return err
	}
	if expired {
		return toolErr
	}
	if x.failures >= opts.MaxConsecutiveToolErrs {
		return errToolFuse
	}
	return nil
}
