package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
)

// FileService 由 filesvc.Service 实现。HTTP 层只负责协议、请求大小和响应头。
type FileService interface {
	ListTree(ctx context.Context) (filesvc.TreeResult, error)
	CreateFolder(ctx context.Context, relPath string) (string, error)
	GetContent(ctx context.Context, relPath string, version int) (filesvc.FileDetail, error)
	OpenRaw(ctx context.Context, relPath string, version int) (*filesvc.RawStream, error)
	SaveText(ctx context.Context, in filesvc.SaveTextInput) (filesvc.FileDetail, bool, error)
	SaveUpload(ctx context.Context, in filesvc.UploadInput) (filesvc.FileDetail, bool, error)
	ListVersions(ctx context.Context, relPath string) (filesvc.VersionsResult, error)
	RestoreVersion(ctx context.Context, in filesvc.RestoreInput) (filesvc.FileDetail, error)
	Delete(ctx context.Context, relPath string, expectedVersion int, operator string) (string, error)
}

const maxFieldBytes = 64 * 1024

var (
	errInvalidRequest = errors.New("请求格式不正确")
	errInvalidVersion = errors.New("版本号不合法")
)

func (d Deps) registerFileRoutes(mux *http.ServeMux) {
	handle := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if pattern == "GET /api/files/raw" {
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Content-Security-Policy", "sandbox")
			}
			if d.Files == nil {
				writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "文件服务暂不可用")
				return
			}
			if err := fn(w, r); err != nil {
				writeFileServiceError(w, err)
			}
		})
	}
	handle("GET /api/files", d.listTree)
	handle("POST /api/folders", d.createFolder)
	handle("GET /api/files/content", d.getContent)
	handle("GET /api/files/raw", d.openRaw)
	handle("PUT /api/files/text", d.saveText)
	handle("POST /api/files/upload", d.saveUpload)
	handle("GET /api/files/versions", d.listVersions)
	handle("POST /api/files/restore", d.restoreVersion)
	handle("DELETE /api/files", d.deleteFile)
}

func writeFileServiceError(w http.ResponseWriter, err error) {
	var conflict *filesvc.ConflictError
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &conflict):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":    map[string]string{"code": "VERSION_CONFLICT", "message": conflict.Message},
			"conflict": conflict.Info,
		})
	case errors.Is(err, filesvc.ErrInvalidPath), errors.Is(err, safepath.ErrInvalidPath):
		writeError(w, http.StatusBadRequest, "INVALID_PATH", "工作空间路径非法或越界")
	case errors.Is(err, filesvc.ErrInvalidOperator):
		writeError(w, http.StatusBadRequest, "INVALID_OPERATOR", "操作者不是当前工作空间成员")
	case errors.Is(err, errInvalidVersion):
		writeError(w, http.StatusBadRequest, "INVALID_VERSION", errInvalidVersion.Error())
	case errors.Is(err, errInvalidRequest):
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", errInvalidRequest.Error())
	case errors.Is(err, filesvc.ErrFileNotFound):
		writeError(w, http.StatusNotFound, "FILE_NOT_FOUND", "文件不存在")
	case errors.Is(err, filesvc.ErrVersionNotFound):
		writeError(w, http.StatusNotFound, "VERSION_NOT_FOUND", "文件版本不存在")
	case errors.Is(err, filesvc.ErrAlreadyExists):
		writeError(w, http.StatusConflict, "ALREADY_EXISTS", "目录已存在")
	case errors.Is(err, filesvc.ErrPathConflict):
		writeError(w, http.StatusConflict, "PATH_CONFLICT", "文件与目录路径冲突")
	case errors.Is(err, filesvc.ErrDirNotEmpty):
		writeError(w, http.StatusConflict, "DIR_NOT_EMPTY", "目录非空，无法删除")
	case errors.Is(err, filesvc.ErrTooLarge), errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", "文件或请求体超过大小限制")
	default:
		// 底层错误可能含有数据库信息或宿主机绝对路径。
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "文件操作失败")
	}
}

