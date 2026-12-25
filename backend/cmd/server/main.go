// Co-Do 后端服务主入口：完成配置加载与密钥隔离、工作目录与 SQLite 初始化、单实例端口抢占与崩溃恢复、
// Agent/聊天/WebSocket 总线装配，以及 5 秒超时预算内的有序优雅停机。
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xertionqwq/co-do/backend/internal/agent"
	"github.com/xertionqwq/co-do/backend/internal/chatsvc"
	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/httpapi"
	"github.com/xertionqwq/co-do/backend/internal/objects"
	"github.com/xertionqwq/co-do/backend/internal/realtime"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	cfg, secrets, err := config.LoadWithSecrets()
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}
	wsRoot, err := safepath.InitWorkspaceRoot(cfg.RepoRoot, cfg.WorkspaceRel)
	if err != nil {
		return errors.New("初始化工作目录失败")
	}
	store, err := storage.Open(cfg.DBPath)
	if err != nil {
		wsRoot.Close()
		return errors.New("打开数据库失败")
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Print("关闭数据库失败")
		}
	}()

	// 初始化后立即释放目录句柄，避免 Windows 阻止外部删除工作目录。
	readmeErr := ensureInitialReadme(store, wsRoot)
	closeErr := wsRoot.Close()
	if readmeErr != nil {
		return errors.New("初始化默认 README.md 失败")
	}
	if closeErr != nil {
		return errors.New("关闭工作目录失败")
	}
	objStore, err := objects.New(cfg.ObjectsDir)
	if err != nil {
		return errors.New("初始化文件快照目录失败")
	}

	frontendPort := 5173
	if raw := strings.TrimSpace(os.Getenv("CODO_FRONTEND_PORT")); raw != "" {
		if p, parseErr := strconv.Atoi(raw); parseErr == nil && p >= 1 && p <= 65535 {
			frontendPort = p
		}
	}
	fileSvc := filesvc.New(cfg.WorkspaceDir, store, objStore)
	hub := realtime.NewHub(func(ctx context.Context, memberID string) (bool, error) {
		return store.HasMember(ctx, filesvc.DefaultWorkspaceID, memberID)
	}, frontendPort, cfg.Port)
	chatSvc := chatsvc.New(store, fileSvc, hub)

	var (
		llmClient         agent.LLMClient
		requireConfigured bool
	)
	if cfg.AgentProvider == "deepseek" {
		if cfg.DeepSeekConfigured {
			llmClient, err = agent.NewDeepSeekClient(agent.DeepSeekOptions{
				BaseURL: cfg.DeepSeekBaseURL,
				Model:   cfg.AgentModel,
				APIKey:  secrets.DeepSeekAPIKey,
			})
			if err != nil {
				return fmt.Errorf("初始化 DeepSeek 客户端失败: %w", err)
			}
		} else {
			// 显式强制 deepseek 但缺 Key：保留占位客户端并在启动 Run 时返 503 且不建 Run。
			llmClient = agent.NewMockClient()
			requireConfigured = true
		}
	} else {
		llmClient = agent.NewMockClient()
	}

	agentSvc := agent.NewService(store, fileSvc, hub, llmClient, agent.Options{
		RequireConfigured:    requireConfigured,
		CheckOfflineTakeover: hub.CheckOfflineTakeover,
	})

	addr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
	// 先抢占监听端口确认进程独占权，再回收遗留运行中任务，防止多开进程误回收另一实例的活跃 Run。
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		hub.Close()
		return fmt.Errorf("HTTP 服务监听失败，地址 %s", addr)
	}
	if err := agentSvc.RecoverInterruptedRuns(context.Background()); err != nil {
		_ = ln.Close()
		hub.Close()
		return fmt.Errorf("回收遗留 Agent 任务失败: %w", err)
	}

	srv := &http.Server{
		Addr: addr,
		Handler: httpapi.NewHandler(httpapi.Deps{
			Config: cfg,
			Store:  store,
			Files:  fileSvc,
			Chat:   chatSvc,
			Agent:  agentSvc,
			Hub:    hub,
		}),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() {
		log.Printf("启动 HTTP 服务 http://%s（Agent 引擎：%s / %s）", srv.Addr, cfg.AgentProvider, cfg.AgentModel)
		done <- srv.Serve(ln)
	}()

	select {
	case err = <-done:
		// 异常退出分支同样保证先回收活跃 Agent Run，再关闭 WebSocket，最后 defer 关闭 SQLite。
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = agentSvc.Close(cleanupCtx)
		cancel()
		hub.Close()
	case <-signals.Done():
		// 统一 5 秒停机预算：先停接新 HTTP 请求并回收全部活跃 Agent Run 终态落盘，再关闭 WebSocket 与数据库。
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if closeErr := agentSvc.Close(ctx); closeErr != nil {
				log.Printf("Agent 停机回收未完全结束: %v", closeErr)
			}
		}()
		go func() {
			defer wg.Done()
			if shutdownErr := srv.Shutdown(ctx); shutdownErr != nil {
				log.Print("优雅停机未完成，强制关闭 HTTP 服务")
				if closeErr := srv.Close(); closeErr != nil {
					log.Print("强制关闭 HTTP 服务失败")
				}
			}
		}()
		wg.Wait()
		hub.Close()
		err = <-done
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("HTTP 服务监听失败，地址 %s", srv.Addr)
	}
	return nil
}

// 即使文件已软删除，曾经纳管过的路径也不应在重启时复活。
func ensureInitialReadme(store *storage.Store, root *safepath.WorkspaceRoot) error {
	_, err := store.GetFileByPathKey(context.Background(), filesvc.DefaultWorkspaceID, "readme.md")
	if errors.Is(err, storage.ErrFileNotFound) {
		return storage.EnsureDefaultReadme(root)
	}
	return err
}
