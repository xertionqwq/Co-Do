package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/agent"
)

func sessionQuery(r *http.Request, keys ...string) (url.Values, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, errInvalidRequest
	}
	for key, values := range q {
		if len(values) != 1 || !slices.Contains(keys, key) {
			return nil, errInvalidRequest
		}
	}
	return q, nil
}

// 保留标题和版本的业务错误，其他解码错误统一按请求格式错误处理。
func readSessionAction(w http.ResponseWriter, r *http.Request, dst any) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxFieldBytes))
	if err != nil {
		return requestReadError(err)
	}
	if err = json.Unmarshal(raw, dst); err != nil {
		if errors.Is(err, agent.ErrInvalidOperator) || errors.Is(err, agent.ErrInvalidTitle) || errors.Is(err, agent.ErrInvalidRevision) {
			return err
		}
		return errInvalidRequest
	}
	return nil
}

func (d Deps) renameAgentSession(w http.ResponseWriter, r *http.Request) error {
	var in agent.RenameSessionInput
	if err := readSessionAction(w, r, &in); err != nil {
		return err
	}
	in.SessionID = strings.TrimSpace(r.PathValue("id"))
	out, err := d.Agent.RenameSession(r.Context(), in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": out.Session, "changed": out.Changed})
	return nil
}

func (d Deps) archiveAgentSession(w http.ResponseWriter, r *http.Request) error {
	var in agent.SessionActionInput
	if err := readSessionAction(w, r, &in); err != nil {
		return err
	}
	in.SessionID = strings.TrimSpace(r.PathValue("id"))
	out, err := d.Agent.ArchiveSession(r.Context(), in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session": out.Session, "supersededHandoffIds": out.SupersededHandoffIDs,
		"supersededHandoffRequesters": out.SupersededHandoffRequesters,
	})
	return nil
}

func (d Deps) restoreAgentSession(w http.ResponseWriter, r *http.Request) error {
	var in agent.SessionActionInput
	if err := readSessionAction(w, r, &in); err != nil {
		return err
	}
	in.SessionID = strings.TrimSpace(r.PathValue("id"))
	out, err := d.Agent.RestoreSession(r.Context(), in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": out.Session})
	return nil
}

func (d Deps) deleteAgentSession(w http.ResponseWriter, r *http.Request) error {
	q, err := sessionQuery(r, "operator", "expectedRevision")
	if err != nil {
		return err
	}
	operator := strings.TrimSpace(q.Get("operator"))
	if operator == "" {
		return agent.ErrInvalidOperator
	}
	revision, err := strconv.ParseUint(q.Get("expectedRevision"), 10, strconv.IntSize-1)
	if err != nil || revision == 0 {
		return agent.ErrInvalidRevision
	}
	in := agent.SessionActionInput{SessionID: strings.TrimSpace(r.PathValue("id")), Operator: operator, ExpectedRevision: int(revision)}
	out, err := d.Agent.DeleteSession(r.Context(), in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true, "sessionId": in.SessionID, "revision": out.Revision, "deletedAt": out.DeletedAt,
		"supersededHandoffIds": out.SupersededHandoffIDs, "supersededHandoffRequesters": out.SupersededHandoffRequesters,
	})
	return nil
}
