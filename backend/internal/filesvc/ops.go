package filesvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

// ListTree 扫描默认工作空间真实目录、执行懒同步纳管并返回稳定排序的树形结构。
func (s *Service) ListTree(ctx context.Context) (TreeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	root, err := safepath.OpenWorkspaceRoot(s.workspaceDir)
	if err != nil {
		return TreeResult{}, err
	}
	defer root.Close()

	allRecs, err := s.store.ListFiles(ctx, DefaultWorkspaceID, true)
	if err != nil {
		return TreeResult{}, err
	}
	recMap := make(map[string]storage.FileRecord, len(allRecs))
	for _, r := range allRecs {
		recMap[r.PathKey] = r
	}
	seenKeys := make(map[string]bool)

	items, total, err := s.walkDirLocked(ctx, root, "", recMap, seenKeys)
	if err != nil {
		return TreeResult{}, err
	}

	// 仅当某条活跃记录在磁盘上确实不再存在时才标记软删除。
	for _, rec := range allRecs {
		if rec.DeletedAt != "" || seenKeys[rec.PathKey] {
			continue
		}
		_, info, resolveErr := resolvePath(root, rec.Path)
		if resolveErr != nil {
			if errors.Is(resolveErr, ErrPathConflict) {
				// 原文件路径已被目录替代，标记原文件已删除。
				if err := s.store.MarkFileDeleted(ctx, DefaultWorkspaceID, rec.PathKey, "zhangsan", ""); err != nil && !errors.Is(err, ErrFileNotFound) {
					return TreeResult{}, err
				}
				continue
			}
			return TreeResult{}, resolveErr
		}
		if info == nil || info.IsDir() {
			if err := s.store.MarkFileDeleted(ctx, DefaultWorkspaceID, rec.PathKey, "zhangsan", ""); err != nil && !errors.Is(err, ErrFileNotFound) {
				return TreeResult{}, err
			}
		}
	}

	if items == nil {
		items = []TreeNode{}
	}
	return TreeResult{
		WorkspaceID: DefaultWorkspaceID,
		Items:       items,
		TotalFiles:  total,
	}, nil
}

func (s *Service) walkDirLocked(
	ctx context.Context,
	root *safepath.WorkspaceRoot,
	dirRel string,
	recMap map[string]storage.FileRecord,
	seenKeys map[string]bool,
) ([]TreeNode, int, error) {
	entries, err := root.ReadDir(dirRel)
	if err != nil {
		return nil, 0, err
	}
	sort.Slice(entries, func(i, j int) bool {
		di, dj := entries[i].IsDir(), entries[j].IsDir()
		if di != dj {
			return di
		}
		li, lj := strings.ToLower(entries[i].Name()), strings.ToLower(entries[j].Name())
		if li != lj {
			return li < lj
		}
		return entries[i].Name() < entries[j].Name()
	})

	nodes := make([]TreeNode, 0, len(entries))
	totalFiles := 0
	for _, entry := range entries {
		rel := entry.Name()
		if dirRel != "" {
			rel = path.Join(dirRel, entry.Name())
		}
		// 跳过任何非法或系统保留前缀项，避免脏文件名破坏整棵树。
		norm, err := safepath.ValidateUserPath(rel)
		if err != nil {
			continue
		}
		if entry.IsDir() {
			children, count, err := s.walkDirLocked(ctx, root, norm, recMap, seenKeys)
			if err != nil {
				return nil, 0, err
			}
			if children == nil {
				children = []TreeNode{}
			}
			ch := children
			nodes = append(nodes, TreeNode{
				Name:     entry.Name(),
				Path:     norm,
				Type:     "dir",
				Children: &ch,
			})
			totalFiles += count
			continue
		}

		key := safepath.PathKey(norm)
		seenKeys[key] = true
		rec, kind, err := s.syncRegularLocked(ctx, root, norm, recMap[key])
		if err != nil {
			return nil, 0, err
		}
		recMap[key] = rec
		nodes = append(nodes, TreeNode{
			Name:      entry.Name(),
			Path:      rec.Path,
			Type:      "file",
			Version:   rec.CurrentVersion,
			SizeBytes: rec.SizeBytes,
			MimeType:  rec.MimeType,
			Kind:      kind,
			UpdatedBy: rec.UpdatedBy,
			UpdatedAt: rec.UpdatedAt,
		})
		totalFiles++
	}
	return nodes, totalFiles, nil
}

