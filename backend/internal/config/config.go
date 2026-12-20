// Package config 负责定位唯一仓库根目录、按优先级加载配置（环境变量 > .env > 默认值），
// 并校验工作空间目录严格受限于 workspace_data/ 内。
package config

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
)

// Config 只保存启动所需的设置，不保留密钥原文。
type Config struct {
	RepoRoot           string
	Port               int
	DBPath             string
	ObjectsDir         string
	WorkspaceDir       string
	WorkspaceRel       string
	DeepSeekConfigured bool
}

func Load() (Config, error) {
	root, err := findRepoRoot()
	if err != nil {
		return Config{}, err
	}
	values, err := readEnv(filepath.Join(root, ".env"))
	if err != nil {
		return Config{}, errors.New("无法读取仓库根目录的 .env，请检查权限与格式")
	}
	get := func(key, fallback string) string {
		if v, ok := os.LookupEnv(key); ok {
			return v
		}
		if v, ok := values[key]; ok {
			return v
		}
		return fallback
	}

	port, err := strconv.Atoi(strings.TrimSpace(get("CODO_PORT", "8080")))
	if err != nil || port < 1 || port > 65535 {
		return Config{}, errors.New("CODO_PORT 必须为 1 到 65535 之间的整数")
	}

	base := filepath.Join(root, "workspace_data")
	dir, err := resolve(root, get("CODO_WORKSPACE_DIR", "workspace_data/default"))
	rel, relErr := filepath.Rel(base, dir)
	name, pathErr := safepath.NormalizeRelPath(rel)
	if err != nil || relErr != nil || pathErr != nil || !safepath.LinkFree(dir) {
		return Config{}, errors.New("CODO_WORKSPACE_DIR 必须位于仓库 workspace_data 的子目录内，且不得经过链接")
	}

	db, err := resolve(root, get("CODO_DB_PATH", "data/codo.db"))
	if err != nil || contains(base, db) || contains(filepath.Dir(db), dir) || !safepath.LinkFree(db) {
		return Config{}, errors.New("CODO_DB_PATH 必须指定独立于工作空间的数据库路径，且不得经过链接")
	}
	// 快照默认跟随数据库迁移，不能与会被扫描和编辑的工作目录重叠。
	objectsDir := filepath.Join(filepath.Dir(db), "objects")
	if value := get("CODO_OBJECTS_DIR", ""); value != "" {
		objectsDir, err = resolve(root, value)
	}
	if err != nil || contains(base, objectsDir) || contains(objectsDir, dir) || !safepath.LinkFree(objectsDir) {
		return Config{}, errors.New("CODO_OBJECTS_DIR 必须独立于工作空间，且不得经过链接")
	}
	return Config{
		RepoRoot:           root,
		Port:               port,
		DBPath:             db,
		ObjectsDir:         objectsDir,
		WorkspaceDir:       dir,
		WorkspaceRel:       "workspace_data/" + name,
		DeepSeekConfigured: strings.TrimSpace(get("DEEPSEEK_API_KEY", "")) != "",
	}, nil
}

func contains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(rel)
}

func resolve(root, value string) (string, error) {
	value = strings.ReplaceAll(value, "\\", "/")
	// 绝对路径只允许在卷名中出现盘符冒号。
	p := filepath.FromSlash(value)
	if filepath.IsAbs(p) {
		root = filepath.VolumeName(p) + string(filepath.Separator)
		value = strings.TrimPrefix(filepath.ToSlash(p[len(filepath.VolumeName(p)):]), "/")
	}
	rel, err := safepath.NormalizeRelPath(value)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, filepath.FromSlash(rel)), nil
}

func findRepoRoot() (string, error) {
	start := os.Getenv("CODO_REPO_ROOT")
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", errors.New("无法确定仓库起始目录")
	}
	for {
		if regularFile(filepath.Join(dir, "AGENTS.md")) && regularFile(filepath.Join(dir, "backend", "go.mod")) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if start != "" || parent == dir {
			return "", errors.New("未找到同时包含 AGENTS.md 和 backend/go.mod 的仓库根目录")
		}
		dir = parent
	}
}

func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// 只解析本地键值，不改写进程环境，也不执行变量展开或命令。
func readEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	values := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\uFEFF"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, v, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, errors.New("无效的配置行")
		}
		v = strings.TrimSpace(v)
		if len(v) > 0 && (v[0] == '"' || v[0] == '\'') {
			end := strings.LastIndexByte(v, v[0])
			if end == 0 {
				return nil, errors.New("配置引号未闭合")
			}
			v = v[1:end]
		} else {
			v, _, _ = strings.Cut(v, "#")
			v = strings.TrimSpace(v)
		}
		values[key] = v
	}
	return values, scanner.Err()
}
