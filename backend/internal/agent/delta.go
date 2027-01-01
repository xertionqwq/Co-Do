package agent

import (
	"context"
	"strings"
	"sync"
	"time"
)

// 每个模型步骤独占一组缓冲。计时器和强制刷新串行，确保落盘后不再发迟到的增量。
type deltaBuffer struct {
	mu        sync.Mutex
	access    *runAccess
	step      int
	ctx       context.Context
	timer     *time.Timer
	reasoning strings.Builder
	content   strings.Builder
	closed    bool
}

func (b *deltaBuffer) add(caller context.Context, delta StreamDelta) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || delta.Delta == "" || b.ctx.Err() != nil || caller.Err() != nil {
		return
	}
	dst := &b.content
	if delta.Channel == "reasoning" {
		dst = &b.reasoning
	} else if delta.Channel != "content" {
		return
	}
	if b.timer == nil {
		b.timer = time.AfterFunc(b.access.service.opts.DeltaFlushInterval, b.flushWindow)
	}
	const threshold = 1024
	// 小片段只入缓冲。跨过阈值才派生等待上下文，大块文本拆帧时共用。
	ctx := b.ctx
	if dst.Len()+len(delta.Delta) >= threshold {
		var cancel context.CancelFunc
		ctx, cancel = b.access.operation(caller)
		defer cancel()
	}
	for text := delta.Delta; text != "" && ctx.Err() == nil; {
		part := bytePrefix(text, threshold-dst.Len())
		dst.WriteString(part)
		text = text[len(part):]
		if dst.Len() == threshold || text != "" {
			b.send(ctx, delta.Channel, dst)
		}
	}
}

func (b *deltaBuffer) send(ctx context.Context, channel string, dst *strings.Builder) {
	if dst.Len() == 0 {
		return
	}
	a := b.access
	a.service.waitDeltaSlot(ctx)
	if b.closed || ctx.Err() != nil || !a.live() {
		dst.Reset()
		return
	}
	a.service.broadcast("agent.delta", map[string]any{
		"sessionId": a.run.SessionID, "runId": a.run.ID, "step": b.step,
		"channel": channel, "delta": dst.String(),
	})
	dst.Reset()
}

func (b *deltaBuffer) flushWindow() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.timer = nil
		b.send(b.ctx, "reasoning", &b.reasoning)
		b.send(b.ctx, "content", &b.content)
	}
}

func (b *deltaBuffer) close(flush bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	defer func() { b.closed = true }()
	if b.timer != nil {
		b.timer.Stop()
	}
	if !flush {
		return
	}
	b.send(b.ctx, "reasoning", &b.reasoning)
	b.send(b.ctx, "content", &b.content)
}

// 并行会话共用突发额度，避免长文本连续跨过大小阈值时一次占满总线的 64 帧队列。
func (s *Service) waitDeltaSlot(ctx context.Context) {
	for {
		s.deltaMu.Lock()
		now := time.Now()
		if !now.Before(s.nextWindow) {
			s.nextWindow = now.Add(s.opts.DeltaFlushInterval)
			s.deltaSlots = 16
		}
		if s.deltaSlots > 0 {
			s.deltaSlots--
			s.deltaMu.Unlock()
			return
		}
		delay := time.Until(s.nextWindow)
		s.deltaMu.Unlock()
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return
		}
	}
}
