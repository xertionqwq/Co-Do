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
		info, err := root.Lstat(part)
		if err != nil || !plainFileOrDir(info) || !info.IsDir() {
			root.Close()
			return nil, errors.Join(ErrInvalidPath, err)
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

// Lstat 返回末段自身的属性，调用方可用它识别链接。
func (w *WorkspaceRoot) Lstat(name string) (os.FileInfo, error) {
	rel, err := NormalizeRelPath(name)
	if err != nil {
		return nil, err
	}
	return w.root.Lstat(rel)
}

// EnsureNoSymlinkPath 逐级检查已有路径，包含目标自身。允许新建尚不存在的部分。
func (w *WorkspaceRoot) EnsureNoSymlinkPath(name string) error {
	_, err := w.checkedPath(name)
	return err
}

func (w *WorkspaceRoot) checkedPath(name string) (string, error) {
	rel, err := NormalizeRelPath(name)
	if err != nil {
		return "", err
	}
	// os.Root 允许指向根内的链接，工作空间还要防止这类路径别名。
	for i := 0; i <= len(rel); i++ {
		if i < len(rel) && rel[i] != '/' {
			continue
		}
		info, err := w.root.Lstat(rel[:i])
		if errors.Is(err, os.ErrNotExist) {
			return rel, nil
		}
		if err != nil {
			return "", err
		}
		if !plainFileOrDir(info) {
			return "", ErrInvalidPath
		}
	}
	return rel, nil
}

// ReadDir 仅在列目录时允许空串或点表示根目录，隐藏内部临时文件及特殊条目。
func (w *WorkspaceRoot) ReadDir(dirRel string) ([]os.DirEntry, error) {
	rel := "."
	if dirRel != "" && dirRel != "." {
		var err error
		rel, err = w.checkedPath(dirRel)
		if err != nil {
			return nil, err
		}
	}
	dir, err := w.root.Open(rel)
	if err != nil {
		return nil, err
	}
	entries, readErr := dir.ReadDir(-1)
	if err := errors.Join(readErr, dir.Close()); err != nil {
		return nil, err
	}
	visible := entries[:0]
	for _, entry := range entries {
		if reservedPrefix(entry.Name()) || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if plainFileOrDir(info) {
			visible = append(visible, entry)
		}
	}
	return visible, nil
}

func (w *WorkspaceRoot) Open(name string) (*os.File, error) {
	return w.OpenFile(name, os.O_RDONLY, 0)
}

func (w *WorkspaceRoot) OpenFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	rel, err := w.checkedPath(name)
	if err != nil {
		return nil, err
	}
	return w.root.OpenFile(rel, flag, perm)
}

func (w *WorkspaceRoot) CreateExclusive(name string) (*os.File, error) {
	return w.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
}

func (w *WorkspaceRoot) ReadFile(name string) ([]byte, error) {
	rel, err := w.checkedPath(name)
	if err != nil {
		return nil, err
	}
	return w.root.ReadFile(rel)
}

func (w *WorkspaceRoot) Stat(name string) (os.FileInfo, error) {
	rel, err := w.checkedPath(name)
	if err != nil {
		return nil, err
	}
	return w.root.Stat(rel)
}

func (w *WorkspaceRoot) Remove(name string) error {
	rel, err := w.checkedPath(name)
	if err != nil {
		return err
	}
	return w.root.Remove(rel)
}

// Mkdir 只创建一级，批量补偿时据此精确区分既有目录和本批创建的目录。
func (w *WorkspaceRoot) Mkdir(name string, perm os.FileMode) error {
	rel, err := w.checkedPath(name)
	if err != nil {
		return err
	}
	return w.root.Mkdir(rel, perm)
}

func (w *WorkspaceRoot) MkdirAll(name string, perm os.FileMode) error {
	rel, err := w.checkedPath(name)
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

	// 探测原始目录是否可读，无需过滤条目。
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