// CreateFolder 创建子目录（支持多级），若已存在目录返 ErrAlreadyExists，被文件占用返 ErrPathConflict。
func (s *Service) CreateFolder(ctx context.Context, relPath string) (string, error) {
	return withPath(ctx, s, relPath, func(root *safepath.WorkspaceRoot, state pathState) (string, error) {
		if state.isDir {
			return "", ErrAlreadyExists
		}
		if state.file.CurrentVersion > 0 && state.file.DeletedAt == "" {
			return "", ErrPathConflict
		}
		if err := root.MkdirAll(state.name, 0700); err != nil {
			return "", err
		}
		return state.name, nil
	})
}

// SyncFile 校验单个用户路径并同步其真实磁盘状态到数据库，供聊天消息引用校验在事务外预先调用。
// 若目标为目录返 ErrPathConflict，若文件不存在或已软删除返 ErrFileNotFound。
func (s *Service) SyncFile(ctx context.Context, relPath string) (string, error) {
	return withPath(ctx, s, relPath, func(_ *safepath.WorkspaceRoot, state pathState) (string, error) {
		if state.isDir {
			return "", ErrPathConflict
		}
		if state.file.CurrentVersion == 0 || state.file.DeletedAt != "" {
			return "", ErrFileNotFound
		}
		return state.file.Path, nil
	})
}

// GetContent 返回文件详情；若 version <= 0 返回同步后的最新版本，否则读取指定历史快照。
func (s *Service) GetContent(ctx context.Context, relPath string, version int) (FileDetail, error) {
	return withPath(ctx, s, relPath, func(_ *safepath.WorkspaceRoot, state pathState) (FileDetail, error) {
		if state.isDir {
			return FileDetail{}, ErrPathConflict
		}
		key := safepath.PathKey(state.name)
		var (
			rec storage.FileRecord
			ver storage.FileVersionRecord
			err error
		)
		if version <= 0 {
			if state.file.CurrentVersion == 0 || state.file.DeletedAt != "" {
				return FileDetail{}, ErrFileNotFound
			}
			rec = state.file
			ver = storage.FileVersionRecord{
				Version:   rec.CurrentVersion,
				SHA256:    rec.SHA256,
				SizeBytes: rec.SizeBytes,
				MimeType:  rec.MimeType,
				CreatedBy: rec.UpdatedBy,
				CreatedAt: rec.UpdatedAt,
			}
		} else {
			rec, ver, err = s.store.GetFileVersion(ctx, DefaultWorkspaceID, key, version)
			if err != nil {
				return FileDetail{}, err
			}
		}

		kind := classifyByMeta(rec.Path, ver.MimeType)
		detail := FileDetail{
			Path:          rec.Path,
			Name:          path.Base(rec.Path),
			Version:       ver.Version,
			LatestVersion: rec.CurrentVersion,
			SizeBytes:     ver.SizeBytes,
			SHA256:        ver.SHA256,
			MimeType:      ver.MimeType,
			Kind:          kind,
			Editable:      false,
			UpdatedBy:     ver.CreatedBy,
			UpdatedAt:     ver.CreatedAt,
		}

		if ver.SizeBytes <= MaxTextBytes {
			data, err := s.objStore.Get(DefaultWorkspaceID, ver.SHA256)
			if err != nil {
				return FileDetail{}, err
			}
			detectedKind, detectedMime := detectFileKind(rec.Path, data, ver.SizeBytes)
			detail.Kind = detectedKind
			if detail.MimeType == "" || detail.MimeType == "application/octet-stream" {
				detail.MimeType = detectedMime
			}
			if detectedKind == "text" {
				text := string(data)
				detail.Editable = true
				detail.Content = &text
			}
		}
		return detail, nil
	})
}

