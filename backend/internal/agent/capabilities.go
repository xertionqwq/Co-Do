package agent

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

// runAccess 封装单次 Run 的可信身份与可撤销生命周期句柄。
// 取消、停机或 Runner 返回时立即调用 revoke()，不等待数据库终态事务完成，堵住取消窗口内的迟到写入。
type runAccess struct {
	service *Service
	run     storage.AgentRunRecord
	runCtx  context.Context
	stop    context.CancelFunc
	revoked atomic.Bool
}

func (a *runAccess) revoke()    { a.revoked.Store(true); a.stop() }
func (a *runAccess) live() bool { return !a.revoked.Load() && a.runCtx.Err() == nil }

// 调用者只能缩短期限。以运行上下文为父级，取消运行会同步传递到写入点。
func (a *runAccess) operation(caller context.Context) (context.Context, context.CancelFunc) {
	var ctx context.Context
	var cancel context.CancelFunc
	if deadline, ok := caller.Deadline(); ok {
		ctx, cancel = context.WithDeadline(a.runCtx, deadline)
	} else {
		ctx, cancel = context.WithCancel(a.runCtx)
	}
	stop := context.AfterFunc(caller, cancel)
	if !a.live() || caller.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}

type runTools struct {
	access *runAccess
	specs  []ToolSpec
}

func (g *runTools) Specs() []ToolSpec {
	if !g.access.live() {
		return nil
	}
	out := make([]ToolSpec, len(g.specs))
	for i, s := range g.specs {
		out[i] = s
		out[i].Parameters = append([]byte(nil), s.Parameters...)
	}
	return out
}

func (g *runTools) Invoke(caller context.Context, name, args string) (string, error) {
	return g.invoke(caller, name, args, &toolTrace{state: &g.access.service.reads, session: g.access.run.SessionID})
}

// 每步持有一份独立的可见集合，不把新落库事件加入本步的集合。
type stepInvoker func(context.Context, ToolCall) (string, error, *toolTrace)

func (g *runTools) forStep(ids visibleEventIDs) stepInvoker {
	g.access.service.reads.retainVisible(g.access.run.SessionID, ids)
	return func(ctx context.Context, call ToolCall) (string, error, *toolTrace) {
		t := &toolTrace{state: &g.access.service.reads, session: g.access.run.SessionID, visible: ids}
		output, err := g.invoke(ctx, call.Name, call.Arguments, t)
		return output, err, t
	}
}

func (g *runTools) invoke(caller context.Context, name, args string, trace *toolTrace) (string, error) {
	a := g.access
	ctx, cancel := a.operation(caller)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	for _, spec := range g.specs {
		if spec.Name == name {
			return a.service.execute(ctx, a.run.SessionID, a.run.ID, a.run.TriggeredBy, ToolCall{Name: name, Arguments: args}, trace)
		}
	}
	return "", errors.New("禁止调用未授权的工具")
}

type runSink struct {
	access   *runAccess
	mu       sync.Mutex
	buffer   *deltaBuffer
	finished int
}

func (s *runSink) EmitDelta(ctx context.Context, step int, d StreamDelta) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.access
	if !a.live() || ctx.Err() != nil || step <= s.finished {
		return
	}
	if s.buffer == nil {
		s.buffer = &deltaBuffer{access: a, ctx: a.runCtx, step: step}
	}
	if step == s.buffer.step {
		s.buffer.add(ctx, d)
	}
}

func (s *runSink) FinishStepDelta(step int, flush bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.buffer != nil && s.buffer.step == step {
		s.buffer.close(flush && s.access.live())
		s.buffer = nil
	}
	s.finished = max(s.finished, step)
}

func (a *runAccess) event(step int) storage.AppendAgentEventInput {
	return storage.AppendAgentEventInput{WorkspaceID: DefaultWorkspaceID, SessionID: a.run.SessionID, RunID: a.run.ID, ActorID: "agent", Step: step}
}

func (s *runSink) RecordAssistantStep(caller context.Context, step int, content, reasoning string, calls []ToolCall) ([]storage.AgentEventRecord, error) {
	a := s.access
	ctx, cancel := a.operation(caller)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	in := a.event(step)
	in.Content, in.Reasoning = content, reasoning
	events, err := a.service.store.AppendAssistantStep(ctx, in, calls)
	if err != nil {
		return nil, err
	}
	// 事务已提交，即使广播途中撤销运行，也要按序发完整批审计事件。
	for _, e := range events {
		a.service.broadcastEvent(e)
	}
	return events, nil
}

func (s *runSink) RecordToolResult(caller context.Context, step int, call ToolCall, output string, ok bool) (storage.AgentEventRecord, error) {
	a := s.access
	ctx, cancel := a.operation(caller)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return storage.AgentEventRecord{}, err
	}
	in := a.event(step)
	in.Role, in.Kind, in.ToolCallID, in.ToolName, in.Content, in.ToolOK = "tool", "tool_result", call.ID, call.Name, output, ok
	e, err := a.service.store.AppendAgentEvent(ctx, in)
	if err == nil {
		a.service.broadcastEvent(e)
	}
	return e, err
}

// RecordCompaction 共享运行撤销守卫，不进入流式缓冲，也不占用推理步。
func (s *runSink) RecordCompaction(caller context.Context, content, metaJSON string) (storage.AgentEventRecord, error) {
	a := s.access
	ctx, cancel := a.operation(caller)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return storage.AgentEventRecord{}, err
	}
	in := a.event(0)
	in.Kind, in.Role, in.Content, in.ToolArgsJSON = "compaction_summary", "system", content, metaJSON
	e, err := a.service.store.AppendAgentEvent(ctx, in)
	if err == nil {
		a.service.broadcastEvent(e)
	}
	return e, err
}
