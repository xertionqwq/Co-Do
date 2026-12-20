package safepath

import (
	"errors"
	"path"
)

// Dir 返回打开工作空间时的目录名，文件操作仍须通过受限句柄。
func (w *WorkspaceRoot) Dir() string {
	return w.root.Name()
}

// CreateExclusive 补齐父目录并写入新文件，已有文件保持原样。
func CreateExclusive(w *WorkspaceRoot, relPath string, data []byte) error {
	// 先校验完整路径，避免非法文件名也触发建目录。
	rel, err := NormalizeRelPath(relPath)
	if err != nil {
		return err
	}
	if parent := path.Dir(rel); parent != "." {
		if err := w.root.MkdirAll(parent, 0700); err != nil {
			return err
		}
	}
	file, err := w.CreateExclusive(rel)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Close())
}