// OpenRaw 返回只读字节流及安全内联判定，调用方负责关闭 Body。
func (s *Service) OpenRaw(ctx context.Context, relPath string, version int) (*RawStream, error) {
	return withPath(ctx, s, relPath, func(_ *safepath.WorkspaceRoot, state pathState) (*RawStream, error) {
		if state.isDir {
			return nil, ErrPathConflict
		}
		key := safepath.PathKey(state.name)
		var (
			rec storage.FileRecord
			ver storage.FileVersionRecord
			err error
		)
		if version <= 0 {
			if state.file.CurrentVersion == 0 || state.file.DeletedAt != "" {
				return nil, ErrFileNotFound
			}
			rec = state.file
			ver = storage.FileVersionRecord{
				Version:   rec.CurrentVersion,
				SHA256:    rec.SHA256,
				SizeBytes: rec.SizeBytes,
				MimeType:  rec.MimeType,
			}
		} else {
			rec, ver, err = s.store.GetFileVersion(ctx, DefaultWorkspaceID, key, version)
			if err != nil {
				return nil, err
			}
		}

		f, err := s.objStore.Open(DefaultWorkspaceID, ver.SHA256)
		if err != nil {
			return nil, err
		}
		// 读取开头 512 字节做最终安全光栅图片白名单复检，再复位指针。
		head := make([]byte, 512)
		n, readErr := f.Read(head)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			_ = f.Close()
			return nil, readErr
		}
		if _, seekErr := f.Seek(0, io.SeekStart); seekErr != nil {
			_ = f.Close()
			return nil, seekErr
		}
		head = head[:n]
		safeInline := isSafeInlineImage(rec.Path, ver.MimeType, head)
		mimeType := ver.MimeType
		if safeInline {
			mimeType = baseMime(mimeType)
		}
		return &RawStream{
			Path:       rec.Path,
			Name:       path.Base(rec.Path),
			Version:    ver.Version,
			SizeBytes:  ver.SizeBytes,
			MimeType:   mimeType,
			SafeInline: safeInline,
			Body:       f,
		}, nil
	})
}

// SaveText 新建（expectedVersion=0）或在线编辑保存文本文件（上限 2 MB）。
func (s *Service) SaveText(ctx context.Context, in SaveTextInput) (FileDetail, bool, error) {
	normPath, err := safepath.ValidateUserPath(in.Path)
	if err != nil {
		return FileDetail{}, false, ErrInvalidPath
	}
	if in.ExpectedVersion < 0 {
		return FileDetail{}, false, ErrInvalidPath
	}
	data := []byte(in.Content)
	if len(data) > MaxTextBytes {
		return FileDetail{}, false, ErrTooLarge
	}
	operator, err := s.operator(ctx, in.Operator)
	if err != nil {
		return FileDetail{}, false, err
	}

	// 锁外计算哈希并先落盘不可变对象快照，缩短临界区。
	digest, size, err := s.objStore.Put(DefaultWorkspaceID, data)
	if err != nil {
		return FileDetail{}, false, err
	}
	kind, mimeType := detectFileKind(normPath, data, size)
	source := "edit"
	summary := strings.TrimSpace(in.Summary)
	if in.ExpectedVersion == 0 {
		source = "create"
		if summary == "" {
			summary = "创建文本文件"
		}
	} else if summary == "" {
		summary = "在线编辑保存"
	}

	detail, created, err := s.commitWrite(ctx, writeParams{
		normPath:        normPath,
		expectedVersion: in.ExpectedVersion,
		digest:          digest,
		size:            size,
		mimeType:        mimeType,
		kind:            kind,
		inlineData:      data,
		source:          source,
		summary:         summary,
		operator:        operator,
	})
	if err != nil {
		return FileDetail{}, false, err
	}
	if detail.Kind == "text" && detail.SizeBytes <= MaxTextBytes {
		text := in.Content
		detail.Editable = true
		detail.Content = &text
	}
	return detail, created, nil
}

