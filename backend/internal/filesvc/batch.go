package filesvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type BatchConflictItem struct {
	Path             string `json:"path"`
	Action           string `json:"action"`
	Reason           string `json:"reason"`
	BaseVersion      int    `json:"baseVersion"`
	CurrentVersion   int    `json:"currentVersion"`
	CurrentUpdatedBy string `json:"currentUpdatedBy,omitempty"`
	CurrentUpdatedAt string `json:"currentUpdatedAt,omitempty"`
	Message          string `json:"message"`
}

type BatchConflictError struct {
	Conflicts []BatchConflictItem
}

func (e *BatchConflictError) Error() string { return "主目录存在冲突，未合入任何文件" }

func (s *Service) verifyObjects(i storage.AgentChangesetItem) ([]byte, error) {
	if i.Action != "add" {
		f, err := s.objStore.Open(DefaultWorkspaceID, i.BaseSHA256)
		if err != nil {
			return nil, err
		}
		err = verifyReader(f, i.BaseSHA256, i.BaseSizeBytes)
		if err = errors.Join(err, f.Close()); err != nil {
			return nil, err
		}
	}
	if i.Action == "delete" {
		return nil, nil
	}
	if (i.Action != "add" && i.Action != "modify") || i.DraftSizeBytes > MaxAgentTextBytes {
		return nil, errSnapshot
	}
	data, err := s.AgentSnapshot(i.DraftSHA256, i.DraftSizeBytes)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, ErrBinaryFile
	}
	return data, nil
}

func (s *Service) preflight(ctx context.Context, root *safepath.WorkspaceRoot, items []storage.AgentChangesetItem) error {
	conflicts := &BatchConflictError{}
	occupied := make(map[string]bool)
	for _, i := range items {
		for _, j := range items {
			if strings.HasPrefix(i.PathKey, j.PathKey+"/") {
				occupied[i.PathKey], occupied[j.PathKey] = true, true
			}
		}
	}
	for n, i := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		c := BatchConflictItem{Path: i.Path, Action: i.Action, BaseVersion: i.BaseVersion}
		name, err := safepath.ValidateUserPath(i.Path)
		switch {
		case safepath.SensitiveAgentPath(i.Path):
			c.Reason, c.Message = "sensitive_path", "禁止访问敏感路径"
		case err != nil || name != i.Path || safepath.PathKey(name) != i.PathKey || occupied[i.PathKey]:
			c.Reason, c.Message = "path_conflict", "文件与目录路径冲突"
		default:
			f, err := s.inspectLocked(ctx, root, name)
			c.CurrentVersion, c.CurrentUpdatedBy, c.CurrentUpdatedAt = f.CurrentVersion, f.UpdatedBy, f.UpdatedAt
			switch {
			case errors.Is(err, ErrPathConflict), errors.Is(err, ErrInvalidPath):
				c.Reason, c.Message = "path_conflict", "文件与目录路径冲突"
			case err != nil:
				return err
			case i.Action == "add" && f.CurrentVersion != 0:
				c.Reason, c.Message = "already_exists", "目标文件已存在"
			case i.Action != "add" && f.CurrentVersion == 0:
				c.Reason, c.Message = "not_found", "原文件已不存在"
			case i.BaseVersion != f.CurrentVersion || i.BaseSHA256 != f.SHA256:
				c.Reason, c.Message = "version_mismatch", "主目录文件版本已变化"
			case i.Action == "modify":
				if err := s.CheckAgentBase(f.Path, f.SHA256, f.SizeBytes); errors.Is(err, ErrBinaryFile) {
					c.Reason, c.Message = "binary_target", "禁止覆写二进制文件"
				} else if err != nil {
					return err
				}
			}
			if c.Reason == "" {
				items[n].Path = f.Path
			}
		}
		if c.Reason != "" {
			conflicts.Conflicts = append(conflicts.Conflicts, c)
		}
	}
	if len(conflicts.Conflicts) != 0 {
		return conflicts
	}
	return nil
}

type batchJournal struct {
	root    *safepath.WorkspaceRoot
	dirs    []string
	applied []storage.AgentChangesetItem
}

func (j *batchJournal) parents(name string) error {
	parent := path.Dir(name)
	if parent == "." {
		return nil
	}
	dir := ""
	for part := range strings.SplitSeq(parent, "/") {
		dir = path.Join(dir, part)
		info, err := j.root.Stat(dir)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if err := j.root.Mkdir(dir, 0700); err != nil {
				return err
			}
			j.dirs = append(j.dirs, dir)
		case err != nil:
			return err
		case !info.IsDir():
			return ErrPathConflict
		}
	}
	return nil
}

func (j *batchJournal) matches(name, digest string, size int64) error {
	f, err := j.root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	return verifyReader(f, digest, size)
}

