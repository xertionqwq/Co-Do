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

// context 只记首个取消原因。总预算先到期时，仍须记住终态裁决前已受理的人工取消。
type activeRun struct {
	cancel          context.CancelFunc
	cancelRequested bool // 由 lifecycleMu 保护
}

type Service struct {
	reads       readFileState
	store       *storage.Store
	files       FileManager
	broadcaster Broadcaster
	resolver    ModelResolver
	runner      Runner
	opts        Options

	serviceCtx  context.Context
	stop        context.CancelFunc
	lifecycleMu sync.Mutex
	closing     bool
	deadline    time.Time
	starting    map[string]chan struct{} // 会话占位，提交后唤醒等待登记的取消请求
	activeRuns  map[string]*activeRun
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
		opts.RunTimeout = DefaultRunTimeout
	}
	if opts.StepTimeout <= 0 {
		opts.StepTimeout = DefaultStepTimeout
	}
	if opts.ToolTimeout <= 0 {
		opts.ToolTimeout = DefaultToolTimeout
	}
	opts.StreamIdleTimeout, opts.StreamKeepAliveMax = normalizeStreamTimeouts(opts.StreamIdleTimeout, opts.StreamKeepAliveMax)
	if opts.MaxConsecutiveToolErrs <= 0 {
		opts.MaxConsecutiveToolErrs = 3
	}
	if opts.DeltaFlushInterval <= 0 {
		opts.DeltaFlushInterval = 50 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	// 若调用方未显式注入离线复核回调，自动复用支持 Presence 快照的实时总线。
	if opts.CheckOfflineTakeover == nil {
		if checker, ok := broadcaster.(interface {
			CheckOfflineTakeover(controllerID, requesterID string) storage.OfflineTakeoverState
		}); ok {
			opts.CheckOfflineTakeover = checker.CheckOfflineTakeover
		}
	}
	if opts.Resolver == nil {
		opts.Resolver = legacyResolver(client, opts.RequireConfigured)
	}
	if opts.Runner == nil {
		opts.Runner = NativeRunner{}
	}
	return &Service{
		store: store, files: files, broadcaster: broadcaster, resolver: opts.Resolver, runner: opts.Runner, opts: opts,
		serviceCtx: ctx, stop: cancel, closed: make(chan struct{}),
		starting: make(map[string]chan struct{}), activeRuns: make(map[string]*activeRun),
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

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func (s *Service) broadcastHandoff(session storage.AgentSessionRecord, handoff storage.AgentHandoffRecord, supersededIDs, supersededRequesters []string, summaryMsg *storage.MessageRecord) {
	s.broadcast("agent.handoff.updated", map[string]any{
		"sessionId":            session.ID,
		"session":              session,
		"handoff":              handoff,
		"supersededIds":        nonNilStrings(supersededIDs),
		"supersededRequesters": nonNilStrings(supersededRequesters),
	})
	if summaryMsg != nil {
		s.broadcast("message.created", map[string]any{"message": *summaryMsg})
	}
}

func (s *Service) broadcastFinish(res storage.FinishAgentRunResult) {
	if !res.Updated {
		return
	}
	if res.CompactionEvent != nil {
		s.broadcastEvent(*res.CompactionEvent)
	}
	payload := map[string]any{"sessionId": res.Run.SessionID, "run": res.Run}
	if res.Session != nil {
		payload["session"] = *res.Session
	}
	s.broadcast("agent.run.finished", payload)
	if res.SummaryMsg != nil {
		s.broadcast("message.created", map[string]any{"message": *res.SummaryMsg})
	}
	if res.AppliedHandoff != nil && res.Session != nil {
		s.broadcastHandoff(*res.Session, *res.AppliedHandoff, res.SupersededIDs, res.SupersededRequesters, res.HandoffSummaryMsg)
	}
}

func (s *Service) loadMemberNames(ctx context.Context) map[string]string {
	_, members, err := s.store.GetDefaultWorkspace(ctx)
	if err != nil {
		return nil
	}
	names := make(map[string]string, len(members))
	for _, m := range members {
		names[m.ID] = m.Name
	}
	return names
}

func (s *Service) isClosing() bool {
	s.lifecycleMu.Lock()
	closing := s.closing
	s.lifecycleMu.Unlock()
	return closing
}

// RecoverInterruptedRuns 只在取得服务端口、开始接单前调用。逐条事务已经提交的结果都要通知。
func (s *Service) RecoverInterruptedRuns(ctx context.Context) error {
	results, err := s.store.RecoverInterruptedAgentRuns(ctx, DefaultWorkspaceID, "")
	for _, res := range results {
		s.broadcastFinish(res)
	}
	return err
}

func (s *Service) ListSessions(ctx context.Context, scope string) ([]storage.AgentSessionRecord, error) {
	return s.store.ListAgentSessions(ctx, DefaultWorkspaceID, scope)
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
	model := s.resolver.DefaultModel()
	input.Provider, input.Model = model.Provider, model.Model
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

func (s *Service) GetSessionDetailWithHandoffs(ctx context.Context, sessionID string, afterEventID int64, limit int) (
	storage.AgentSessionRecord, []storage.AgentRunRecord, []storage.AgentEventRecord, []storage.AgentHandoffRecord, bool, error,
) {
	return s.store.GetAgentSessionDetailWithHandoffs(ctx, DefaultWorkspaceID, sessionID, afterEventID, limit)
}

func (s *Service) CreateHandoffRequest(ctx context.Context, in CreateHandoffRequestInput) (storage.AgentSessionRecord, storage.AgentHandoffRecord, error) {
	if s.isClosing() {
		return storage.AgentSessionRecord{}, storage.AgentHandoffRecord{}, ErrServiceClosing
	}
	if strings.TrimSpace(in.Operator) == "" {
		return storage.AgentSessionRecord{}, storage.AgentHandoffRecord{}, ErrInvalidOperator
	}
	sess, handoff, err := s.store.CreateHandoffRequest(ctx, storage.CreateHandoffRequestInput{
		WorkspaceID: DefaultWorkspaceID,
		SessionID:   in.SessionID,
		Operator:    in.Operator,
		Reason:      in.Reason,
	})
	if err == nil {
		s.broadcastHandoff(sess, handoff, nil, nil, nil)
	}
	return sess, handoff, err
}

func (s *Service) ResolveHandoffRequest(ctx context.Context, in ResolveHandoffRequestInput) (storage.HandoffMutationResult, error) {
	if s.isClosing() {
		return storage.HandoffMutationResult{}, ErrServiceClosing
	}
	if strings.TrimSpace(in.Operator) == "" {
		return storage.HandoffMutationResult{}, ErrInvalidOperator
	}
	res, err := s.store.ResolveHandoffRequest(ctx, storage.ResolveHandoffRequestInput{
		WorkspaceID: DefaultWorkspaceID,
		SessionID:   in.SessionID,
		RequestID:   in.RequestID,
		Operator:    in.Operator,
		Action:      in.Action,
	})
	if err == nil {
		res.SupersededIDs = nonNilStrings(res.SupersededIDs)
		res.SupersededRequesters = nonNilStrings(res.SupersededRequesters)
		s.broadcastHandoff(res.Session, res.Handoff, res.SupersededIDs, res.SupersededRequesters, res.SummaryMsg)
	}
	return res, err
}

func (s *Service) DirectHandoff(ctx context.Context, in DirectHandoffInput) (storage.HandoffMutationResult, error) {
	if s.isClosing() {
		return storage.HandoffMutationResult{}, ErrServiceClosing
	}
	if strings.TrimSpace(in.Operator) == "" {
		return storage.HandoffMutationResult{}, ErrInvalidOperator
	}
	res, err := s.store.DirectHandoff(ctx, storage.DirectHandoffInput{
		WorkspaceID:          DefaultWorkspaceID,
		SessionID:            in.SessionID,
		Operator:             in.Operator,
		Mode:                 in.Mode,
		TargetMemberID:       in.TargetMemberID,
		Reason:               in.Reason,
		CheckOfflineTakeover: s.opts.CheckOfflineTakeover,
	})
	if err == nil {
		res.SupersededIDs = nonNilStrings(res.SupersededIDs)
		res.SupersededRequesters = nonNilStrings(res.SupersededRequesters)
		s.broadcastHandoff(res.Session, res.Handoff, res.SupersededIDs, res.SupersededRequesters, res.SummaryMsg)
	}
	return res, err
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

func (s *Service) releaseStarting(id string) {
	s.lifecycleMu.Lock()
	close(s.starting[id])
	delete(s.starting, id)
	s.lifecycleMu.Unlock()
}

func (s *Service) resolveSnapshot(snapshot storage.AgentSessionRecord) (ResolvedModel, error) {
	model, err := s.resolver.Resolve(snapshot.Provider, snapshot.Model)
	if err != nil || model.Client == nil || model.Profile.Provider != snapshot.Provider || model.Profile.Model != snapshot.Model ||
		model.Client.ProviderName() != snapshot.Provider || model.Client.ModelName() != snapshot.Model {
		return ResolvedModel{}, ErrNotConfigured
	}
	return model, nil
}

func (s *Service) StartRun(ctx context.Context, in StartRunInput) (storage.AgentRunRecord, storage.AgentEventRecord, error) {
	var run storage.AgentRunRecord
	var event storage.AgentEventRecord
	if strings.TrimSpace(in.Operator) == "" {
		return run, event, ErrInvalidOperator
	}
	if strings.TrimSpace(in.Prompt) == "" || !utf8.ValidString(in.Prompt) || utf8.RuneCountInString(in.Prompt) > 4000 {
		return run, event, ErrInvalidPrompt
	}
	if err := s.reserve(ctx, in.SessionID); err != nil {
		return run, event, err
	}
	transferred := false
	defer func() {
		s.releaseStarting(in.SessionID)
		if !transferred {
			s.wg.Done()
		}
	}()

	var session storage.AgentSessionRecord
	var model ResolvedModel
	for attempt := 0; attempt < 2; attempt++ {
		snapshot, err := s.store.GetAgentSession(ctx, DefaultWorkspaceID, in.SessionID)
		if err != nil {
			return run, event, err
		}
		if snapshot.ArchivedAt != "" {
			return run, event, ErrSessionArchived
		}
		if s.opts.RequireConfigured {
			return run, event, ErrNotConfigured
		}
		// 活跃运行已占用会话时，控制者无需等待下一次模型解析。事务仍会再次校验。
		if snapshot.Status == "running" && snapshot.ControllerID == in.Operator && snapshot.ScheduledHandoffTo == "" {
			return run, event, ErrRunInProgress
		}
		// SQLite 只有一条连接。先释放查询，再解析模型，入库时复核同一快照。
		model, err = s.resolveSnapshot(snapshot)
		if err != nil {
			return run, event, err
		}
		session, run, event, err = s.store.StartAgentRun(ctx, storage.StartAgentRunInput{
			WorkspaceID: DefaultWorkspaceID, SessionID: in.SessionID, Operator: in.Operator, Prompt: in.Prompt, MaxSteps: s.opts.MaxSteps,
			ExpectedRevision: snapshot.Revision, ExpectedProvider: snapshot.Provider, ExpectedModel: snapshot.Model, CredentialRef: model.Profile.CredentialRef,
		})
		if errors.Is(err, ErrSnapshotChanged) && attempt == 0 {
			continue
		}
		if err != nil {
			return run, event, err
		}
		break
	}

	s.lifecycleMu.Lock()
	runCtx, cancel := context.WithTimeout(s.serviceCtx, s.opts.RunTimeout)
	accessCtx, revoke := context.WithCancel(runCtx)
	access := &runAccess{service: s, run: run, runCtx: accessCtx, stop: revoke}
	s.activeRuns[run.ID] = &activeRun{cancel: func() { access.revoke(); cancel() }}
	s.lifecycleMu.Unlock()

	s.broadcast("agent.run.started", map[string]any{"sessionId": run.SessionID, "session": session, "run": run})
	s.broadcastEvent(event)
	transferred = true
	go s.run(runCtx, access, model)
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
		if active := s.activeRuns[runID]; active != nil {
			active.cancelRequested = true
			active.cancel()
			s.lifecycleMu.Unlock()
		} else {
			s.lifecycleMu.Unlock()
			_, _, status, err = s.store.GetAgentRunController(ctx, DefaultWorkspaceID, runID)
			return status, err
		}
	}
	return status, nil
}

// Close 先封住登记入口再等待，保证计数归零后不会再新增运行。
func (s *Service) Close(ctx context.Context) error {
	s.lifecycleMu.Lock()
	if !s.closing {
		s.closing = true
		s.deadline, _ = ctx.Deadline()
		for _, active := range s.activeRuns {
			active.cancel()
		}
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

// 普通运行由引擎驱动，返回后先撤销所有能力再裁决终态。
func (s *Service) run(ctx context.Context, access *runAccess, model ResolvedModel) {
	defer s.wg.Done()
	run := access.run
	history, sources, err := s.store.AgentHistory(ctx, DefaultWorkspaceID, run.SessionID)
	outcome := RunOutcome{ErrorCode: "INTERNAL_ERROR"}
	if err == nil && ctx.Err() == nil {
		spec := RunSpec{WorkspaceID: DefaultWorkspaceID, SessionID: run.SessionID, RunID: run.ID, TriggeredBy: run.TriggeredBy,
			Model: model.Profile, Client: model.Client, History: history, Sources: sources, MemberNames: s.loadMemberNames(ctx),
			Tools: &runTools{access: access, specs: fileTools()}, RunTimeout: s.opts.RunTimeout, StepTimeout: s.opts.StepTimeout,
			StreamIdleTimeout: s.opts.StreamIdleTimeout, StreamKeepAliveMax: s.opts.StreamKeepAliveMax,
			ToolTimeout: s.opts.ToolTimeout, MaxSteps: run.MaxSteps, MaxConsecutiveToolErrs: s.opts.MaxConsecutiveToolErrs}
		outcome = s.runner.Run(ctx, spec, &runSink{access: access})
	}
	access.revoke()
	_, _ = s.finishRun(ctx, run, outcome, nil)
}

// 普通任务与手动压缩共享唯一终态裁决。取消与终态决定共用一把锁，写库和广播均在锁外。
func (s *Service) finishRun(ctx context.Context, run storage.AgentRunRecord, outcome RunOutcome, anchor *storage.AppendAgentEventInput) (storage.FinishAgentRunResult, error) {
	s.lifecycleMu.Lock()
	active := s.activeRuns[run.ID]
	runErr := ctx.Err()
	closing := s.closing
	if active.cancelRequested || closing {
		runErr = context.Canceled
	} else if runErr == nil && deadlineReached(ctx) {
		runErr = context.DeadlineExceeded
	}
	delete(s.activeRuns, run.ID)
	deadline := s.deadline
	s.lifecycleMu.Unlock()
	defer active.cancel()

	in := storage.FinishAgentRunInput{
		WorkspaceID: DefaultWorkspaceID, SessionID: run.SessionID, RunID: run.ID,
		StepCount: outcome.StepCount, Status: "completed", Summary: runePrefix(strings.TrimSpace(outcome.Summary), 200), ErrorCode: outcome.ErrorCode,
		InputTokens: outcome.Usage.InputTokens, OutputTokens: outcome.Usage.OutputTokens, CachedTokens: outcome.Usage.CachedTokens, ReasoningTokens: outcome.Usage.ReasoningTokens,
	}
	switch {
	case errors.Is(runErr, context.Canceled):
		in.Status, in.ErrorCode = "canceled", "CANCELED"
		if closing {
			in.ErrorCode = "SERVICE_SHUTDOWN"
		}
	case errors.Is(runErr, context.DeadlineExceeded):
		in.Status, in.ErrorCode = "failed", "RUN_TIMEOUT"
	case outcome.ErrorCode != "":
		in.Status = "failed"
	}
	if in.Status == "completed" {
		in.CompactionEvent = anchor
	}
	if in.ErrorCode != "" {
		safe := providerError(in.ErrorCode)
		in.ErrorCode, in.Summary = safe.Code, safe.Message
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
	var (
		res       storage.FinishAgentRunResult
		finishErr error
	)
	// 终态落库在预算内执行轻量有界重试，降低短暂锁忙导致预约未生效的概率。
	backoffs := []time.Duration{0, 50 * time.Millisecond, 150 * time.Millisecond}
	for _, wait := range backoffs {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-finishCtx.Done():
				timer.Stop()
				finishErr = finishCtx.Err()
			}
			if finishCtx.Err() != nil {
				break
			}
		}
		res, finishErr = s.store.FinishAgentRun(finishCtx, in)
		if finishErr == nil {
			break
		}
	}
	// 锚点插入失败会回滚整个事务。若仍有预算，以无锚点的失败终态释放会话锁。
	if finishErr != nil && in.CompactionEvent != nil && finishCtx.Err() == nil {
		in.CompactionEvent = nil
		in.Status, in.ErrorCode = "failed", "INTERNAL_ERROR"
		in.Summary = errorMessages[in.ErrorCode]
		in.ErrorMessage = in.Summary
		res, finishErr = s.store.FinishAgentRun(finishCtx, in)
	}
	if finishErr != nil {
		s.lifecycleMu.Lock()
		s.finishErr = errors.New("运行终态写入失败，需在下次启动时恢复")
		s.lifecycleMu.Unlock()
		return res, providerError("INTERNAL_ERROR")
	}
	s.broadcastFinish(res)
	return res, nil
}
