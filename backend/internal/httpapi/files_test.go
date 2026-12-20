package httpapi

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xertionqwq/co-do/backend/internal/config"
	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/objects"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func setupFileAPIHandler(t *testing.T) http.Handler {
	t.Helper()
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "workspace_data", "default")
	if err := os.MkdirAll(wsDir, 0700); err != nil {
		t.Fatalf("MkdirAll wsDir failed: %v", err)
	}
	store, err := storage.Open(filepath.Join(tmp, "data", "codo.db"))
	if err != nil {
		t.Fatalf("storage.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	root, err := safepath.OpenWorkspaceRoot(wsDir)
	if err != nil {
		t.Fatalf("OpenWorkspaceRoot failed: %v", err)
	}
	if err := storage.EnsureDefaultReadme(root); err != nil {
		_ = root.Close()
		t.Fatalf("EnsureDefaultReadme failed: %v", err)
	}
	_ = root.Close()

	objStore, err := objects.New(filepath.Join(tmp, "data", "objects"))
	if err != nil {
		t.Fatalf("objects.New failed: %v", err)
	}
	svc := filesvc.New(wsDir, store, objStore)
	return NewHandler(Deps{
		Config: config.Config{
			WorkspaceDir: wsDir,
			WorkspaceRel: "workspace_data/default",
		},
		Store: store,
		Files: svc,
	})
}

func TestFileHTTPFlowConflictAndSecurityHeaders(t *testing.T) {
	h := setupFileAPIHandler(t)

	// 1. GET /api/files 自动纳管 README.md v1
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/files", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/files status=%d body=%s", rec.Code, rec.Body.String())
	}
	var tree filesvc.TreeResult
	if err := json.Unmarshal(rec.Body.Bytes(), &tree); err != nil || tree.TotalFiles != 1 {
		t.Fatalf("unexpected tree body=%s err=%v", rec.Body.String(), err)
	}

	// 2. 越界路径与保留前缀必须通过 query 原样到达并被拒 400
	for _, bad := range []string{"../secret.txt", "C:foo", "CON", ".codo-fake.tmp"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/files/content?path="+url.QueryEscape(bad), nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad path %q expected 400, got %d body=%s", bad, rec.Code, rec.Body.String())
		}
	}

	// 3. PUT /api/files/text 编辑 v1 -> v2，再拿旧 expectedVersion=1 触发 409 + conflict JSON
	rec = httptest.NewRecorder()
	body := `{"path":"README.md","content":"# V2","expectedVersion":1,"summary":"更新标题","operator":"zhangsan"}`
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/files/text", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT v2 status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	stale := `{"path":"README.md","content":"# Stale","expectedVersion":1,"operator":"lisi"}`
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/files/text", strings.NewReader(stale)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got %d body=%s", rec.Code, rec.Body.String())
	}
	var conflictResp struct {
		Error    map[string]string    `json:"error"`
		Conflict filesvc.ConflictInfo `json:"conflict"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conflictResp); err != nil ||
		conflictResp.Error["code"] != "VERSION_CONFLICT" || conflictResp.Conflict.CurrentVersion != 2 {
		t.Fatalf("unexpected conflict JSON: %s", rec.Body.String())
	}

	// 4. POST /api/files/restore 从 v1 无损恢复生成 v3
	rec = httptest.NewRecorder()
	restoreBody := `{"path":"README.md","targetVersion":1,"expectedVersion":2,"operator":"wangwu"}`
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/files/restore", strings.NewReader(restoreBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 5. POST /api/files/upload（刻意把 file 放最前、dir/expectedVersion 放后面，验证乱序 multipart）
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 16, G: 185, B: 129, A: 255})
	_ = png.Encode(&pngBuf, img)

	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "demo.png")
	_, _ = fw.Write(pngBuf.Bytes())
	_ = mw.WriteField("dir", "imgs")
	_ = mw.WriteField("expectedVersion", "0")
	_ = mw.WriteField("operator", "lisi")
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/files/upload", &mp)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload png status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 6. GET /api/files/raw：安全 PNG 允许 inline，且必带 nosniff + CSP: sandbox；download=1 强制 attachment
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/files/raw?path=imgs/demo.png", nil))
	if rec.Code != http.StatusOK ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("Content-Security-Policy") != "sandbox" ||
		!strings.HasPrefix(rec.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("unexpected inline png headers: code=%d headers=%v", rec.Code, rec.Header())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/files/raw?path=imgs/demo.png&download=1", nil))
	if !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("expected attachment on download=1, got %q", rec.Header().Get("Content-Disposition"))
	}

	// 7. 恶意 HTML / SVG 强制 attachment + application/octet-stream + nosniff + CSP: sandbox
	rec = httptest.NewRecorder()
	htmlBody := `{"path":"evil.html","content":"<script>alert(1)</script>","expectedVersion":0}`
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/files/text", strings.NewReader(htmlBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create evil.html status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/files/raw?path=evil.html", nil))
	if rec.Code != http.StatusOK ||
		rec.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("evil.html raw headers unsafe: code=%d headers=%v", rec.Code, rec.Header())
	}

	// 8. 超过 2MB 文本保存返回 413
	rec = httptest.NewRecorder()
	bigPayload := `{"path":"huge.txt","content":"` + strings.Repeat("x", filesvc.MaxTextBytes+10) + `","expectedVersion":0}`
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/files/text", strings.NewReader(bigPayload)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >2MB text, got %d body=%s", rec.Code, rec.Body.String())
	}
}
