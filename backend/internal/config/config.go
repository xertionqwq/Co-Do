// Package config 负责定位唯一仓库根目录、按优先级加载配置（环境变量 > .env > 默认值），
// 校验工作空间目录严格受限于 workspace_data/ 内，并将模型密钥与公开配置物理隔离。
package config

import (
	"bufio"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/safepath"
)

const (
	DefaultDeepSeekBaseURL = "https://api.deepseek.com"
	DefaultDeepSeekModel   = "deepseek-chat"
	DefaultMockModel       = "mock-co-do"
)

// Config 只保存公开运行配置，物理上不包含任何模型密钥原文。
type Config struct {
	RepoRoot           string
	Port               int
	DBPath             string
	ObjectsDir         string
	WorkspaceDir       string
	WorkspaceRel       string
	DeepSeekConfigured bool
	DeepSeekBaseURL    string
	AgentProviderMode  string // "auto" | "deepseek" | "mock"
	AgentProvider      string // 实际生效："deepseek" | "mock"
	AgentModel         string // 实际生效模型名
}

// Secrets 仅承载敏感凭证，与公开 Config 隔离，禁止在日志、JSON 或错误消息中回显。
type Secrets struct {
	DeepSeekAPIKey string `json:"-"`
}

func (Secrets) String() string   { return "[REDACTED]" }
func (Secrets) GoString() string { return "config.Secrets{[REDACTED]}" }

// Load 返回不含密钥的公开配置（向后兼容既有调用方）。
func Load() (Config, error) {
	cfg, _, err := LoadWithSecrets()
	return cfg, err
}

// LoadWithSecrets 同时返回公开配置与独立密钥载体；调用方仅可将 Secrets 注入模型客户端。
func LoadWithSecrets() (Config, Secrets, error) {
	root, err := findRepoRoot()
	if err != nil {
		return Config{}, Secrets{}, err
	}
	values, err := readEnv(filepath.Join(root, ".env"))
	if err != nil {
		return Config{}, Secrets{}, errors.New("无法读取仓库根目录的 .env，请检查权限与格式")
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
		return Config{}, Secrets{}, errors.New("CODO_PORT 必须为 1 到 65535 之间的整数")
	}

	base := filepath.Join(root, "workspace_data")
	dir, err := resolve(root, get("CODO_WORKSPACE_DIR", "workspace_data/default"))
	rel, relErr := filepath.Rel(base, dir)
	name, pathErr := safepath.NormalizeRelPath(rel)
	if err != nil || relErr != nil || pathErr != nil || !safepath.LinkFree(dir) {
		return Config{}, Secrets{}, errors.New("CODO_WORKSPACE_DIR 必须位于仓库 workspace_data 的子目录内，且不得经过链接")
	}

	db, err := resolve(root, get("CODO_DB_PATH", "data/codo.db"))
	if err != nil || contains(base, db) || contains(filepath.Dir(db), dir) || !safepath.LinkFree(db) {
		return Config{}, Secrets{}, errors.New("CODO_DB_PATH 必须指定独立于工作空间的数据库路径，且不得经过链接")
	}
	// 快照默认跟随数据库迁移，不能与会被扫描和编辑的工作目录重叠。
	objectsDir := filepath.Join(filepath.Dir(db), "objects")
	if value := get("CODO_OBJECTS_DIR", ""); value != "" {
		objectsDir, err = resolve(root, value)
	}
	if err != nil || contains(base, objectsDir) || contains(objectsDir, dir) || !safepath.LinkFree(objectsDir) {
		return Config{}, Secrets{}, errors.New("CODO_OBJECTS_DIR 必须独立于工作空间，且不得经过链接")
	}

	apiKey := strings.TrimSpace(get("DEEPSEEK_API_KEY", ""))
	providerMode := strings.ToLower(strings.TrimSpace(get("CODO_AGENT_PROVIDER", "auto")))
	if providerMode == "" {
		providerMode = "auto"
	}
	switch providerMode {
	case "auto", "deepseek", "mock":
	default:
		return Config{}, Secrets{}, errors.New("CODO_AGENT_PROVIDER 仅支持 auto、deepseek 或 mock")
	}

	rawBaseURL := strings.TrimSpace(get("DEEPSEEK_BASE_URL", DefaultDeepSeekBaseURL))
	if rawBaseURL == "" {
		rawBaseURL = DefaultDeepSeekBaseURL
	}
	baseURL, err := ValidateDeepSeekBaseURL(rawBaseURL)
	if err != nil {
		return Config{}, Secrets{}, err
	}

	configuredModel := strings.TrimSpace(get("DEEPSEEK_MODEL", DefaultDeepSeekModel))
	if configuredModel == "" {
		configuredModel = DefaultDeepSeekModel
	}

	effectiveProvider := "mock"
	effectiveModel := DefaultMockModel
	switch providerMode {
	case "deepseek":
		effectiveProvider = "deepseek"
		effectiveModel = configuredModel
	case "auto":
		if apiKey != "" {
			effectiveProvider = "deepseek"
			effectiveModel = configuredModel
		}
	case "mock":
		effectiveProvider = "mock"
		effectiveModel = DefaultMockModel
	}

	cfg := Config{
		RepoRoot:           root,
		Port:               port,
		DBPath:             db,
		ObjectsDir:         objectsDir,
		WorkspaceDir:       dir,
		WorkspaceRel:       "workspace_data/" + name,
		DeepSeekConfigured: apiKey != "",
		DeepSeekBaseURL:    baseURL,
		AgentProviderMode:  providerMode,
		AgentProvider:      effectiveProvider,
		AgentModel:         effectiveModel,
	}
	return cfg, Secrets{DeepSeekAPIKey: apiKey}, nil
}

// ValidateDeepSeekBaseURL 校验正式环境的模型端点 URL，强制 HTTPS 并拒绝凭证泄漏与内网 SSRF 目标。
func ValidateDeepSeekBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !u.IsAbs() {
		return "", errors.New("DEEPSEEK_BASE_URL 必须为合法的绝对 HTTPS 地址")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("DEEPSEEK_BASE_URL 仅允许使用 https 协议")
	}
	if u.User != nil {
		return "", errors.New("DEEPSEEK_BASE_URL 不得包含用户名或密码信息")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("DEEPSEEK_BASE_URL 不得包含查询参数或锚点")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return "", errors.New("DEEPSEEK_BASE_URL 不允许指向本地主机")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return "", errors.New("DEEPSEEK_BASE_URL 不允许指向环回或内网 IP 地址")
		}
	}
	u.Scheme = "https"
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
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
