// Package objects 提供基于 SHA-256 的本地内容寻址对象快照存储（方案 1A）。
// 所有快照均为不可变文件，写入采用同目录排他临时文件 + Sync + Rename 保证落盘完整。
package objects

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
)

var (
	ErrNotFound      = errors.New("对象快照不存在")
	ErrTooLarge      = errors.New("文件体积超出限制")
	ErrInvalidDigest = errors.New("无效的对象摘要或工作空间标识")
)

// Store 管理 <baseDir>/<workspaceID>/<sha256[:2]>/<sha256> 结构下的只读历史快照。
type Store struct {
	baseDir string
}

// New 初始化对象快照目录，校验目录路径不经过符号链接。
func New(baseDir string) (*Store, error) {
	abs, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, err
	}
	if !safepath.LinkFree(abs) {
		return nil, safepath.ErrInvalidPath
	}
	if err := os.MkdirAll(abs, 0700); err != nil {
		return nil, err
	}
	return &Store{baseDir: abs}, nil
}

// Put 将内存字节切片落盘为不可变对象快照，相同内容幂等去重。
func (s *Store) Put(workspaceID string, data []byte) (string, int64, error) {
	if !validWorkspaceID(workspaceID) {
		return "", 0, ErrInvalidDigest
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	target, err := s.objectPath(workspaceID, digest)
	if err != nil {
		return "", 0, err
	}
	if info, statErr := os.Stat(target); statErr == nil && info.Mode().IsRegular() && info.Size() == int64(len(data)) {
		return digest, int64(len(data)), nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return "", 0, err
	}
	tmpPath, err := writeTempFile(filepath.Dir(target), data)
	if err != nil {
		return "", 0, err
	}
	if err := finalizeObject(tmpPath, target); err != nil {
		return "", 0, err
	}
	return digest, int64(len(data)), nil
}

// PutReader 以流式方式一边计算 SHA-256 一边写入临时文件，避免大文件占满内存。
// 超过 maxBytes 时立即停止读取、删除临时文件并返回 ErrTooLarge。
func (s *Store) PutReader(workspaceID string, r io.Reader, maxBytes int64) (string, int64, error) {
	if !validWorkspaceID(workspaceID) {
		return "", 0, ErrInvalidDigest
	}
	if maxBytes < 0 {
		return "", 0, ErrTooLarge
	}
	stagingDir := filepath.Join(s.baseDir, workspaceID, "_tmp")
	if err := os.MkdirAll(stagingDir, 0700); err != nil {
		return "", 0, err
	}
	tmpFile, tmpPath, err := createTempExclusive(stagingDir)
	if err != nil {
		return "", 0, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	limited := io.LimitReader(r, maxBytes+1)
	n, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), limited)
	if copyErr != nil {
		_ = tmpFile.Close()
		return "", 0, copyErr
	}
	if n > maxBytes {
		_ = tmpFile.Close()
		return "", 0, ErrTooLarge
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", 0, err
	}
	if err := tmpFile.Close(); err != nil {
		return "", 0, err
	}

	digest := hex.EncodeToString(hasher.Sum(nil))
	target, err := s.objectPath(workspaceID, digest)
	if err != nil {
		return "", 0, err
	}
	if info, statErr := os.Stat(target); statErr == nil && info.Mode().IsRegular() && info.Size() == n {
		return digest, n, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return "", 0, err
	}
	if err := finalizeObject(tmpPath, target); err != nil {
		return "", 0, err
	}
	cleanup = false
	return digest, n, nil
}

// Get 读取完整快照字节内容。
func (s *Store) Get(workspaceID, sha256Hex string) ([]byte, error) {
	f, err := s.Open(workspaceID, sha256Hex)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// Open 返回指定快照的只读文件句柄，便于流式下载。
func (s *Store) Open(workspaceID, sha256Hex string) (*os.File, error) {
	target, err := s.objectPath(workspaceID, sha256Hex)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return f, err
}

func (s *Store) objectPath(workspaceID, sha256Hex string) (string, error) {
	if !validWorkspaceID(workspaceID) || !validSHA256(sha256Hex) {
		return "", ErrInvalidDigest
	}
	return filepath.Join(s.baseDir, workspaceID, sha256Hex[:2], sha256Hex), nil
}

func validWorkspaceID(id string) bool {
	if id == "" || len(id) > 64 || strings.HasPrefix(id, ".") || strings.HasPrefix(id, "_") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func createTempExclusive(dir string) (*os.File, string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, "", err
	}
	name := ".codo-obj-" + hex.EncodeToString(nonce[:]) + ".tmp"
	full := filepath.Join(dir, name)
	f, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, "", err
	}
	return f, full, nil
}

func writeTempFile(dir string, data []byte) (string, error) {
	f, tmpPath, err := createTempExclusive(dir)
	if err != nil {
		return "", err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

func finalizeObject(tmpPath, target string) error {
	if err := os.Rename(tmpPath, target); err != nil {
		// 并发写同哈希对象时，若目标已就绪则删掉临时文件并视为成功。
		if info, statErr := os.Stat(target); statErr == nil && info.Mode().IsRegular() {
			_ = os.Remove(tmpPath)
			return nil
		}
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
