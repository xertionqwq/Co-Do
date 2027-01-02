package agent

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

var ErrInvalidFocus = errors.New("压缩重点必须是合法 UTF-8 文本且不能超过 500 个字符")

type CompactSessionInput struct {
	SessionID string `json:"-"`
	Operator  string `json:"operator"`
	Focus     string `json:"focus"`
}

type CompactSessionResult struct {
	Compacted bool                       `json:"compacted"`
	Session   storage.AgentSessionRecord `json:"session"`
	Run       *storage.AgentRunRecord    `json:"run,omitempty"`
	Event     *storage.AgentEventRecord  `json:"event,omitempty"`
	Message   string                     `json:"message"`
}

// StepTimeout 供同步 HTTP 请求设置覆盖模型调用和终态写入的响应期限。
func (s *Service) StepTimeout() time.Duration { return s.opts.StepTimeout }

// CompactSession 只在有新增闭合历史时取得独占运行资格。登记完成立即解除启动占位，
// 慢速模型调用期间由数据库运行锁排他，取消请求不必排队等摘要返回。
func (s *Service) CompactSession(ctx context.Context, in CompactSessionInput) (CompactSessionResult, error) {
	var out CompactSessionResult
	if s.isClosing() {
		return out, ErrServiceClosing
	}
	in.Operator = strings.TrimSpace(in.Operator)
	if in.Operator == "" {
		return out, ErrInvalidOperator
	}
	if !validFocus(in.Focus) {
		return out, ErrInvalidFocus
	}
	if err := s.reserve(ctx, in.SessionID); err != nil {
		return out, err
	}
	defer s.wg.Done()
	starting := true
	defer func() {
		if starting {
			s.releaseStarting(in.SessionID)
		}
	}()

	// 客户端断连与服务停机都能中断快照读取和摘要请求。终态写入独立于这两个信号。
	caller, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.serviceCtx, cancel)
	defer stop()
	var x execution
	var h replay
	var run storage.AgentRunRecord
	for attempt := 0; attempt < 2; attempt++ {
		snapshot, history, sources, err := s.store.AgentCompactionHistory(caller, DefaultWorkspaceID, in.SessionID, in.Operator)
		if err != nil {
			return out, err
		}
		x = execution{RunSpec: RunSpec{History: history, Sources: sources, MemberNames: s.loadMemberNames(caller),
			StepTimeout: s.opts.StepTimeout, StreamIdleTimeout: s.opts.StreamIdleTimeout, StreamKeepAliveMax: s.opts.StreamKeepAliveMax}, tokenScale: 1}
		h = x.replayHistory()
		if len(h.rounds) == 0 {
			return CompactSessionResult{Session: snapshot, Message: "没有需要压缩的新历史"}, nil
		}
		if s.opts.RequireConfigured {
			return out, ErrNotConfigured
		}
		model, err := s.resolveSnapshot(snapshot)
		if err != nil {
			return out, err
		}
		x.Model, x.Client = model.Profile, model.Client
		out.Session, run, err = s.store.StartAgentCompactionRun(caller, storage.StartAgentRunInput{
			WorkspaceID: DefaultWorkspaceID, SessionID: in.SessionID, Operator: in.Operator,
			ExpectedRevision: snapshot.Revision, ExpectedProvider: snapshot.Provider, ExpectedModel: snapshot.Model, CredentialRef: x.Model.CredentialRef,
		})
		if errors.Is(err, ErrSnapshotChanged) && attempt == 0 {
			continue
		}
		if err != nil {
			return out, err
		}
		break
	}
	x.RunID = run.ID
	runCtx, stopRun := context.WithTimeout(caller, s.opts.RunTimeout)
	s.lifecycleMu.Lock()
	s.activeRuns[run.ID] = &activeRun{cancel: stopRun}
	if s.closing {
		stopRun()
	}
	s.lifecycleMu.Unlock()
	s.releaseStarting(in.SessionID)
	starting = false
	s.broadcast("agent.run.started", map[string]any{"sessionId": run.SessionID, "session": out.Session, "run": run})

	plan := x.planSummary(h, "manual", in.Focus)
	body, err := x.summarize(runCtx, plan)
	var anchor *storage.AppendAgentEventInput
	if err != nil {
		x.fail(errorCode(err))
	} else {
		x.outcome.Summary = "已整理会话上下文"
		anchor = &storage.AppendAgentEventInput{Content: body, ToolArgsJSON: plan.metaJSON()}
	}
	res, err := s.finishRun(runCtx, run, x.outcome, anchor)
	if err != nil {
		return out, err
	}
	if !res.Updated || res.Session == nil {
		return out, providerError("INTERNAL_ERROR")
	}
	out.Session, out.Run, out.Event, out.Message = *res.Session, &res.Run, res.CompactionEvent, res.Run.Summary
	if res.Run.Status != "completed" {
		return out, providerError(res.Run.ErrorCode)
	}
	if out.Event == nil {
		return out, providerError("INTERNAL_ERROR")
	}
	out.Compacted = true
	return out, nil
}

// UnmarshalJSON 在标准解码器替换非法 UTF-8 或孤立代理项之前拒绝原始输入。
func (in *CompactSessionInput) UnmarshalJSON(raw []byte) error {
	var fields struct {
		Operator string `json:"operator"`
		Focus    string `json:"focus"`
	}
	if !decodeArgs(string(raw), &fields) {
		return ErrInvalidFocus
	}
	in.Operator, in.Focus = fields.Operator, fields.Focus
	return nil
}
