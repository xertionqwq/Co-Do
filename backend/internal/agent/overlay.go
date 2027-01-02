package agent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

const MaxDraftItemsPerSession = storage.MaxDraftItemsPerSession
const nonTextVersionPrefix = "仅能读取允许访问的文本文件，文件版本 v"

type overlaySnapshot struct {
	nodes  []filesvc.TreeNode
	byKey  map[string]filesvc.TreeNode
	drafts map[string]storage.AgentChangesetItem
}

// 先按路径键合成，再排序、截断。草稿被外部删除或改成目录时仍可读原草稿。
func (s *Service) buildOverlaySnapshot(ctx context.Context, sessionID string) (overlaySnapshot, error) {
	view := overlaySnapshot{byKey: map[string]filesvc.TreeNode{}, drafts: map[string]storage.AgentChangesetItem{}}
	tree, err := s.files.ListAgentTree(ctx)
	if err != nil {
		return view, errFile
	}
	var flatten func([]filesvc.TreeNode)
	flatten = func(nodes []filesvc.TreeNode) {
		for _, n := range nodes {
			if _, err := checkedPath(n.Path); err != nil {
				continue
			}
			if n.Children != nil {
				flatten(*n.Children)
				n.Children = nil
			}
			view.byKey[safepath.PathKey(n.Path)] = n
		}
	}
	flatten(tree.Items)
	if sessionID != "" {
		snap, err := s.store.Changesets(ctx, DefaultWorkspaceID, sessionID, "", false)
		if err != nil {
			return view, errFile
		}
		if snap.Pending != nil {
			for _, i := range snap.Pending.Items {
				if _, err := checkedPath(i.Path); err != nil {
					continue
				}
				view.drafts[i.PathKey] = i
				if i.Action == "delete" {
					delete(view.byKey, i.PathKey)
					continue
				}
				view.byKey[i.PathKey] = filesvc.TreeNode{
					Path: i.Path, Type: "file", Kind: "text", SizeBytes: i.DraftSizeBytes,
				}
				for dir := path.Dir(i.Path); dir != "."; dir = path.Dir(dir) {
					key := safepath.PathKey(dir)
					if view.byKey[key].Type != "dir" {
						view.byKey[key] = filesvc.TreeNode{Path: dir, Type: "dir"}
					}
				}
			}
		}
	}
	children := map[string][]filesvc.TreeNode{}
	for key, n := range view.byKey {
		parent := path.Dir(key)
		children[parent] = append(children[parent], n)
	}
	// 只保留能从根走到的条目。例如主目录将草稿文件改成目录时，
	// 不允许 read_file 单独穿过被草稿遮住的目录访问其子项。
	view.byKey = make(map[string]filesvc.TreeNode, len(view.byKey))
	var walk func(string)
	walk = func(dir string) {
		items := children[dir]
		sort.Slice(items, func(i, j int) bool {
			if items[i].Type != items[j].Type {
				return items[i].Type == "dir"
			}
			return safepath.PathKey(items[i].Path) < safepath.PathKey(items[j].Path)
		})
		for _, n := range items {
			view.nodes = append(view.nodes, n)
			view.byKey[safepath.PathKey(n.Path)] = n
			if n.Type == "dir" {
				walk(safepath.PathKey(n.Path))
			}
		}
	}
	walk(".")
	return view, ctx.Err()
}

func (v overlaySnapshot) read(ctx context.Context, files FileManager, name string) (string, fileFingerprint, error) {
	key := safepath.PathKey(name)
	var fp fileFingerprint
	if i, ok := v.drafts[key]; ok {
		if i.Action == "delete" {
			return "", fp, expected(storage.ErrDraftAlreadyDeleted)
		}
		data, err := files.AgentSnapshot(i.DraftSHA256, i.DraftSizeBytes)
		if err != nil {
			return "", fp, errFile
		}
		return string(data), draftFingerprint(i), nil
	}
	n := v.byKey[key]
	if n.Type != "file" {
		return "", fp, expected(storage.ErrFileNotFound)
	}
	detail, err := files.GetContent(ctx, n.Path, 0)
	if errors.Is(err, storage.ErrFileNotFound) {
		return "", fp, expected(storage.ErrFileNotFound)
	}
	if err != nil {
		return "", fp, errFile
	}
	if safepath.SensitiveAgentPath(detail.Path) {
		return "", fp, errSensitive
	}
	if detail.Content == nil {
		return "", fp, expected(fmt.Errorf("%s%d", nonTextVersionPrefix, detail.Version))
	}
	return *detail.Content, fileFingerprint{BaseVersion: detail.Version, CurrentVersion: detail.Version, ContentSHA256: detail.SHA256}, nil
}

func (s *Service) listFiles(ctx context.Context, sessionID string) (string, error) {
	return s.listDirectory(ctx, sessionID, "")
}