// SaveTextAsAgent 供 Agent 安全文件工具调用：单锁不重入，严格校验操作者、UTF-8 文本、大小上限、
// 乐观锁 expectedVersion 及拒绝覆盖已有二进制文件，提交后标注来源为 "agent"。
func (s *Service) SaveTextAsAgent(ctx context.Context, in SaveTextInput) (FileDetail, bool, error) {
	if err := ctx.Err(); err != nil {
		return FileDetail{}, false, err
	}
	normPath, err := safepath.ValidateUserPath(in.Path)
	if err != nil {
		return FileDetail{}, false, ErrInvalidPath
	}
	if in.ExpectedVersion < 0 {
		return FileDetail{}, false, ErrInvalidPath
	}
	if strings.TrimSpace(in.Operator) == "" {
		return FileDetail{}, false, ErrInvalidOperator
	}
	data := []byte(in.Content)
	if len(data) > MaxAgentTextBytes {
		return FileDetail{}, false, ErrTooLarge
	}
	if bytes.ContainsRune(data, 0) || !utf8.Valid(data) {
		return FileDetail{}, false, ErrBinaryFile
	}
	operator, err := s.operator(ctx, strings.TrimSpace(in.Operator))
	if err != nil {
		return FileDetail{}, false, err
	}

	digest, size, err := s.objStore.Put(DefaultWorkspaceID, data)
	if err != nil {
		return FileDetail{}, false, err
	}
	kind, mimeType := detectFileKind(normPath, data, size)
	if kind != "text" {
		return FileDetail{}, false, ErrBinaryFile
	}
	summary := strings.TrimSpace(in.Summary)
	if summary == "" {
		if in.ExpectedVersion == 0 {
			summary = "Agent 创建文件"
		} else {
			summary = "Agent 更新文件"
		}
	}

	detail, created, err := s.commitWrite(ctx, writeParams{
		normPath:           normPath,
		expectedVersion:    in.ExpectedVersion,
		digest:             digest,
		size:               size,
		mimeType:           mimeType,
		kind:               kind,
		inlineData:         data,
		source:             "agent",
		summary:            summary,
		operator:           operator,
		rejectBinaryTarget: true,
	})
	if err != nil {
		return FileDetail{}, false, err
	}
	text := in.Content
	detail.Editable = true
	detail.Content = &text
	return detail, created, nil
}

