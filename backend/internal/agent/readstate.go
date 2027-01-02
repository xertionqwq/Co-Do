package agent

import (
	"container/list"
	"slices"
	"sort"
	"sync"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type fileFingerprint struct {
	BaseVersion, CurrentVersion int
	ContentSHA256               string
	IsDraft, Stale              bool
}

func draftFingerprint(i storage.AgentChangesetItem) fileFingerprint {
	return fileFingerprint{i.BaseVersion, i.CurrentVersion, i.DraftSHA256, true, i.Stale}
}

type visibleEventIDs map[int64]bool

type readRange struct {
	StartLine, EndLine int
	EventID            int64
}
type writeProof struct {
	FullRead bool
	// 局部编辑只继承整读资格，来源与中间编辑回执必须同时可见。
	Sources []int64
	EventID int64
}
type tombstoneProof struct {
	BaseVersion int
	BaseSHA256  string
	EventIDs    []int64
}
type pathReads struct {
	fingerprint fileFingerprint
	total       int
	reads       []readRange
	fragmentID  int64 // 超长单行的正文片段只能用于唯一锚点编辑，不参与区间覆盖
	write       writeProof
	// 修改草稿期间也保留原主文件的整读依据，避免用修改后的内容冒充原文。
	baseline         tombstoneProof
	dedupInvalidated bool
}

type lru[T any] struct {
	order   list.List
	entries map[string]*list.Element
}
type entry[T any] struct {
	key   string
	value T
}

func (l *lru[T]) get(key string, limit int) *T {
	if e := l.entries[key]; e != nil {
		l.order.MoveToFront(e)
		return &e.Value.(*entry[T]).value
	}
	if limit == 0 {
		return nil
	}
	if l.entries == nil {
		l.entries = make(map[string]*list.Element)
	}
	if l.order.Len() >= limit {
		l.remove(l.order.Back().Value.(*entry[T]).key)
	}
	e := &entry[T]{key: key}
	l.entries[key] = l.order.PushFront(e)
	return &e.value
}

func (l *lru[T]) remove(key string) {
	if e := l.entries[key]; e != nil {
		l.order.Remove(e)
		delete(l.entries, key)
	}
}

// readFileState 维护按会话隔离的有界两级轻量读指纹缓存（最多 256 会话、每会话 64 路径）。
// 仅记录 (版本/摘要指纹 + 完整返回行区间 + 审计事件 ID)，绝不缓存文件正文，锁内不执行任何 I/O。
// 通过与每步冻结的 visibleEventIDs 交叉核验，同时支撑“分级先读后写硬门控”和“四重守卫重复读去重”，
// 既堵死同一步读+盲写，又防止历史裁剪或未来微压缩后陷入去重死循环。
type readFileState struct {
	mu       sync.Mutex
	sessions lru[lru[pathReads]]
}

func (s *readFileState) forgetSession(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions.remove(sessionID)
}

func (s *readFileState) lookup(session, key string, create bool) *pathReads {
	a, b := 0, 0
	if create {
		a, b = 256, 64
	}
	paths := s.sessions.get(session, a)
	if paths == nil {
		return nil
	}
	return paths.get(safepath.PathKey(key), b)
}

func (s *readFileState) forget(session, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if paths := s.sessions.get(session, 0); paths != nil {
		paths.remove(safepath.PathKey(path))
	}
}

func (s *readFileState) invalidateDedup(session, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.lookup(session, key, false); p != nil {
		p.dedupInvalidated = true
	}
}

// 每次冻结请求时收回已被历史预算裁掉的区间，避免同一路径跨轮无限累积。
// 同一步内不清理，后续工具仍只能使用这份冻结集合。
func (s *readFileState) retainVisible(session string, ids visibleEventIDs) {
	s.mu.Lock()
	defer s.mu.Unlock()
	paths := s.sessions.get(session, 0)
	if paths == nil {
		return
	}
	for _, e := range paths.entries {
		p := &e.Value.(*entry[pathReads]).value
		p.reads = slices.DeleteFunc(p.reads, func(r readRange) bool { return !ids[r.EventID] })
	}
}

// 单次调用独占。只有 Runner 确认工具结果落库后才会调用 bind。
type toolTrace struct {
	state       *readFileState
	session     string
	visible     visibleEventIDs
	progressKey string
	bind        func(int64)
}
type readEvidence struct {
	any, full, dedup bool
	sources          []int64
}

// 读区间已按起点排列。只拼接仍可见的连续完整行，返回支撑覆盖的原始事件。
func (p *pathReads) coverage(visible visibleEventIDs, start, end int) []int64 {
	if start < 1 || end < start {
		return nil
	}
	var ids []int64
	for _, r := range p.reads {
		if r.StartLine > start {
			break
		}
		if !visible[r.EventID] || r.EndLine < start {
			continue
		}
		ids = append(ids, r.EventID)
		if r.EndLine >= end {
			return ids
		}
		start = r.EndLine + 1
	}
	return nil
}

func (t *toolTrace) evidence(key string, fp fileFingerprint, start, end int) readEvidence {
	var ev readEvidence
	if t.state == nil || fp.Stale {
		return ev
	}
	t.state.mu.Lock()
	defer t.state.mu.Unlock()
	p := t.state.lookup(t.session, key, false)
	if p == nil || p.fingerprint != fp {
		return ev
	}
	ev.dedup = !p.dedupInvalidated && len(p.coverage(t.visible, start, end)) > 0
	ev.any = t.visible[p.write.EventID]
	ev.sources = p.coverage(t.visible, 1, p.total)
	if len(ev.sources) == 0 && ev.any && p.write.FullRead && !slices.ContainsFunc(p.write.Sources, func(id int64) bool { return !t.visible[id] }) {
		ev.sources = append(slices.Clone(p.write.Sources), p.write.EventID)
	}
	ev.full = len(ev.sources) > 0
	ev.any = ev.any || t.visible[p.fragmentID]
	for _, r := range p.reads {
		if t.visible[r.EventID] {
			ev.any = true
			break
		}
	}
	return ev
}

func (t *toolTrace) recordRead(key string, fp fileFingerprint, start, end, total int) {
	t.progressKey = key
	t.bind = func(id int64) {
		if id <= 0 || t.state == nil {
			return
		}
		t.state.mu.Lock()
		defer t.state.mu.Unlock()
		p := t.state.lookup(t.session, key, true)
		if p.fingerprint != fp {
			*p = pathReads{fingerprint: fp}
		}
		p.total = total
		p.dedupInvalidated = false
		if end < start {
			if !t.visible[p.fragmentID] {
				p.fragmentID = id
			}
			return
		}
		p.reads = append(p.reads, readRange{start, end, id})
		sort.SliceStable(p.reads, func(i, j int) bool { return p.reads[i].StartLine < p.reads[j].StartLine })
	}
}

func (t *toolTrace) canRestore(key string, base storage.FileRecord) bool {
	if t.state == nil {
		return false
	}
	t.state.mu.Lock()
	defer t.state.mu.Unlock()
	p := t.state.lookup(t.session, key, false)
	if p == nil {
		return false
	}
	b := p.baseline
	if b.BaseVersion != base.CurrentVersion || b.BaseSHA256 != base.SHA256 || len(b.EventIDs) == 0 {
		return false
	}
	for _, id := range b.EventIDs {
		if !t.visible[id] {
			return false
		}
	}
	return true
}

// 草稿事务已提交，可以立即撤掉旧权限。新增证据必须等到审计事件提交。
func (s *Service) recordDraft(t *toolTrace, session, key string, in storage.DraftInput, status draftStatus, proof writeProof) {
	if t == nil {
		s.reads.forget(session, key)
		return
	}
	t.progressKey = key
	state := t.state
	if state == nil {
		return
	}
	var original tombstoneProof
	state.mu.Lock()
	if p := state.lookup(session, key, false); p != nil && in.Base.CurrentVersion > 0 {
		original = p.baseline
		if p.fingerprint == (fileFingerprint{BaseVersion: in.Base.CurrentVersion, CurrentVersion: in.Base.CurrentVersion, ContentSHA256: in.Base.SHA256}) {
			original = tombstoneProof{in.Base.CurrentVersion, in.Base.SHA256, p.coverage(t.visible, 1, p.total)}
		}
	}
	if paths := state.sessions.get(session, 0); paths != nil {
		paths.remove(key)
	}
	state.mu.Unlock()
	if status == reduced {
		return
	}
	fp := fileFingerprint{BaseVersion: in.Base.CurrentVersion, CurrentVersion: in.Base.CurrentVersion, ContentSHA256: in.DraftSHA256, IsDraft: true}
	remove := in.Delete
	t.bind = func(id int64) {
		if id <= 0 {
			return
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		if remove {
			if len(original.EventIDs) > 0 {
				*state.lookup(session, key, true) = pathReads{baseline: original}
			}
			return
		}
		proof.EventID = id
		*state.lookup(session, key, true) = pathReads{fingerprint: fp, write: proof, baseline: original}
	}
}