func (s *Service) listDirectory(ctx context.Context, sessionID, dir string) (string, error) {
	v, err := s.buildOverlaySnapshot(ctx, sessionID)
	if err != nil {
		return "", err
	}
	prefix := ""
	if dir != "" {
		key := safepath.PathKey(dir)
		if v.byKey[key].Type != "dir" {
			return "", expected(errors.New("目录不存在或目标不是目录"))
		}
		prefix = key + "/"
	}
	var out strings.Builder
	files, total := 0, 0
	for _, n := range v.nodes {
		if !strings.HasPrefix(safepath.PathKey(n.Path), prefix) {
			continue
		}
		total++
		if n.Type == "file" {
			files++
		}
		if total > 200 {
			continue
		}
		out.WriteString(n.Path)
		if n.Type == "dir" {
			out.WriteByte('/')
		}
		switch v.drafts[safepath.PathKey(n.Path)].Action {
		case "add":
			out.WriteString(" [草稿: 新增]")
		case "modify":
			out.WriteString(" [草稿: 已修改]")
		}
		out.WriteByte('\n')
	}
	header := fmt.Sprintf("可见文件共 %d 个，列出 %d 项", files, min(200, total))
	if total > 200 {
		header += "（列表已截断）"
	}
	return header + "：\n" + out.String(), ctx.Err()
}

func diffStats(d ChangesetDiff) string {
	if d.Truncated || d.IsBinary {
		return "行数统计超限"
	}
	return fmt.Sprintf("+%d/-%d", d.AddedLines, d.DeletedLines)
}

func (s *Service) listDrafts(ctx context.Context, sessionID string) (string, error) {
	view, err := s.buildOverlaySnapshot(ctx, sessionID)
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(view.drafts))
	for k := range view.drafts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out strings.Builder
	fmt.Fprintf(&out, "待审草稿共 %d 项\n", len(keys))
	for _, k := range keys {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		item := view.drafts[k]
		summary := strings.Join(strings.Fields(item.Summary), " ")
		if len(summary) > 512 {
			summary = bytePrefix(summary, 512) + "（摘要已截断）"
		}
		line := fmt.Sprintf("%s %s v%d %s stale=%t %s\n", item.Path, item.Action, item.BaseVersion, diffStats(s.itemDiff(item, false)), item.Stale, summary)
		const note = "（草稿清单已截断）\n"
		if out.Len()+len(line)+len(note) > maxReadBytes {
			out.WriteString(note)
			break
		}
		out.WriteString(line)
	}
	return out.String(), ctx.Err()
}

type draftStatus string

const (
	unchanged draftStatus = "unchanged"
	reduced   draftStatus = "reduced"
	updated   draftStatus = "updated"
)

