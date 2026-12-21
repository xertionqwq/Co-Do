// Co-Do 后端服务主入口：完成配置加载、工作目录与 SQLite 初始化、WebSocket 总线装配、HTTP 监听及 5 秒超时并行优雅停机。
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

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
	cfg, err := config.Load()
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
	readmeErr := storage.EnsureDefaultReadme(wsRoot)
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

	srv := &http.Server{
		Addr: fmt.Sprintf("127.0.0.1:%d", cfg.Port),
		Handler: httpapi.NewHandler(httpapi.Deps{
			Config: cfg,
			Store:  store,
			Files:  fileSvc,
			Chat:   chatSvc,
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
		log.Printf("启动 HTTP 服务 http://%s", srv.Addr)
		done <- srv.ListenAndServe()
	}()

	select {
	case err = <-done:
		hub.Close()
	case <-signals.Done():
		// 统一 5 秒停机预算：并行关闭全部 WebSocket 长连接与 HTTP 监听，防止被 Hijack 连接卡死停机。
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			hub.Close()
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
		err = <-done
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("HTTP 服务监听失败，地址 %s", srv.Addr)
	}
	return nil
}
