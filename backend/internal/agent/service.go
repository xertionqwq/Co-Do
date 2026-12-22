package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type Service struct {
	store       *storage.Store
	files       FileManager
	broadcaster Broadcaster
	client      LLMClient
	opts        Options

	serviceCtx  context.Context
	stop        context.CancelFunc
	lifecycleMu sync.Mutex
	closing     bool
	deadline    time.Time
	starting    map[string]chan struct{} // 会话占位，提交后唤醒等待登记的取消请求
	activeRuns  map[string]context.CancelFunc
	wg          sync.WaitGroup
	closed      chan struct{}
	finishErr   error

	deltaMu    sync.Mutex
	nextWindow time.Time
	deltaSlots int
}

func NewService(store *storage.Store, files FileManager, broadcaster Broadcaster, client LLMClient, opts Options) *Service {
	if opts.MaxSteps <= 0 {
		opts.MaxSteps = DefaultMaxSteps
	}
	if opts.RunTimeout <= 0 {
		opts.RunTimeout = 3 * time.Minute
	}
	if opts.StepTimeout <= 0 {
		opts.StepTimeout = 60 * time.Second
	}
	if opts.ToolTimeout <= 0 {
		opts.ToolTimeout = 10 * time.Second
	}
	if opts.MaxConsecutiveToolErrs <= 0 {
		opts.MaxConsecutiveToolErrs = 3
	}
	if opts.DeltaFlushInterval <= 0 {
		opts.DeltaFlushInterval = 50 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{
		store: store, files: files, broadcaster: broadcaster, client: client, opts: opts,
		serviceCtx: ctx, stop: cancel, closed: make(chan struct{}),
		starting: make(map[string]chan struct{}), activeRuns: make(map[string]context.CancelFunc),
	}
}

func (s *Service) broadcast(kind string, payload any) {
	if s.broadcaster != nil {
		s.broadcaster.Broadcast(kind, payload)
	}
}

func (s *Service) broadcastEvent(e storage.AgentEventRecord) {
	s.broadcast("agent.event", map[string]any{"sessionId": e.SessionID, "runId": e.RunID, "event": e})
}

func (s *Service) broadcastFinish(res storage.FinishAgentRunResult) {
	if !res.Updated {
		return
	}
	s.broadcast("agent.run.finished", map[string]any{"sessionId": res.Run.SessionID, "run": res.Run})
	if res.SummaryMsg != nil {
		s.broadcast("message.created", map[string]any{"message": *res.SummaryMsg})
	}
}

// RecoverInterruptedRuns 只在取得服务端口、开始接单前调用。逐条事务已经提交的结果都要通知。
func (s *Service) RecoverInterruptedRuns(ctx context.Context) error {
	results, err := s.store.RecoverInterruptedAgentRuns(ctx, DefaultWorkspaceID, "")
	for _, res := range results {
		s.broadcastFinish(res)
	}
	return err
}

func (s *Service) ListSessions(ctx context.Context) ([]storage.AgentSessionRecord, error) {
	return s.store.ListAgentSessions(ctx, DefaultWorkspaceID)
}

func (s *Service) CreateSession(ctx context.Context, in CreateSessionInput) (storage.AgentSessionRecord, error) {
	if strings.TrimSpace(in.Operator) == "" {
		return storage.AgentSessionRecord{}, ErrInvalidOperator
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = "新 Agent 会话"
	}
	if !utf8.ValidString(title) || utf8.RuneCountInString(title) > 64 {
		return storage.AgentSessionRecord{}, ErrInvalidTitle
	}
	input := storage.CreateAgentSessionInput{
		WorkspaceID: DefaultWorkspaceID, Operator: in.Operator, Title: title, ChannelID: in.ChannelID,
	}
	if s.client != nil {
		input.Provider, input.Model = s.client.ProviderName(), s.client.ModelName()
	}
	session, err := s.store.CreateAgentSession(ctx, input)
	if err == nil {
		s.broadcast("agent.session.created", map[string]any{"session": session})
	}
	return session, err
}

func (s *Service) GetSessionDetail(ctx context.Context, sessionID string, afterEventID int64, limit int) (
	storage.AgentSessionRecord, []storage.AgentRunRecord, []storage.AgentEventRecord, bool, error,
) {
	return s.store.GetAgentSessionDetail(ctx, DefaultWorkspaceID, sessionID, afterEventID, limit)
}

// 只串行化同一会话的登记窗口。控制权校验和运行互斥仍由数据库事务裁决。
func (s *Service) reserve(ctx context.Context, sessionID string) error {
	for {
		s.lifecycleMu.Lock()
		if s.closing {
			s.lifecycleMu.Unlock()
			return ErrServiceClosing
		}
		pending := s.starting[sessionID]
		if pending == nil {
			s.starting[sessionID] = make(chan struct{})
			s.wg.Add(1)
			s.lifecycleMu.Unlock()
			return nil
		}
		s.lifecycleMu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
			return ctx.Err()
		case <-s.serviceCtx.Done():
			return ErrServiceClosing
		}
	}
}