func (s *Service) editDraft(ctx context.Context, sessionID, runID string, remove bool, input filesvc.SaveTextInput, edits []textEdit, trace *toolTrace) (string, error) {
	snap, err := s.store.Changesets(ctx, DefaultWorkspaceID, sessionID, "", false)
	if err != nil {
		return "", errFile
	}
	in := storage.DraftInput{
		WorkspaceID: DefaultWorkspaceID, SessionID: sessionID, RunID: runID, Operator: input.Operator,
		ExpectedVersion: input.ExpectedVersion, Summary: strings.TrimSpace(input.Summary), Delete: remove,
	}
	key := safepath.PathKey(input.Path)
	var item storage.AgentChangesetItem
	if p := snap.Pending; p != nil {
		in.PendingID, in.PendingRevision = p.ID, p.Revision
		for _, other := range p.Items {
			if strings.HasPrefix(key, other.PathKey+"/") || strings.HasPrefix(other.PathKey, key+"/") {
				return "", storage.ErrDraftPathConflict
			}
			if other.PathKey == key {
				item = other
			}
		}
	}
	main, err := s.files.InspectForAgent(ctx, input.Path)
	if errors.Is(err, filesvc.ErrPathConflict) {
		return "", storage.ErrDraftPathConflict
	}
	if err != nil {
		return "", errFile
	}
	in.Path, in.Base = main.Path, main
	fp := fileFingerprint{BaseVersion: main.CurrentVersion, CurrentVersion: main.CurrentVersion, ContentSHA256: main.SHA256}
	if item.ID != "" {
		in.Path = item.Path
		in.ExpectedDraftSHA256 = item.DraftSHA256
		in.Base = storage.FileRecord{CurrentVersion: item.BaseVersion, SHA256: item.BaseSHA256, SizeBytes: item.BaseSizeBytes}
		if main.CurrentVersion != item.BaseVersion || main.SHA256 != item.BaseSHA256 || main.SizeBytes != item.BaseSizeBytes {
			return "", expected(storage.ErrDraftStale)
		}
		fp = draftFingerprint(item)
		// InspectForAgent 同步主目录后以刚核实的基线为准。
		fp.CurrentVersion, fp.Stale = main.CurrentVersion, false
	}
	if fp.BaseVersion != in.ExpectedVersion {
		return "", expected(fmt.Errorf("版本冲突，当前基线 v%d，请用 read_file 重新读取后再修改", fp.BaseVersion))
	}
	exists := fp.IsDraft || fp.BaseVersion > 0
	if edits != nil {
		if !exists {
			return "", expected(storage.ErrFileNotFound)
		}
		if item.Action == "delete" {
			return "", expected(storage.ErrDraftAlreadyDeleted)
		}
	}
	var before string
	nextProof := writeProof{FullRead: edits == nil}
	if remove {
		// 仅拦截已有 v0 新增草稿的盲删：v0 新增草稿一经删除即彻底抵消移除，若允许未读盲删即可借“先删后建”绕过整篇覆写门控；
		// 主目录已有文件（BaseVersion > 0，含二进制文件）标删不破坏主目录快照，维持正常放行。
		if trace != nil && fp.IsDraft && fp.BaseVersion == 0 && item.Action == "add" {
			if !trace.evidence(key, fp, 1, 0).full {
				return "", expected(errors.New("删除已有新增草稿前须先用 read_file 完整读全当前草稿，在下一步再删除"))
			}
		}
	} else {
		if fp.BaseVersion > 0 {
			err = s.files.CheckAgentBase(in.Path, in.Base.SHA256, in.Base.SizeBytes)
			if errors.Is(err, filesvc.ErrBinaryFile) {
				return "", expected(filesvc.ErrBinaryFile)
			}
			if err != nil {
				return "", errFile
			}
		}
		if trace != nil && exists {
			proof := trace.evidence(key, fp, 1, 0)
			full := proof.full
			if edits != nil {
				nextProof = writeProof{FullRead: full, Sources: proof.sources}
			}
			if item.Action == "delete" {
				full = trace.canRestore(key, in.Base)
			}
			if edits != nil && !proof.any {
				return "", expected(errors.New("请先用 read_file 读取当前文本，在下一步编辑"))
			}
			if edits == nil && !full {
				return "", expected(errors.New("整篇覆写前须先用 read_file 完整读全当前文本；已标删文本缺少原文时请先撤销删除草稿"))
			}
		}
		if edits != nil {
			size := main.SizeBytes
			if fp.IsDraft {
				size = item.DraftSizeBytes
			}
			data, err := s.files.AgentSnapshot(fp.ContentSHA256, size)
			if err != nil {
				return "", errFile
			}
			before = string(data)
			input.Content, err = applyEdits(before, edits)
			if err != nil {
				if errors.Is(err, errEditMatch) {
					s.reads.invalidateDedup(sessionID, key)
				}
				return "", err
			}
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		in.DraftSHA256, in.MimeType, err = s.files.PutAgentText(in.Path, input.Content)
		if errors.Is(err, filesvc.ErrBinaryFile) {
			return "", expected(filesvc.ErrBinaryFile)
		}
		if err != nil {
			return "", errFile
		}
		in.DraftSizeBytes = int64(len(input.Content))
	}
	status, err := s.saveDraft(ctx, in)
	if err != nil {
		return "", err
	}
	if status != unchanged {
		s.recordDraft(trace, sessionID, key, in, status, nextProof)
	}
	if edits != nil {
		var d ChangesetDiff
		d.compare(before, input.Content, false)
		return fmt.Sprintf("%s %s (version: v%d) %s", status, in.Path, fp.BaseVersion, diffStats(d)), nil
	}
	if status == unchanged {
		return "内容未变化，未产生草稿变更", nil
	}
	if status == reduced {
		return "净变更已抵消，已移除草稿 " + in.Path, nil
	}
	if remove {
		return "已在草稿中标记删除 " + in.Path, nil
	}
	return fmt.Sprintf("已写入 %s 会话草稿，version: v%d (draft)", in.Path, fp.BaseVersion), nil
}

// 直接传递读取原文时的快照；保存前再查一次 revision 会掩盖并发改动。
func (s *Service) saveDraft(ctx context.Context, in storage.DraftInput) (draftStatus, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	res, err := s.store.SaveAgentDraft(ctx, in)
	switch err {
	case nil:
	case storage.ErrDraftAlreadyDeleted, storage.ErrDraftStale, storage.ErrFileNotFound, storage.ErrChangesetRevisionMismatch:
		return "", expected(err)
	case storage.ErrDraftLimit, storage.ErrDraftPathConflict, storage.ErrAgentRunNotFound:
		return "", err
	default:
		return "", errFile
	}
	if !res.Changed {
		return unchanged, nil
	}
	s.broadcastChangeset(res.Session, res.Pending, nil, "draft_updated")
	if in.Delete && in.Base.CurrentVersion == 0 || !in.Delete && in.DraftSHA256 == in.Base.SHA256 {
		return reduced, nil
	}
	return updated, nil
}
