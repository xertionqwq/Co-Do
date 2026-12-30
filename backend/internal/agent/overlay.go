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

func (v overlaySnapshot) read(ctx context.Context, files FileManager, name string) (string, string, error) {
	key := safepath.PathKey(name)
	if i, ok := v.drafts[key]; ok {
		if i.Action == "delete" {
			return "", "", storage.ErrDraftAlreadyDeleted
		}
		data, err := files.AgentSnapshot(i.DraftSHA256, i.DraftSizeBytes)
		if err != nil {
			return "", "", errFile
		}
		header := fmt.Sprintf("version: v%d (draft)\n", i.BaseVersion)
		if i.Stale {
			header = fmt.Sprintf("version: v%d (draft; stale, main is v%d)\n主目录已更新，请先由成员撤销该条草稿后再重读主目录\n", i.BaseVersion, i.CurrentVersion)
		}
		return string(data), header, nil
	}
	n := v.byKey[key]
	if n.Type != "file" {
		return "", "", storage.ErrFileNotFound
	}
	detail, err := files.GetContent(ctx, n.Path, 0)
	if err != nil {
		return "", "", errFile
	}
	if safepath.SensitiveAgentPath(detail.Path) {
		return "", "", errSensitive
	}
	if detail.Content == nil {
		// 仅返回不可编辑文件的版本，允许模型基于该版本申请标删。
		return "", "", fmt.Errorf("%s%d", nonTextVersionPrefix, detail.Version)
	}
	return *detail.Content, fmt.Sprintf("version: v%d\n", detail.Version), nil
}

func (s *Service) listFiles(ctx context.Context, sessionID string) (string, error) {
	v, err := s.buildOverlaySnapshot(ctx, sessionID)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	files := 0
	for idx, n := range v.nodes {
		if n.Type == "file" {
			files++
		}
		if idx >= 200 {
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
	header := fmt.Sprintf("可见文件共 %d 个，列出 %d 项", files, min(200, len(v.nodes)))
	if len(v.nodes) > 200 {
		header += "（列表已截断）"
	}
	return header + "：\n" + out.String(), ctx.Err()
}

func (s *Service) editDraft(ctx context.Context, sessionID, runID string, remove bool, input filesvc.SaveTextInput) (string, error) {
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
	version, digest, size := main.CurrentVersion, main.SHA256, main.SizeBytes
	if item.ID != "" {
		in.Path = item.Path
		version, digest, size = item.BaseVersion, item.BaseSHA256, item.BaseSizeBytes
	}
	if version != in.ExpectedVersion {
		return "", fmt.Errorf("版本冲突，当前基线 v%d，请用 read_file 重新读取后再修改", version)
	}
	if !remove {
		// 即使主目录已变化，墓碑也只能按最初锁定的快照判定是否可编辑。
		if version > 0 {
			err = s.files.CheckAgentBase(in.Path, digest, size)
			if errors.Is(err, filesvc.ErrBinaryFile) {
				return "", filesvc.ErrBinaryFile
			}
			if err != nil {
				return "", errFile
			}
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		in.DraftSHA256, in.MimeType, err = s.files.PutAgentText(in.Path, input.Content)
		if err != nil {
			return "", errFile
		}
		in.DraftSizeBytes = int64(len(input.Content))
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	res, err := s.store.SaveAgentDraft(ctx, in)
	switch err {
	case nil:
	case storage.ErrDraftAlreadyDeleted, storage.ErrDraftLimit, storage.ErrDraftPathConflict,
		storage.ErrFileNotFound, storage.ErrChangesetRevisionMismatch, storage.ErrAgentRunNotFound:
		return "", err
	default:
		return "", errFile
	}
	if !res.Changed {
		return "内容与主目录当前版本一致，未产生草稿变更", nil
	}
	s.broadcastChangeset(res.Session, res.Pending, nil, "draft_updated")
	if remove && version > 0 {
		return "已在草稿中标记删除 " + in.Path, nil
	}
	if remove || in.DraftSHA256 == digest {
		return "净变更已抵消，已移除草稿 " + in.Path, nil
	}
	return fmt.Sprintf("已写入 %s 会话草稿，version: v%d (draft)", in.Path, version), nil
}
