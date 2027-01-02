package agent

import (
	"context"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

// 只在数据库事务和文件锁释放后读取不可变快照并计算行数。
func (s *Service) countLines(c *storage.AgentChangesetSummary) {
	if c == nil {
		return
	}
	for n, item := range c.Items {
		if _, err := checkedPath(item.Path); err == nil {
			d := s.itemDiff(item, false)
			c.Items[n].AddedLines, c.Items[n].DeletedLines = d.AddedLines, d.DeletedLines
		}
	}
}

func (s *Service) enrichReview(ctx context.Context, pending *storage.AgentChangesetSummary, history []storage.AgentChangesetSummary) error {
	s.countLines(pending)
	for n := range history {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.countLines(&history[n])
	}
	return ctx.Err()
}

func (s *Service) SessionDetail(ctx context.Context, sessionID string, after int64, limit int) (storage.AgentDetail, error) {
	d, err := s.store.AgentSessionDetail(ctx, DefaultWorkspaceID, sessionID, after, limit)
	if err == nil {
		err = s.enrichReview(ctx, d.PendingChangeset, d.ChangesetHistory)
	}
	return d, err
}

func (s *Service) ListChangesets(ctx context.Context, sessionID string) (storage.ChangesetSnapshot, error) {
	result, err := s.store.Changesets(ctx, DefaultWorkspaceID, sessionID, "", true)
	if err == nil {
		err = s.enrichReview(ctx, result.Pending, result.History)
	}
	return result, err
}

func (s *Service) ChangesetDiff(ctx context.Context, sessionID, id, raw string) (ChangesetDiff, error) {
	name, err := checkedPath(raw)
	if err != nil {
		return ChangesetDiff{}, storage.ErrInvalidSelection
	}
	snap, err := s.store.Changesets(ctx, DefaultWorkspaceID, sessionID, id, false)
	if err != nil {
		return ChangesetDiff{}, err
	}
	c := snap.Pending
	if c == nil && len(snap.History) == 1 {
		c = &snap.History[0]
	}
	if c == nil || c.ID != id {
		return ChangesetDiff{}, storage.ErrChangesetNotFound
	}
	for _, item := range c.Items {
		if item.PathKey == safepath.PathKey(name) && !safepath.SensitiveAgentPath(item.Path) {
			d := s.itemDiff(item, true)
			d.ChangesetID, d.ChangesetRevision, d.ChangesetStatus = id, c.Revision, c.Status
			return d, nil
		}
	}
	return ChangesetDiff{}, storage.ErrChangesetItemNotFound
}

func (s *Service) broadcastChangeset(a storage.AgentSessionRecord, pending, committed *storage.AgentChangesetSummary, reason string) {
	s.countLines(pending)
	payload := map[string]any{"sessionId": a.ID, "session": a, "pendingChangeset": pending, "reason": reason}
	if committed != nil {
		s.countLines(committed)
		payload["committedChangeset"] = *committed
	}
	s.broadcast("agent.changeset.updated", payload)
}

func (s *Service) CommitChangeset(ctx context.Context, in storage.ReviewInput) (storage.CommitResult, error) {
	if s.isClosing() {
		return storage.CommitResult{}, ErrServiceClosing
	}
	in.WorkspaceID = DefaultWorkspaceID
	out, err := s.files.ApplyAgentBatch(ctx, in)
	if err != nil {
		return storage.CommitResult{}, err
	}
	for _, f := range out.AppliedFiles {
		s.reads.forget(in.SessionID, f.Path)
		s.broadcast("file.changed", map[string]any{
			"path": f.Path, "action": f.Action, "version": f.Version, "source": "agent", "operator": in.Operator,
		})
	}
	reason := "committed"
	if out.Pending != nil {
		reason = "partial_committed"
	}
	s.broadcastChangeset(out.Session, out.Pending, &out.Committed, reason)
	if out.SummaryMessage != nil {
		s.broadcast("message.created", map[string]any{"message": *out.SummaryMessage})
	}
	return out, nil
}

func (s *Service) DiscardChangeset(ctx context.Context, in storage.ReviewInput) (storage.DiscardResult, error) {
	if s.isClosing() {
		return storage.DiscardResult{}, ErrServiceClosing
	}
	in.WorkspaceID = DefaultWorkspaceID
	out, err := s.store.DiscardChangeset(ctx, in)
	if err != nil {
		return storage.DiscardResult{}, err
	}
	for _, p := range out.DiscardedPaths {
		s.reads.forget(in.SessionID, p)
	}
	reason := "item_discarded"
	if out.Pending == nil {
		reason = "discarded"
	}
	s.broadcastChangeset(out.Session, out.Pending, nil, reason)
	return out, nil
}
