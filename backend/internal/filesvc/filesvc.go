// Package filesvc 管理默认工作空间的真实文件、不可变快照与版本历史。
package filesvc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"path"
	"strings"
	"sync"

	"github.com/xertionqwq/co-do/backend/internal/objects"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

const (
	DefaultWorkspaceID = "default"
	MaxTextBytes       = 2 * 1024 * 1024
	MaxAgentTextBytes  = 256 * 1024
	MaxUploadBytes     = 20 * 1024 * 1024
)

// 与底层共用错误值，事务内再次校验成员失败时也能直接识别。
var (
	ErrInvalidPath     = safepath.ErrInvalidPath
	ErrInvalidOperator = storage.ErrInvalidOperator
	ErrFileNotFound    = storage.ErrFileNotFound
	ErrVersionNotFound = storage.ErrVersionNotFound
	ErrAlreadyExists   = errors.New("目录已存在")
	ErrPathConflict    = errors.New("文件与目录路径冲突")
	ErrDirNotEmpty     = errors.New("目录非空，无法删除")
	ErrTooLarge        = objects.ErrTooLarge
	ErrBinaryFile      = errors.New("目标文件为二进制或非 UTF-8 文本，禁止以文本方式覆写")
)

type ConflictInfo struct {
	Path             string `json:"path"`
	ExpectedVersion  int    `json:"expectedVersion"`
	CurrentVersion   int    `json:"currentVersion"`
	CurrentUpdatedBy string `json:"currentUpdatedBy"`
	CurrentUpdatedAt string `json:"currentUpdatedAt"`
}

type ConflictError struct {
	Message string
	Info    ConflictInfo
}

func (e *ConflictError) Error() string { return e.Message }

type TreeNode struct {
	Name      string      `json:"name"`
	Path      string      `json:"path"`
	Type      string      `json:"type"`
	Version   int         `json:"version,omitempty"`
	SizeBytes int64       `json:"sizeBytes,omitempty"`
	MimeType  string      `json:"mimeType,omitempty"`
	Kind      string      `json:"kind,omitempty"`
	UpdatedBy string      `json:"updatedBy,omitempty"`
	UpdatedAt string      `json:"updatedAt,omitempty"`
	Children  *[]TreeNode `json:"children,omitempty"`
}

type TreeResult struct {
	WorkspaceID string     `json:"workspaceId"`
	Items       []TreeNode `json:"items"`
	TotalFiles  int        `json:"totalFiles"`
}

type FileDetail struct {
	Path          string  `json:"path"`
	Name          string  `json:"name"`
	Version       int     `json:"version"`
	LatestVersion int     `json:"latestVersion"`
	SizeBytes     int64   `json:"sizeBytes"`
	SHA256        string  `json:"sha256"`
	MimeType      string  `json:"mimeType"`
	Kind          string  `json:"kind"`
	Editable      bool    `json:"editable"`
	UpdatedBy     string  `json:"updatedBy"`
	UpdatedAt     string  `json:"updatedAt"`
	Content       *string `json:"content,omitempty"`
}

type FileVersion struct {
	Version   int    `json:"version"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"sizeBytes"`
	MimeType  string `json:"mimeType"`
	Summary   string `json:"summary"`
	Source    string `json:"source"`
	CreatedBy string `json:"createdBy"`
	CreatedAt string `json:"createdAt"`
}

type VersionsResult struct {
	Path           string        `json:"path"`
	CurrentVersion int           `json:"currentVersion"`
	Versions       []FileVersion `json:"versions"`
}

type RawStream struct {
	Path       string
	Name       string
	Version    int
	SizeBytes  int64
	MimeType   string
	SafeInline bool
	Body       io.ReadCloser
}

type SaveTextInput struct {
	Path            string
	Content         string
	ExpectedVersion int
	Summary         string
	Operator        string
}

type UploadInput struct {
	Path            string
	Dir             string
	Filename        string
	Reader          io.Reader
	ExpectedVersion int
	Summary         string
	Operator        string
}

type RestoreInput struct {
	Path            string
	TargetVersion   int
	ExpectedVersion int
	Operator        string
}

type Service struct {
	mu           sync.Mutex
	workspaceDir string
	store        *storage.Store
	objStore     *objects.Store
}

func New(workspaceDir string, store *storage.Store, objStore *objects.Store) *Service {
	return &Service{workspaceDir: workspaceDir, store: store, objStore: objStore}
}

func (s *Service) operator(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "zhangsan", nil
	}
	ok, err := s.store.HasMember(ctx, DefaultWorkspaceID, id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrInvalidOperator
	}
	return id, nil
}

// 只有目录和当前可见的文件占用路径。软删除记录的版本号由存储层在重建时续接。
type pathState struct {
	name  string
	isDir bool
	file  storage.FileRecord
}

