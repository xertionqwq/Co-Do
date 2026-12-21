// Package chatsvc 编排默认工作空间的频道管理、群聊消息发送、文件引用校验及实时广播。
package chatsvc

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/filesvc"
	"github.com/xertionqwq/co-do/backend/internal/safepath"
	"github.com/xertionqwq/co-do/backend/internal/storage"
)

const (
	DefaultWorkspaceID = "default"
	MaxChannelNameRune = 32
	MaxChannelDescRune = 120
	MaxMessageRune     = 4000
	MaxFileRefs        = 5
)

var (
	ErrInvalidChannelName   = errors.New("频道名称须为 1 到 32 个字符")
	ErrInvalidMessage       = errors.New("消息正文与文件引用不能同时为空，且正文不超过 4000 字")
	ErrTooManyFileRefs      = errors.New("单条消息最多引用 5 个共享文件")
	ErrInvalidFileRef       = errors.New("文件引用路径或版本号不合法")
	ErrInvalidOperator      = storage.ErrInvalidOperator
	ErrChannelNotFound      = storage.ErrChannelNotFound
	ErrChannelAlreadyExists = storage.ErrChannelAlreadyExists
	ErrReplyNotFound        = storage.ErrReplyNotFound
	ErrFileNotFound         = filesvc.ErrFileNotFound
	ErrVersionNotFound      = filesvc.ErrVersionNotFound
	ErrPathConflict         = filesvc.ErrPathConflict
)

// FileSyncer 在数据库写事务之外执行真实磁盘文件同步，避免单连接 SQLite 自锁。
type FileSyncer interface {
	SyncFile(ctx context.Context, relPath string) (string, error)
}

// Broadcaster 用于在持久化成功后非阻塞推送实时事件。
type Broadcaster interface {
	Broadcast(eventType string, payload any)
}

type CreateChannelInput struct {
	Name        string
	Description string
	Operator    string
}

type FileRefInput struct {
	Path    string `json:"path"`
	Version *int   `json:"version,omitempty"`
}

type SendMessageInput struct {
	ChannelID string         `json:"channelId"`
	SenderID  string         `json:"senderId"`
	Content   string         `json:"content"`
	ReplyToID *int64         `json:"replyToId,omitempty"`
	FileRefs  []FileRefInput `json:"fileRefs,omitempty"`
}

type Service struct {
	store       *storage.Store
	fileSyncer  FileSyncer
	broadcaster Broadcaster
}

func New(store *storage.Store, fileSyncer FileSyncer, broadcaster Broadcaster) *Service {
	return &Service{
		store:       store,
		fileSyncer:  fileSyncer,
		broadcaster: broadcaster,
	}
}

func (s *Service) ListChannels(ctx context.Context) ([]storage.ChannelRecord, error) {
	return s.store.ListChannels(ctx, DefaultWorkspaceID)
}

func (s *Service) CreateChannel(ctx context.Context, in CreateChannelInput) (storage.ChannelRecord, error) {
	name := strings.TrimSpace(in.Name)
	nameLen := utf8.RuneCountInString(name)
	if nameLen < 1 || nameLen > MaxChannelNameRune {
		return storage.ChannelRecord{}, ErrInvalidChannelName
	}
	desc := strings.TrimSpace(in.Description)
	if utf8.RuneCountInString(desc) > MaxChannelDescRune {
		desc = string([]rune(desc)[:MaxChannelDescRune])
	}
	ch, err := s.store.CreateChannel(ctx, storage.CreateChannelInput{
		WorkspaceID: DefaultWorkspaceID,
		Name:        name,
		NameKey:     strings.ToLower(name),
		Description: desc,
		Operator:    strings.TrimSpace(in.Operator),
	})
	if err != nil {
		return storage.ChannelRecord{}, err
	}
	if s.broadcaster != nil {
		s.broadcaster.Broadcast("channel.created", map[string]any{"channel": ch})
	}
	return ch, nil
}

func (s *Service) ListMessages(ctx context.Context, channelID string, afterID *int64, limit int) ([]storage.MessageRecord, bool, error) {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return nil, false, ErrChannelNotFound
	}
	return s.store.ListMessages(ctx, DefaultWorkspaceID, channelID, afterID, limit)
}

func (s *Service) SendMessage(ctx context.Context, in SendMessageInput) (storage.MessageRecord, error) {
	channelID := strings.TrimSpace(in.ChannelID)
	senderID := strings.TrimSpace(in.SenderID)
	content := strings.TrimSpace(in.Content)
	if senderID == "" {
		return storage.MessageRecord{}, ErrInvalidOperator
	}
	if channelID == "" {
		return storage.MessageRecord{}, ErrChannelNotFound
	}
	if content == "" && len(in.FileRefs) == 0 {
		return storage.MessageRecord{}, ErrInvalidMessage
	}
	if utf8.RuneCountInString(content) > MaxMessageRune {
		return storage.MessageRecord{}, ErrInvalidMessage
	}
	if len(in.FileRefs) > MaxFileRefs {
		return storage.MessageRecord{}, ErrTooManyFileRefs
	}
	if in.ReplyToID != nil && *in.ReplyToID <= 0 {
		return storage.MessageRecord{}, ErrInvalidMessage
	}

	// 在数据库写事务之外完成路径安全校验与真实磁盘同步，杜绝单连接自锁。
	refInputs := make([]storage.MessageFileRefInput, 0, len(in.FileRefs))
	for _, ref := range in.FileRefs {
		if ref.Version != nil && *ref.Version <= 0 {
			return storage.MessageRecord{}, ErrInvalidFileRef
		}
		norm, err := safepath.ValidateUserPath(ref.Path)
		if err != nil {
			return storage.MessageRecord{}, ErrInvalidFileRef
		}
		if s.fileSyncer != nil {
			syncedPath, err := s.fileSyncer.SyncFile(ctx, norm)
			if err != nil {
				return storage.MessageRecord{}, err
			}
			norm = syncedPath
		}
		refInputs = append(refInputs, storage.MessageFileRefInput{
			PathKey: safepath.PathKey(norm),
			Version: ref.Version,
		})
	}

	msg, err := s.store.CreateMessage(ctx, storage.CreateMessageInput{
		WorkspaceID: DefaultWorkspaceID,
		ChannelID:   channelID,
		SenderID:    senderID,
		Content:     content,
		ReplyToID:   in.ReplyToID,
		FileRefs:    refInputs,
	})
	if err != nil {
		return storage.MessageRecord{}, err
	}
	if s.broadcaster != nil {
		s.broadcaster.Broadcast("message.created", map[string]any{"message": msg})
	}
	return msg, nil
}
