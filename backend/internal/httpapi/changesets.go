package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

// 零值代表省略字段。显式 null 不得被 encoding/json 降为全选。
type OptionalPaths []string

func (p *OptionalPaths) UnmarshalJSON(raw []byte) error {
	var paths []string
	if err := json.Unmarshal(raw, &paths); err != nil || paths == nil {
		return errInvalidRequest
	}
	if len(paths) == 0 {
		return storage.ErrEmptySelection
	}
	*p = paths
	return nil
}

func (d Deps) listChangesets(w http.ResponseWriter, r *http.Request) error {
	snap, err := d.Agent.ListChangesets(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, snap)
	return nil
}

func (d Deps) changesetDiff(w http.ResponseWriter, r *http.Request) error {
	paths := r.URL.Query()["path"]
	if len(paths) != 1 || strings.TrimSpace(paths[0]) == "" {
		return errInvalidRequest
	}
	diff, err := d.Agent.ChangesetDiff(r.Context(), r.PathValue("id"), r.PathValue("changesetId"), paths[0])
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, diff)
	return nil
}

// 逐键解码，拒绝重复字段、错误大小写和未知字段，避免选区拼错被当成全选。
func readReview(w http.ResponseWriter, r *http.Request, commit bool) (storage.ReviewInput, error) {
	in := storage.ReviewInput{SessionID: r.PathValue("id"), ChangesetID: r.PathValue("changesetId")}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxFieldBytes))
	if err != nil {
		return in, requestReadError(err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') || !utf8.Valid(body) {
		return in, errInvalidRequest
	}
	var paths OptionalPaths
	fields := map[string]any{"operator": &in.Operator, "expectedRevision": &in.ExpectedRevision, "paths": &paths}
	if commit {
		fields["summary"] = &in.Summary
	}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || fields[key] == nil {
			return in, errInvalidRequest
		}
		if err := dec.Decode(fields[key]); err != nil {
			if errors.Is(err, storage.ErrEmptySelection) {
				return in, err
			}
			return in, errInvalidRequest
		}
		delete(fields, key)
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') || dec.Decode(new(json.RawMessage)) != io.EOF {
		return in, errInvalidRequest
	}
	in.Operator = strings.TrimSpace(in.Operator)
	in.Paths = paths
	return in, nil
}

func (d Deps) reviewChangeset(w http.ResponseWriter, r *http.Request) error {
	commit := strings.HasSuffix(r.Pattern, "/commit")
	in, err := readReview(w, r, commit)
	if err != nil {
		return err
	}
	var out any
	if commit {
		out, err = d.Agent.CommitChangeset(r.Context(), in)
	} else {
		out, err = d.Agent.DiscardChangeset(r.Context(), in)
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func writeReviewError(w http.ResponseWriter, err error) bool {
	var conflict *filesvc.BatchConflictError
	switch {
	case errors.As(err, &conflict):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": map[string]string{"code": "CHANGESET_CONFLICT", "message": conflict.Error()},
			"conflicts": conflict.Conflicts,
		})
	case errors.Is(err, storage.ErrInvalidSelection):
		writeError(w, 400, "INVALID_REQUEST", err.Error())
	case errors.Is(err, storage.ErrEmptySelection):
		writeError(w, 400, "CHANGESET_EMPTY_SELECTION", err.Error())
	case errors.Is(err, storage.ErrForbiddenChangesetAction):
		writeError(w, 403, "FORBIDDEN_CHANGESET_ACTION", err.Error())
	case errors.Is(err, storage.ErrChangesetNotFound):
		writeError(w, 404, "CHANGESET_NOT_FOUND", err.Error())
	case errors.Is(err, storage.ErrChangesetItemNotFound):
		writeError(w, 404, "CHANGESET_ITEM_NOT_FOUND", err.Error())
	case errors.Is(err, storage.ErrChangesetNotPending):
		writeError(w, 409, "CHANGESET_NOT_PENDING", err.Error())
	case errors.Is(err, storage.ErrChangesetRevisionMismatch):
		writeError(w, 409, "CHANGESET_REVISION_MISMATCH", err.Error())
	default:
		return false
	}
	return true
}