func (s *Service) StartRun(ctx context.Context, in StartRunInput) (storage.AgentRunRecord, storage.AgentEventRecord, error) {
	var run storage.AgentRunRecord
	var event storage.AgentEventRecord
	if s.opts.RequireConfigured || s.client == nil {
		return run, event, ErrNotConfigured
	}
	if strings.TrimSpace(in.Operator) == "" {
		return run, event, ErrInvalidOperator
	}
	if strings.TrimSpace(in.Prompt) == "" || !utf8.ValidString(in.Prompt) || utf8.RuneCountInString(in.Prompt) > 4000 {
		return run, event, ErrInvalidPrompt
	}
	if err := s.reserve(ctx, in.SessionID); err != nil {
		return run, event, err
	}
	_, run, event, err := s.store.StartAgentRun(ctx, storage.StartAgentRunInput{
		WorkspaceID: DefaultWorkspaceID, SessionID: in.SessionID, Operator: in.Operator, Prompt: in.Prompt,
		Provider: s.client.ProviderName(), Model: s.client.ModelName(), MaxSteps: s.opts.MaxSteps,
	})

	s.lifecycleMu.Lock()
	close(s.starting[in.SessionID])
	delete(s.starting, in.SessionID)
	if err != nil {
		s.lifecycleMu.Unlock()
		s.wg.Done()
		return run, event, err
	}
	// 停机若发生在建库期间，派生出的上下文已取消，仍启动协程收尾。
	runCtx, cancel := context.WithTimeout(s.serviceCtx, s.opts.RunTimeout)
	s.activeRuns[run.ID] = cancel
	s.lifecycleMu.Unlock()

	s.broadcast("agent.run.started", map[string]any{"sessionId": run.SessionID, "run": run})
	s.broadcastEvent(event)
	go s.run(runCtx, run)
	return run, event, nil
}

func (s *Service) CancelRun(ctx context.Context, runID, operator string) (string, error) {
	if strings.TrimSpace(operator) == "" {
		return "", ErrInvalidOperator
	}
	sessionID, controller, status, err := s.store.GetAgentRunController(ctx, DefaultWorkspaceID, runID)
	if err != nil {
		return "", err
	}
	if controller != operator {
		return "", ErrNotSessionController
	}
	if status == "running" {
		s.lifecycleMu.Lock()
		// 事务可能刚提交，取消函数还没有登记。等待时必须释放生命周期锁。
		if pending := s.starting[sessionID]; pending != nil && s.activeRuns[runID] == nil {
			s.lifecycleMu.Unlock()
			select {
			case <-pending:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			s.lifecycleMu.Lock()
		}
		if cancel := s.activeRuns[runID]; cancel != nil {
			cancel()
		}
		s.lifecycleMu.Unlock()
	}
	return status, nil
}

// Close 先封住登记入口再等待，保证计数归零后不会再新增运行。
func (s *Service) Close(ctx context.Context) error {
	s.lifecycleMu.Lock()
	if !s.closing {
		s.closing = true
		s.deadline, _ = ctx.Deadline()
		s.stop()
		go func() {
			s.wg.Wait()
			close(s.closed)
		}()
	}
	s.lifecycleMu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closed:
		return s.finishErr
	}
}

// 每个运行只有这里可以决定终态。取消与终态决定共用一把锁，写库和广播均在锁外。
func (s *Service) run(ctx context.Context, run storage.AgentRunRecord) {
	defer s.wg.Done()
	task := execution{service: s, run: run}
	summary, err := task.loop(ctx)
	s.lifecycleMu.Lock()
	runErr := ctx.Err()
	cancel := s.activeRuns[run.ID]
	delete(s.activeRuns, run.ID)
	deadline := s.deadline
	s.lifecycleMu.Unlock()
	defer cancel()

	in := storage.FinishAgentRunInput{
		WorkspaceID: DefaultWorkspaceID, SessionID: run.SessionID, RunID: run.ID,
		StepCount: task.step, Status: "completed", Summary: runePrefix(strings.TrimSpace(summary), 200),
	}
	switch {
	case errors.Is(runErr, context.Canceled):
		in.Status, in.Summary = "canceled", "运行已取消"
	case errors.Is(runErr, context.DeadlineExceeded):
		in.Status, in.Summary = "failed", "运行总时长超时"
	case err != nil:
		in.Status, in.Summary = "failed", err.Error()
	}
	if in.Status == "failed" {
		in.ErrorMessage = in.Summary
	}

	budget := 2 * time.Second
	if !deadline.IsZero() {
		budget = min(budget, time.Until(deadline))
	}
	finishCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), budget)
	defer stop()
	res, err := s.store.FinishAgentRun(finishCtx, in)
	if err != nil {
		s.lifecycleMu.Lock()
		s.finishErr = errors.New("运行终态写入失败，需在下次启动时恢复")
		s.lifecycleMu.Unlock()
		return
	}
	s.broadcastFinish(res)
}
