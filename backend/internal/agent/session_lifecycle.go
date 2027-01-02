package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

type SessionActionInput struct {
	SessionID        string `json:"-"`
	Operator         string `json:"operator"`
	ExpectedRevision int    `json:"expectedRevision"`
}

type RenameSessionInput struct {
	SessionActionInput
	Title string `json:"title"`
}

func (in *SessionActionInput) UnmarshalJSON(raw []byte) error {
	return decodeSessionAction(raw, in, nil)
}

func (in *RenameSessionInput) UnmarshalJSON(raw []byte) error {
	return decodeSessionAction(raw, &in.SessionActionInput, &in.Title)
}

// 先检查原始字节和代理项，避免标准解码器悄悄替换非法字符。
func decodeSessionAction(raw []byte, in *SessionActionInput, title *string) error {
	text := string(raw)
	if !utf8.ValidString(text) || !validSurrogates(text) {
		if title != nil {
			return ErrInvalidTitle
		}
		return ErrInvalidOperator
	}
	if !checkObject(text, false) {
		return errors.New("会话请求必须是无重复字段的对象")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if title != nil {
		*title = ""
		if v, ok := fields["title"]; ok {
			if json.Unmarshal(v, title) != nil {
				return ErrInvalidTitle
			}
			delete(fields, "title")
		}
	}
	in.Operator, in.ExpectedRevision = "", 0
	if v, ok := fields["operator"]; ok {
		if json.Unmarshal(v, &in.Operator) != nil {
			return ErrInvalidOperator
		}
		delete(fields, "operator")
	}
	if v, ok := fields["expectedRevision"]; ok {
		if json.Unmarshal(v, &in.ExpectedRevision) != nil {
			return ErrInvalidRevision
		}
		delete(fields, "expectedRevision")
	}
	if len(fields) != 0 {
		return errors.New("会话请求包含未知字段")
	}
	return nil
}

func (s *Service) RenameSession(ctx context.Context, in RenameSessionInput) (storage.SessionChange, error) {
	return s.changeSession(ctx, in.SessionActionInput, storage.RenameSession, in.Title)
}

func (s *Service) ArchiveSession(ctx context.Context, in SessionActionInput) (storage.SessionChange, error) {
	return s.changeSession(ctx, in, storage.ArchiveSession, "")
}

func (s *Service) RestoreSession(ctx context.Context, in SessionActionInput) (storage.SessionChange, error) {
	return s.changeSession(ctx, in, storage.RestoreSession, "")
}

func (s *Service) DeleteSession(ctx context.Context, in SessionActionInput) (storage.SessionChange, error) {
	return s.changeSession(ctx, in, storage.DeleteSession, "")
}

// 同步操作只占用启动窗口，不登记运行，也不向后台转交停机计数。
func (s *Service) withSessionReservation(ctx context.Context, sessionID string, fn func() (storage.SessionChange, error)) (storage.SessionChange, error) {
	if err := s.reserve(ctx, sessionID); err != nil {
		return storage.SessionChange{}, err
	}
	defer func() {
		s.releaseStarting(sessionID)
		s.wg.Done()
	}()
	return fn()
}

func (s *Service) changeSession(ctx context.Context, in SessionActionInput, action storage.SessionAction, title string) (storage.SessionChange, error) {
	if s.isClosing() {
		return storage.SessionChange{}, ErrServiceClosing
	}
	in.Operator = strings.TrimSpace(in.Operator)
	if in.Operator == "" {
		return storage.SessionChange{}, ErrInvalidOperator
	}
	if action == storage.RenameSession {
		if !utf8.ValidString(title) || strings.ContainsFunc(title, unicode.IsControl) {
			return storage.SessionChange{}, ErrInvalidTitle
		}
		title = strings.TrimSpace(title)
		if title == "" || utf8.RuneCountInString(title) > 64 {
			return storage.SessionChange{}, ErrInvalidTitle
		}
	}
	return s.withSessionReservation(ctx, in.SessionID, func() (storage.SessionChange, error) {
		out, err := s.store.ChangeAgentSession(ctx, storage.SessionChangeInput{
			WorkspaceID: DefaultWorkspaceID, SessionID: in.SessionID, Operator: in.Operator,
			ExpectedRevision: in.ExpectedRevision, Action: action, Title: title,
		})
		if err != nil || !out.Changed {
			return out, err
		}

		payload := map[string]any{"sessionId": in.SessionID}
		if action == storage.ArchiveSession || action == storage.DeleteSession {
			s.reads.forgetSession(in.SessionID)
			payload["supersededHandoffIds"] = out.SupersededHandoffIDs
			payload["supersededHandoffRequesters"] = out.SupersededHandoffRequesters
		}
		if action == storage.DeleteSession {
			payload["deletedBy"], payload["deletedAt"], payload["revision"] = in.Operator, out.DeletedAt, out.Revision
			s.broadcast("agent.session.deleted", payload)
		} else {
			payload["session"], payload["reason"] = out.Session, string(action)
			s.broadcast("agent.session.updated", payload)
		}
		return out, nil
	})
}
