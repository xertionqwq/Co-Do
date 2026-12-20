package safepath

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path"
)

// Dir 返回打开工作空间时的目录名，文件操作仍须通过受限句柄。
func (w *WorkspaceRoot) Dir() string {
	return w.root.Name()
}

// CreateExclusive 补齐父目录并写入新文件，已有文件保持原样。
func CreateExclusive(w *WorkspaceRoot, relPath string, data []byte) error {
	return w.WriteFileExclusive(relPath, data)
}

// WriteFileExclusive 排他创建文件。只有成功创建后才负责失败清理。
func (w *WorkspaceRoot) WriteFileExclusive(name string, data []byte) error {
	rel, err := w.prepareWrite(name)
	if err != nil {
		return err
	}
	return w.writeNew(rel, data)
}

// WriteFileAtomic 在同一目录完成写入、同步和关闭，再一次性替换目标。
// 即使 Windows 因文件占用拒绝重命名，也只清理本次创建的临时文件。
func (w *WorkspaceRoot) WriteFileAtomic(name string, data []byte) error {
	rel, err := w.prepareWrite(name)
	if err != nil {
		return err
	}
	info, err := w.root.Lstat(rel)
	if err == nil && info.IsDir() {
		return &os.PathError{Op: "write", Path: rel, Err: os.ErrExist}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	tmp := path.Join(path.Dir(rel), ".codo-write-"+hex.EncodeToString(nonce[:])+".tmp")
	if err := w.writeNew(tmp, data); err != nil {
		return err
	}
	if err := w.root.Rename(tmp, rel); err != nil {
		return errors.Join(err, w.root.Remove(tmp))
	}
	return nil
}

// 先校验完整路径，避免非法文件名也触发建目录。
func (w *WorkspaceRoot) prepareWrite(name string) (string, error) {
	rel, err := w.checkedPath(name)
	if err != nil {
		return "", err
	}
	if parent := path.Dir(rel); parent != "." {
		if err := w.root.MkdirAll(parent, 0700); err != nil {
			return "", err
		}
	}
	return rel, nil
}

// writeNew 只接收已校验的路径。os.File.Write 在短写时也会返回错误。
func (w *WorkspaceRoot) writeNew(rel string, data []byte) error {
	file, err := w.root.OpenFile(rel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, w.root.Remove(rel))
	}
	return nil
}
