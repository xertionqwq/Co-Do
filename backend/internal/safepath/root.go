package safepath

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
)

// WorkspaceRoot 不向调用方暴露未经校验的底层句柄。
type WorkspaceRoot struct {
	root *os.Root
}

// InitWorkspaceRoot 只在启动时创建目录。逐级收窄根，防止链接跳到同仓库的其他目录。
func InitWorkspaceRoot(repoRoot, rel string) (*WorkspaceRoot, error) {
	name, err := NormalizeRelPath(rel)
	if err != nil || !strings.HasPrefix(name, "workspace_data/") {
		return nil, ErrInvalidPath
	}
	root, err := os.OpenRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(name, "/") {
		if err := root.Mkdir(part, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			root.Close()
			return nil, err
		}
		child, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = child
	}
	return &WorkspaceRoot{root: root}, nil
}

func OpenWorkspaceRoot(absDir string) (*WorkspaceRoot, error) {
	if !LinkFree(absDir) {
		return nil, ErrInvalidPath
	}
	root, err := os.OpenRoot(absDir)
	if err != nil {
		return nil, err
	}
	return &WorkspaceRoot{root: root}, nil
}

func (w *WorkspaceRoot) Close() error {
	return w.root.Close()
}

func (w *WorkspaceRoot) Open(name string) (*os.File, error) {
	return w.OpenFile(name, os.O_RDONLY, 0)
}

func (w *WorkspaceRoot) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	rel, err := NormalizeRelPath(name)
	if err != nil {
		return nil, err
	}
	return w.root.OpenFile(rel, flag, perm)
}

func (w *WorkspaceRoot) CreateExclusive(name string) (*os.File, error) {
	return w.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
}

func (w *WorkspaceRoot) ReadFile(name string) ([]byte, error) {
	rel, err := NormalizeRelPath(name)
	if err != nil {
		return nil, err
	}
	return w.root.ReadFile(rel)
}

func (w *WorkspaceRoot) Stat(name string) (os.FileInfo, error) {
	rel, err := NormalizeRelPath(name)
	if err != nil {
		return nil, err
	}
	return w.root.Stat(rel)
}

func (w *WorkspaceRoot) Remove(name string) error {
	rel, err := NormalizeRelPath(name)
	if err != nil {
		return err
	}
	return w.root.Remove(rel)
}

func (w *WorkspaceRoot) MkdirAll(name string, perm os.FileMode) error {
	rel, err := NormalizeRelPath(name)
	if err != nil {
		return err
	}
	return w.root.MkdirAll(rel, perm)
}

// ProbeDirWritable 每次重新打开目录，避免旧句柄掩盖目录已被移除的故障。
func ProbeDirWritable(absDir string) (err error) {
	w, err := OpenWorkspaceRoot(absDir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, w.Close()) }()

	// 只有内部探测可以直接访问根目录自身。
	dir, err := w.root.Open(".")
	if err != nil {
		return err
	}
	_, readErr := dir.ReadDir(-1)
	if err := errors.Join(readErr, dir.Close()); err != nil {
		return err
	}

	var nonce [16]byte
	rand.Read(nonce[:])
	name := ".codo-health-" + hex.EncodeToString(nonce[:]) + ".tmp"
	file, err := w.CreateExclusive(name)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString("ok\n")
	closeErr := file.Close()
	return errors.Join(writeErr, closeErr, w.Remove(name))
}