// 读完整个受限请求体，避免合法 JSON 后的额外数据绕过大小限制。
func readFileJSON(w http.ResponseWriter, r *http.Request, limit int64, dst any) error {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return requestReadError(err)
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return errInvalidRequest
	}
	return nil
}

func requestReadError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return err
	}
	return errInvalidRequest
}

func parseVersion(value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, errInvalidVersion
	}
	return n, nil
}

// 直接从查询参数取相对路径，保留 .. 等原始路径段供文件服务校验。
func fileQuery(r *http.Request, versionKey string) (url.Values, int, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, 0, errInvalidRequest
	}
	if q.Get("path") == "" {
		return nil, 0, filesvc.ErrInvalidPath
	}
	if versionKey == "" || !q.Has(versionKey) {
		return q, 0, nil
	}
	version, err := parseVersion(q.Get(versionKey))
	return q, version, err
}

func writeFileDetail(w http.ResponseWriter, detail filesvc.FileDetail, created bool) {
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"file": detail})
}

func (d Deps) listTree(w http.ResponseWriter, r *http.Request) error {
	tree, err := d.Files.ListTree(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, tree)
	return nil
}

func (d Deps) createFolder(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Path     string `json:"path"`
		Operator string `json:"operator"`
	}
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	path, err := d.Files.CreateFolder(r.Context(), in.Path)
	if err != nil {
		return err
	}
	d.broadcastFileChanged("folder_created", path, 0, in.Operator)
	writeJSON(w, http.StatusCreated, map[string]string{"path": path})
	return nil
}

func (d Deps) getContent(w http.ResponseWriter, r *http.Request) error {
	q, version, err := fileQuery(r, "version")
	if err != nil {
		return err
	}
	detail, err := d.Files.GetContent(r.Context(), q.Get("path"), version)
	if err != nil {
		return err
	}
	writeFileDetail(w, detail, false)
	return nil
}

func (d Deps) openRaw(w http.ResponseWriter, r *http.Request) error {
	q, version, err := fileQuery(r, "version")
	if err != nil {
		return err
	}
	stream, err := d.Files.OpenRaw(r.Context(), q.Get("path"), version)
	if err != nil {
		return err
	}
	defer stream.Body.Close()

	forceDownload := q.Get("download") == "1" || q.Get("download") == "true"
	disposition, contentType := "attachment", "application/octet-stream"
	if !forceDownload && stream.SafeInline {
		disposition, contentType = "inline", stream.MimeType
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": stream.Name}))
	w.Header().Set("Content-Length", strconv.FormatInt(stream.SizeBytes, 10))
	if _, err := io.Copy(w, stream.Body); err != nil {
		// 已开始传输，不能再向文件内容追加 JSON 错误。
		log.Print("传输文件失败")
	}
	return nil
}

func (d Deps) saveText(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Path            string  `json:"path"`
		Content         *string `json:"content"`
		ExpectedVersion *int    `json:"expectedVersion"`
		Summary         string  `json:"summary"`
		Operator        string  `json:"operator"`
	}
	if err := readFileJSON(w, r, filesvc.MaxTextBytes+256*1024, &in); err != nil {
		return err
	}
	// 允许保存空文件，缺少正文时则不能把原文件清空。
	if in.Content == nil {
		return errInvalidRequest
	}
	if len(*in.Content) > filesvc.MaxTextBytes {
		return filesvc.ErrTooLarge
	}
	if in.ExpectedVersion == nil || *in.ExpectedVersion < 0 {
		return errInvalidVersion
	}
	detail, created, err := d.Files.SaveText(r.Context(), filesvc.SaveTextInput{
		Path: in.Path, Content: *in.Content, ExpectedVersion: *in.ExpectedVersion,
		Summary: in.Summary, Operator: in.Operator,
	})
	if err != nil {
		return err
	}
	action := "updated"
	if created {
		action = "created"
	}
	d.broadcastFileChanged(action, detail.Path, detail.Version, detail.UpdatedBy)
	writeFileDetail(w, detail, created)
	return nil
}