// SaveUpload 流式落盘上传文件（上限 20 MB），支持新建或基于 expectedVersion 上传新版本。
func (s *Service) SaveUpload(ctx context.Context, in UploadInput) (FileDetail, bool, error) {
	if in.Reader == nil || in.ExpectedVersion < 0 {
		return FileDetail{}, false, ErrInvalidPath
	}
	targetRaw, err := resolveUploadTarget(in.Path, in.Dir, in.Filename)
	if err != nil {
		return FileDetail{}, false, ErrInvalidPath
	}
	normPath, err := safepath.ValidateUserPath(targetRaw)
	if err != nil {
		return FileDetail{}, false, ErrInvalidPath
	}
	operator, err := s.operator(ctx, in.Operator)
	if err != nil {
		return FileDetail{}, false, err
	}

	// 锁外流式写入对象快照，同时探测超限（20 MB）。
	digest, size, err := s.objStore.PutReader(DefaultWorkspaceID, in.Reader, MaxUploadBytes)
	if err != nil {
		return FileDetail{}, false, err
	}

	var sample []byte
	if size <= MaxTextBytes {
		sample, err = s.objStore.Get(DefaultWorkspaceID, digest)
		if err != nil {
			return FileDetail{}, false, err
		}
	} else {
		f, err := s.objStore.Open(DefaultWorkspaceID, digest)
		if err != nil {
			return FileDetail{}, false, err
		}
		sample = make([]byte, 512)
		n, readErr := f.Read(sample)
		_ = f.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return FileDetail{}, false, readErr
		}
		sample = sample[:n]
	}

	kind, mimeType := detectFileKind(normPath, sample, size)
	summary := strings.TrimSpace(in.Summary)
	if summary == "" {
		if in.ExpectedVersion == 0 {
			summary = "上传文件"
		} else {
			summary = "上传新版本"
		}
	}

	var inlineData []byte
	if size <= MaxTextBytes {
		inlineData = sample
	}
	detail, created, err := s.commitWrite(ctx, writeParams{
		normPath:        normPath,
		expectedVersion: in.ExpectedVersion,
		digest:          digest,
		size:            size,
		mimeType:        mimeType,
		kind:            kind,
		inlineData:      inlineData,
		source:          "upload",
		summary:         summary,
		operator:        operator,
	})
	if err != nil {
		return FileDetail{}, false, err
	}
	if detail.Kind == "text" && detail.SizeBytes <= MaxTextBytes && inlineData != nil {
		text := string(inlineData)
		detail.Editable = true
		detail.Content = &text
	}
	return detail, created, nil
}

// ListVersions 返回指定路径按版本号倒序排列的完整历史列表。
func (s *Service) ListVersions(ctx context.Context, relPath string) (VersionsResult, error) {
	return withPath(ctx, s, relPath, func(_ *safepath.WorkspaceRoot, state pathState) (VersionsResult, error) {
		if state.isDir {
			return VersionsResult{}, ErrPathConflict
		}
		rec, rows, err := s.store.ListFileVersions(ctx, DefaultWorkspaceID, safepath.PathKey(state.name))
		if err != nil {
			return VersionsResult{}, err
		}
		out := make([]FileVersion, 0, len(rows))
		for _, v := range rows {
			out = append(out, FileVersion{
				Version:   v.Version,
				SHA256:    v.SHA256,
				SizeBytes: v.SizeBytes,
				MimeType:  v.MimeType,
				Summary:   v.Summary,
				Source:    v.Source,
				CreatedBy: v.CreatedBy,
				CreatedAt: v.CreatedAt,
			})
		}
		return VersionsResult{
			Path:           rec.Path,
			CurrentVersion: rec.CurrentVersion,
			Versions:       out,
		}, nil
	})
}