func (j *batchJournal) apply(i *storage.AgentChangesetItem, data []byte) error {
	// 前一项可能刚创建了同键但拼写不同的父目录。
	actual, err := agentPath(j.root, i.Path)
	if err != nil {
		return err
	}
	i.Path = actual
	if i.Action == "add" {
		if err := j.parents(actual); err != nil {
			return err
		}
		err = j.root.WriteFileExclusive(actual, data)
	} else {
		if err := j.matches(actual, i.BaseSHA256, i.BaseSizeBytes); err != nil {
			return err
		}
		if i.Action == "delete" {
			err = j.root.Remove(actual)
		} else {
			err = j.root.WriteFileAtomic(actual, data)
		}
	}
	if err == nil {
		j.applied = append(j.applied, *i)
	}
	return err
}

func (s *Service) undoFile(j *batchJournal, i storage.AgentChangesetItem) error {
	// 删除的原件可能是很大的二进制文件。以排他方式流式恢复，绝不覆盖外部重建的文件。
	if i.Action == "delete" {
		actual, err := agentPath(j.root, i.Path)
		if err != nil {
			return err
		}
		if actual != i.Path {
			return ErrPathConflict
		}
		src, err := s.objStore.Open(DefaultWorkspaceID, i.BaseSHA256)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := j.root.CreateExclusive(i.Path)
		if err != nil {
			return err
		}
		err = verifyReader(io.TeeReader(src, dst), i.BaseSHA256, i.BaseSizeBytes)
		if err == nil {
			err = dst.Sync()
		}
		if err = errors.Join(err, dst.Close()); err != nil {
			return errors.Join(err, j.root.Remove(i.Path))
		}
		return nil
	}
	if err := j.matches(i.Path, i.DraftSHA256, i.DraftSizeBytes); err != nil {
		return err
	}
	if i.Action == "add" {
		return j.root.Remove(i.Path)
	}
	data, err := s.AgentSnapshot(i.BaseSHA256, i.BaseSizeBytes)
	if err != nil {
		return err
	}
	return j.root.WriteFileAtomic(i.Path, data)
}

func (s *Service) compensate(j *batchJournal) error {
	var problems []error
	for n := len(j.applied)-1; n >= 0; n-- {
		i := j.applied[n]
		if err := s.undoFile(j, i); err != nil {
			problems = append(problems, fmt.Errorf("恢复 %s 失败: %w", i.Path, err))
		}
	}
	for n := len(j.dirs)-1; n >= 0; n-- {
		dir := j.dirs[n]
		info, err := j.root.Stat(dir)
		if err == nil && info.IsDir() {
			err = j.root.Remove(dir) // 非空目录由操作系统拒绝，禁止递归删除
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

func (s *Service) ApplyAgentBatch(ctx context.Context, in storage.ReviewInput) (storage.CommitResult, error) {
	return s.applyAgentBatch(ctx, in, nil)
}

// afterWrite 仅用于测试每一步落盘后的失败和并发交接，生产路径不注入回调。
func (s *Service) applyAgentBatch(ctx context.Context, in storage.ReviewInput, afterWrite func(int) error) (out storage.CommitResult, err error) {
	if in.WorkspaceID != DefaultWorkspaceID {
		return out, storage.ErrAgentSessionNotFound
	}
	before, err := s.store.PrecheckReview(ctx, in)
	if err != nil {
		return out, err
	}
	for _, i := range before.Items {
		if _, err := s.verifyObjects(i); err != nil {
			return out, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	plan, err := s.store.PrecheckReview(ctx, in)
	if err != nil {
		return out, err
	}
	if !slices.EqualFunc(plan.Items, before.Items, func(a, b storage.AgentChangesetItem) bool {
		return a.ID == b.ID && a.BaseSHA256 == b.BaseSHA256 && a.DraftSHA256 == b.DraftSHA256
	}) {
		return out, storage.ErrChangesetRevisionMismatch
	}
	root, err := safepath.OpenWorkspaceRoot(s.workspaceDir)
	if err != nil {
		return out, err
	}
	defer root.Close()
	if err := s.preflight(ctx, root, plan.Items); err != nil {
		return out, err
	}
	j := batchJournal{root: root}
	// 后注册的补偿先执行，保证事务已经回滚、根句柄尚未关闭、文件锁尚未释放。
	defer func() {
		if err != nil {
			out = storage.CommitResult{}
			if problem := s.compensate(&j); problem != nil {
				log.Printf("变更集 %s 磁盘补偿异常: %v", in.ChangesetID, problem)
				err = errors.Join(err, problem)
			}
		}
	}()
	for n := range plan.Items {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		data, err := s.verifyObjects(plan.Items[n])
		if err != nil {
			return out, err
		}
		if err := j.apply(&plan.Items[n], data); err != nil {
			return out, err
		}
		if afterWrite != nil {
			if err := afterWrite(n+1); err != nil {
				return out, err
			}
		}
	}
	return s.store.CommitAgentBatch(ctx, in, plan)
}