func (d Deps) listVersions(w http.ResponseWriter, r *http.Request) error {
	q, _, err := fileQuery(r, "")
	if err != nil {
		return err
	}
	result, err := d.Files.ListVersions(r.Context(), q.Get("path"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (d Deps) restoreVersion(w http.ResponseWriter, r *http.Request) error {
	var in filesvc.RestoreInput
	if err := readFileJSON(w, r, maxFieldBytes, &in); err != nil {
		return err
	}
	if in.TargetVersion <= 0 || in.ExpectedVersion <= 0 {
		return errInvalidVersion
	}
	detail, err := d.Files.RestoreVersion(r.Context(), in)
	if err != nil {
		return err
	}
	d.broadcastFileChanged("restored", detail.Path, detail.Version, detail.UpdatedBy)
	writeFileDetail(w, detail, false)
	return nil
}

func (d Deps) deleteFile(w http.ResponseWriter, r *http.Request) error {
	q, expected, err := fileQuery(r, "expectedVersion")
	if err != nil {
		return err
	}
	operator := q.Get("operator")
	path, err := d.Files.Delete(r.Context(), q.Get("path"), expected, operator)
	if err != nil {
		return err
	}
	d.broadcastFileChanged("deleted", path, 0, operator)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "path": path})
	return nil
}

func (d Deps) saveUpload(w http.ResponseWriter, r *http.Request) error {
	const maxBody = filesvc.MaxUploadBytes + 1024*1024
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if r.ContentLength > maxBody {
		return filesvc.ErrTooLarge
	}
	reader, err := r.MultipartReader()
	if err != nil {
		return errInvalidRequest
	}

	var in filesvc.UploadInput
	var tmp *os.File
	for {
		// NextPart 会关闭上一段。超限时直接返回，避免关闭 Part 时继续读完整个文件。
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return requestReadError(err)
		}
		name := part.FormName()
		if name == "file" {
			if tmp != nil {
				return errInvalidRequest
			}
			// 浏览器常先发文件再发路径和版本号。先流式暂存，收齐字段后才调用文件服务。
			tmp, err = os.CreateTemp("", ".codo-upload-*")
			if err != nil {
				return err
			}
			defer func() {
				// Windows 下必须先关闭文件再删除。
				tmp.Close()
				if err := os.Remove(tmp.Name()); err != nil {
					log.Print("清理上传临时文件失败")
				}
			}()
			in.Filename = part.FileName()
			n, err := io.Copy(tmp, io.LimitReader(part, filesvc.MaxUploadBytes+1))
			if n > filesvc.MaxUploadBytes {
				return filesvc.ErrTooLarge
			}
			if err != nil {
				var diskErr *os.PathError
				if errors.As(err, &diskErr) {
					return err
				}
				return requestReadError(err)
			}
			continue
		}
		if part.FileName() != "" {
			return errInvalidRequest
		}
		data, err := io.ReadAll(io.LimitReader(part, maxFieldBytes+1))
		if err != nil {
			return requestReadError(err)
		}
		if len(data) > maxFieldBytes {
			return filesvc.ErrTooLarge
		}
		switch name {
		case "path":
			in.Path = string(data)
		case "dir":
			in.Dir = string(data)
		case "expectedVersion":
			in.ExpectedVersion, err = parseVersion(string(data))
			if err != nil {
				return err
			}
		case "summary":
			in.Summary = string(data)
		case "operator":
			in.Operator = string(data)
		}
	}
	if tmp == nil {
		return errInvalidRequest
	}
	// 分块传输时没有 Content-Length，结束边界之后的数据也要计入请求上限。
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return requestReadError(err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	in.Reader = tmp
	detail, created, err := d.Files.SaveUpload(r.Context(), in)
	if err != nil {
		return err
	}
	action := "updated"
	if created {
		action = "created"
	}
	d.broadcastFileChanged(action, detail.Path, detail.Version, detail.UpdatedBy)
	writeFileDetail(w, detail, created)
	return nil
}