func (p pathState) checkVersion(expected int) error {
	if p.isDir {
		return ErrPathConflict
	}
	if expected == p.file.CurrentVersion {
		return nil
	}
	return &ConflictError{
		Message: "文件版本已变化，请重新加载或保存为副本",
		Info: ConflictInfo{
			Path: p.name, ExpectedVersion: expected, CurrentVersion: p.file.CurrentVersion,
			CurrentUpdatedBy: p.file.UpdatedBy, CurrentUpdatedAt: p.file.UpdatedAt,
		},
	}
}

// 将单路径的同步和后续操作放在同一个临界区，操作结束即释放工作空间句柄。
func withPath[T any](ctx context.Context, s *Service, relPath string, fn func(*safepath.WorkspaceRoot, pathState) (T, error)) (T, error) {
	var zero T
	name, err := safepath.ValidateUserPath(relPath)
	if err != nil {
		return zero, ErrInvalidPath
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := safepath.OpenWorkspaceRoot(s.workspaceDir)
	if err != nil {
		return zero, err
	}
	defer root.Close()
	state, err := s.syncSingleFileLocked(ctx, root, name)
	if err != nil {
		return zero, err
	}
	return fn(root, state)
}

// 大小写敏感的文件系统上，逐段查找真实拼写，避免将别名误判为删除或创建另一份文件。
func resolvePath(root *safepath.WorkspaceRoot, name string) (string, os.FileInfo, error) {
	parts := strings.Split(name, "/")
	parent := ""
	for i, part := range parts {
		current := path.Join(parent, part)
		info, err := root.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			entries, readErr := root.ReadDir(parent)
			if readErr != nil {
				return "", nil, readErr
			}
			for _, entry := range entries {
				if safepath.PathKey(entry.Name()) == safepath.PathKey(part) {
					current = path.Join(parent, entry.Name())
					info, err = root.Lstat(current)
					break
				}
			}
			if errors.Is(err, os.ErrNotExist) {
				return path.Join(parent, strings.Join(parts[i:], "/")), nil, nil
			}
		}
		if err != nil {
			return "", nil, err
		}
		if err := root.EnsureNoSymlinkPath(current); err != nil {
			return "", nil, err
		}
		if i == len(parts)-1 {
			return current, info, nil
		}
		if !info.IsDir() {
			return "", nil, ErrPathConflict
		}
		parent = current
	}
	return "", nil, ErrInvalidPath
}

func (s *Service) syncSingleFileLocked(ctx context.Context, root *safepath.WorkspaceRoot, normPath string) (pathState, error) {
	name, info, err := resolvePath(root, normPath)
	if err != nil {
		return pathState{}, err
	}
	state := pathState{name: name}
	key := safepath.PathKey(name)
	rec, err := s.store.GetFileByPathKey(ctx, DefaultWorkspaceID, key)
	if err != nil && !errors.Is(err, ErrFileNotFound) {
		return pathState{}, err
	}
	if info == nil {
		if rec.CurrentVersion != 0 && rec.DeletedAt == "" {
			err = s.store.MarkFileDeleted(ctx, DefaultWorkspaceID, key, "zhangsan", "")
			return state, err
		}
		return state, nil
	}
	if info.IsDir() {
		state.isDir = true
		return state, nil
	}
	state.file, _, err = s.syncRegularLocked(ctx, root, name, rec)
	return state, err
}

// 小文件只读一次。大文件只保留开头和哈希，内容变化时才流式写快照。
// 本地同步不受 HTTP 上传上限限制，PutReader 内部还需为探测超限多读一个字节。
func (s *Service) syncRegularLocked(ctx context.Context, root *safepath.WorkspaceRoot, name string, rec storage.FileRecord) (storage.FileRecord, string, error) {
	f, err := root.Open(name)
	if err != nil {
		return rec, "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxTextBytes+1))
	if err != nil {
		return rec, "", err
	}
	h := sha256.New()
	size, err := io.Copy(h, io.MultiReader(bytes.NewReader(data), f))
	if err != nil {
		return rec, "", err
	}
	digest := hex.EncodeToString(h.Sum(nil))
	kind, mimeType := detectFileKind(name, data, size)
	active := rec.CurrentVersion > 0 && rec.DeletedAt == ""
	if active && digest == rec.SHA256 {
		return rec, kind, nil
	}

	var stored string
	if size <= MaxTextBytes {
		stored, _, err = s.objStore.Put(DefaultWorkspaceID, data)
	} else {
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return rec, "", err
		}
		stored, _, err = s.objStore.PutReader(DefaultWorkspaceID, f, math.MaxInt64-1)
	}
	if err != nil {
		return rec, "", err
	}
	if stored != digest {
		return rec, "", errors.New("读取期间文件发生变化，请重试")
	}
	source, summary := "sync", "自动纳管本地文件"
	if active {
		source, summary = "external", "同步本地外部修改"
	}
	rec, _, err = s.store.CommitFileVersion(ctx, storage.CommitVersionInput{
		WorkspaceID: DefaultWorkspaceID, Path: name, PathKey: safepath.PathKey(name),
		SHA256: digest, SizeBytes: size, MimeType: mimeType,
		Source: source, Summary: summary, Operator: "zhangsan",
	})
	return rec, kind, err
}