// RestoreVersion 无损恢复历史版本：从对象快照取出目标版本正文写回工作区，并生成新版本号。
func (s *Service) RestoreVersion(ctx context.Context, in RestoreInput) (FileDetail, error) {
	normPath, err := safepath.ValidateUserPath(in.Path)
	if err != nil {
		return FileDetail{}, ErrInvalidPath
	}
	if in.TargetVersion <= 0 || in.ExpectedVersion <= 0 {
		return FileDetail{}, ErrVersionNotFound
	}
	operator, err := s.operator(ctx, in.Operator)
	if err != nil {
		return FileDetail{}, err
	}

	// 校验目标历史版本存在并取出元数据。
	_, targetVer, err := s.store.GetFileVersion(ctx, DefaultWorkspaceID, safepath.PathKey(normPath), in.TargetVersion)
	if err != nil {
		return FileDetail{}, err
	}
	// 先确认快照对象存在，避免进入临界区才发现快照损坏。
	var inlineData []byte
	var sample []byte
	if targetVer.SizeBytes <= MaxTextBytes {
		inlineData, err = s.objStore.Get(DefaultWorkspaceID, targetVer.SHA256)
		if err != nil {
			return FileDetail{}, err
		}
		sample = inlineData
	} else {
		f, err := s.objStore.Open(DefaultWorkspaceID, targetVer.SHA256)
		if err != nil {
			return FileDetail{}, err
		}
		sample = make([]byte, 512)
		n, readErr := f.Read(sample)
		_ = f.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return FileDetail{}, readErr
		}
		sample = sample[:n]
	}

	kind, mimeType := detectFileKind(normPath, sample, targetVer.SizeBytes)
	detail, _, err := s.commitWrite(ctx, writeParams{
		normPath:        normPath,
		expectedVersion: in.ExpectedVersion,
		digest:          targetVer.SHA256,
		size:            targetVer.SizeBytes,
		mimeType:        mimeType,
		kind:            kind,
		inlineData:      inlineData,
		source:          "restore",
		summary:         fmt.Sprintf("恢复自 v%d", in.TargetVersion),
		operator:        operator,
	})
	if err != nil {
		return FileDetail{}, err
	}
	if detail.Kind == "text" && detail.SizeBytes <= MaxTextBytes && inlineData != nil {
		text := string(inlineData)
		detail.Editable = true
		detail.Content = &text
	}
	return detail, nil
}

