package filesvc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

var errSnapshot = errors.New("文件快照校验失败")

// 在 Windows 上即使 Lstat 成功，调用者传入的大小写也可能与磁盘不符。
// 每层按目录项确认真实名称，拒绝短名别名和同键多文件。
func agentPath(root *safepath.WorkspaceRoot, raw string) (string, error) {
	name, err := safepath.ValidateUserPath(raw)
	if err != nil || safepath.SensitiveAgentPath(name) {
		return "", ErrInvalidPath
	}
	parts := strings.Split(name, "/")
	parent := ""
	for n, part := range parts {
		entries, err := root.ReadDir(parent)
		if err != nil {
			return "", err
		}
		var match os.DirEntry
		for _, e := range entries {
			if safepath.PathKey(e.Name()) == safepath.PathKey(part) {
				if match != nil {
					return "", ErrPathConflict
				}
				match = e
			}
		}
		if match == nil {
			if _, err := root.Lstat(path.Join(parent, part)); !errors.Is(err, os.ErrNotExist) {
				return "", ErrPathConflict
			}
			return path.Join(parent, strings.Join(parts[n:], "/")), nil
		}
		if match.IsDir() != (n < len(parts)-1) {
			return "", ErrPathConflict
		}
		parent = path.Join(parent, match.Name())
	}
	return parent, nil
}

func (s *Service) inspectLocked(ctx context.Context, root *safepath.WorkspaceRoot, name string) (storage.FileRecord, error) {
	actual, err := agentPath(root, name)
	if err != nil {
		return storage.FileRecord{}, err
	}
	state, err := s.syncSingleFileLocked(ctx, root, actual)
	if err != nil {
		return storage.FileRecord{}, err
	}
	if state.isDir {
		return storage.FileRecord{}, ErrPathConflict
	}
	state.file.Path = state.name
	return state.file, nil
}

// InspectForAgent 返回当前可见的真实文件。不存在时保留已解析的路径，版本为 0。
func (s *Service) InspectForAgent(ctx context.Context, name string) (storage.FileRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := safepath.OpenWorkspaceRoot(s.workspaceDir)
	if err != nil {
		return storage.FileRecord{}, err
	}
	defer root.Close()
	return s.inspectLocked(ctx, root, name)
}

func (s *Service) PutAgentText(name, body string) (string, string, error) {
	name, err := safepath.ValidateUserPath(name)
	if err != nil || safepath.SensitiveAgentPath(name) {
		return "", "", ErrInvalidPath
	}
	if len(body) > MaxAgentTextBytes {
		return "", "", ErrTooLarge
	}
	data := []byte(body)
	kind, mime := detectFileKind(name, data, int64(len(data)))
	if kind != "text" || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", "", ErrBinaryFile
	}
	digest, _, err := s.objStore.Put(DefaultWorkspaceID, data)
	return digest, mime, err
}

func verifyReader(r io.Reader, digest string, size int64) error {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(h.Sum(nil)) != digest {
		return errSnapshot
	}
	return nil
}

// AgentSnapshot 对文本读设置硬上限，避免损坏或被替换的对象造成无界分配。
func (s *Service) AgentSnapshot(digest string, size int64) ([]byte, error) {
	if size < 0 || size > MaxTextBytes {
		return nil, ErrTooLarge
	}
	f, err := s.objStore.Open(DefaultWorkspaceID, digest)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, size+1))
	if err != nil {
		return nil, err
	}
	return data, verifyReader(bytes.NewReader(data), digest, size)
}

func (s *Service) CheckAgentBase(name, digest string, size int64) error {
	if size > MaxTextBytes {
		return ErrBinaryFile
	}
	data, err := s.AgentSnapshot(digest, size)
	if err != nil {
		return err
	}
	if kind, _ := detectFileKind(name, data, size); kind != "text" || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return ErrBinaryFile
	}
	return nil
}