// Delete 删除文件（磁盘删除 + 数据库软删除，保留历史）或删除空目录（非空返 ErrDirNotEmpty）。
func (s *Service) Delete(ctx context.Context, relPath string, expectedVersion int, operator string) (string, error) {
	if expectedVersion < 0 {
		return "", ErrInvalidPath
	}
	op, err := s.operator(ctx, operator)
	if err != nil {
		return "", err
	}
	return withPath(ctx, s, relPath, func(root *safepath.WorkspaceRoot, state pathState) (string, error) {
		if state.isDir {
			entries, err := root.ReadDir(state.name)
			if err != nil {
				return "", err
			}
			if len(entries) > 0 {
				return "", ErrDirNotEmpty
			}
			if err := root.Remove(state.name); err != nil {
				return "", ErrDirNotEmpty
			}
			return state.name, nil
		}

		if state.file.CurrentVersion == 0 || state.file.DeletedAt != "" {
			return "", ErrFileNotFound
		}
		if expectedVersion > 0 {
			if err := state.checkVersion(expectedVersion); err != nil {
				return "", err
			}
		}

		if err := root.Remove(state.name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err := s.store.MarkFileDeleted(ctx, DefaultWorkspaceID, safepath.PathKey(state.name), op, ""); err != nil {
			// 数据库标删失败时尽力从快照恢复磁盘文件。
			if oldData, getErr := s.objStore.Get(DefaultWorkspaceID, state.file.SHA256); getErr == nil {
				_ = root.WriteFileAtomic(state.name, oldData)
			}
			return "", err
		}
		return state.name, nil
	})
}

type writeParams struct {
	normPath        string
	expectedVersion int
	digest          string
	size            int64
	mimeType        string
	kind            string
	inlineData         []byte // 若为空则从 objStore 按 digest 读取写入工作区
	source             string
	summary            string
	operator           string
	rejectBinaryTarget bool
}

func (s *Service) commitWrite(ctx context.Context, p writeParams) (FileDetail, bool, error) {
	type out struct {
		detail  FileDetail
		created bool
	}
	res, err := withPath(ctx, s, p.normPath, func(root *safepath.WorkspaceRoot, state pathState) (out, error) {
		if err := ctx.Err(); err != nil {
			return out{}, err
		}
		if err := state.checkVersion(p.expectedVersion); err != nil {
			return out{}, err
		}
		creating := p.expectedVersion == 0
		if p.rejectBinaryTarget && !creating {
			if state.file.SizeBytes > MaxTextBytes {
				return out{}, ErrBinaryFile
			}
			oldBytes, getErr := s.objStore.Get(DefaultWorkspaceID, state.file.SHA256)
			if getErr != nil {
				return out{}, getErr
			}
			oldKind, _ := detectFileKind(state.file.Path, oldBytes, state.file.SizeBytes)
			if oldKind != "text" || bytes.ContainsRune(oldBytes, 0) || !utf8.Valid(oldBytes) {
				return out{}, ErrBinaryFile
			}
		}

		// 准备写入工作区的字节内容（小文件复用内存，大文件从对象快照读取）。
		data := p.inlineData
		if data == nil {
			var getErr error
			data, getErr = s.objStore.Get(DefaultWorkspaceID, p.digest)
			if getErr != nil {
				return out{}, getErr
			}
		}

		targetPath := state.name
		if creating {
			// 新建必须采用排他创建语义，绝不隐式覆盖。
			if err := root.WriteFileExclusive(targetPath, data); err != nil {
				if errors.Is(err, os.ErrExist) {
					return out{}, &ConflictError{
						Message: "目标文件已存在，请刷新后重试",
						Info: ConflictInfo{
							Path: targetPath, ExpectedVersion: 0, CurrentVersion: state.file.CurrentVersion,
							CurrentUpdatedBy: state.file.UpdatedBy, CurrentUpdatedAt: state.file.UpdatedAt,
						},
					}
				}
				return out{}, err
			}
		} else {
			if err := root.WriteFileAtomic(targetPath, data); err != nil {
				return out{}, err
			}
		}

		rec, _, err := s.store.CommitFileVersion(ctx, storage.CommitVersionInput{
			WorkspaceID: DefaultWorkspaceID,
			Path:        targetPath,
			PathKey:     safepath.PathKey(targetPath),
			SHA256:      p.digest,
			SizeBytes:   p.size,
			MimeType:    p.mimeType,
			Summary:     p.summary,
			Source:      p.source,
			Operator:    p.operator,
		})
		if err != nil {
			// 写库失败时尽力回滚工作区文件，避免磁盘与数据库失配。
			if creating {
				_ = root.Remove(targetPath)
			} else if state.file.SHA256 != "" {
				if oldData, getErr := s.objStore.Get(DefaultWorkspaceID, state.file.SHA256); getErr == nil {
					_ = root.WriteFileAtomic(targetPath, oldData)
				}
			}
			return out{}, err
		}

		detail := FileDetail{
			Path:          rec.Path,
			Name:          path.Base(rec.Path),
			Version:       rec.CurrentVersion,
			LatestVersion: rec.CurrentVersion,
			SizeBytes:     rec.SizeBytes,
			SHA256:        rec.SHA256,
			MimeType:      rec.MimeType,
			Kind:          p.kind,
			Editable:      p.kind == "text" && rec.SizeBytes <= MaxTextBytes,
			UpdatedBy:     rec.UpdatedBy,
			UpdatedAt:     rec.UpdatedAt,
		}
		return out{detail: detail, created: creating}, nil
	})
	return res.detail, res.created, err
}

// resolveUploadTarget 根据显式 path 或 dir + filename 拼装上传目标路径。
// 拒绝带路径分隔符的上传文件名，防止客户端用恶意外层路径覆盖任意位置。
func resolveUploadTarget(explicitPath, dir, filename string) (string, error) {
	if strings.TrimSpace(explicitPath) != "" {
		return explicitPath, nil
	}
	name := strings.TrimSpace(filename)
	if name == "" || strings.ContainsAny(name, `/\`) {
		return "", ErrInvalidPath
	}
	// 单独校验文件名本身不是非法设备名或保留前缀。
	if _, err := safepath.ValidateUserPath(name); err != nil {
		return "", ErrInvalidPath
	}
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "." {
		return name, nil
	}
	normDir, err := safepath.ValidateUserPath(dir)
	if err != nil {
		return "", ErrInvalidPath
	}
	return path.Join(normDir, name), nil
}
