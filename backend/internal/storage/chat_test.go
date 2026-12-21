package storage

import (
	"encoding/hex"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestChatChannels(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "codo.db")
	t.Run("预设频道", func(t *testing.T) {
		s := openTestStore(t, dbPath)
		channels, err := s.ListChannels(t.Context(), "default")
		if err != nil || len(channels) != 3 {
			t.Fatalf("预设频道错误: %+v, %v", channels, err)
		}
		for i, want := range []struct{ id, name, description string }{
			{"general", "小组讨论", "团队日常沟通、协作分工与文件讨论"},
			{"progress", "进度同步", "阶段成果汇报与版本变更同步"},
			{"tech", "技术交流", "架构设计、实验数据与实现细节讨论"},
		} {
			c := channels[i]
			if c.ID != want.id || c.Name != want.name || c.Description != want.description ||
				c.WorkspaceID != "default" || c.SortOrder != i+1 || c.CreatedBy != "zhangsan" ||
				c.CreatedAt == "" || c.MessageCount != 0 || c.LastMessageID != 0 {
				t.Fatalf("预设频道 %d 错误: %+v", i, c)
			}
		}
		if _, err := s.db.Exec("UPDATE channels SET description = '保留修改' WHERE id = 'general'"); err != nil {
			t.Fatal(err)
		}
	})

	s := openTestStore(t, dbPath)
	ctx := t.Context()
	channels, err := s.ListChannels(ctx, "default")
	if err != nil || len(channels) != 3 || channels[0].Description != "保留修改" {
		t.Fatalf("重新初始化后频道错误: %+v, %v", channels, err)
	}
	empty, err := s.ListChannels(ctx, "other")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("其他工作空间应返回空切片: %#v, %v", empty, err)
	}

	in := CreateChannelInput{
		WorkspaceID: "default", Name: "Go 讨论", NameKey: "go 讨论", Description: "并发",
		Operator: "unknown", NowUTC: "2026-12-20T04:05:06Z",
	}
	if _, err := s.CreateChannel(ctx, in); !errors.Is(err, ErrInvalidOperator) {
		t.Fatalf("非法创建人: %v", err)
	}
	in.Operator = "lisi"
	c, err := s.CreateChannel(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(strings.TrimPrefix(c.ID, "ch-"))
	if err != nil || !strings.HasPrefix(c.ID, "ch-") || len(raw) != 8 {
		t.Fatalf("频道 ID 格式错误: %q", c.ID)
	}
	want := ChannelRecord{
		ID: c.ID, WorkspaceID: in.WorkspaceID, Name: in.Name, Description: in.Description,
		SortOrder: 4, CreatedBy: in.Operator, CreatedAt: in.NowUTC,
	}
	if c != want {
		t.Fatalf("新增频道错误: %+v", c)
	}
	for _, name := range []string{"  gO 讨论 ", "小组讨论"} {
		in.Name, in.NameKey = name, strings.ToLower(strings.TrimSpace(name))
		if _, err := s.CreateChannel(ctx, in); !errors.Is(err, ErrChannelAlreadyExists) {
			t.Fatalf("重名 %q 应返回 ErrChannelAlreadyExists: %v", name, err)
		}
	}
	got, err := s.ListChannels(ctx, "default")
	if err != nil || !slices.Equal(got, append(channels, c)) {
		t.Fatalf("新增后频道列表错误: %+v, %v", got, err)
	}
}

func TestChatSenderChannelAndReply(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "codo.db"))
	ctx := t.Context()
	preview := strings.Repeat("你好🌏", 40)
	root, err := s.CreateMessage(ctx, CreateMessageInput{
		WorkspaceID: "default", ChannelID: "general", SenderID: "lisi", Content: preview + "尾",
	})
	if err != nil || root.ID != 1 || root.FileRefs == nil || root.ReplyToID != nil || root.ReplyTo != nil {
		t.Fatalf("首条消息错误: %+v, %v", root, err)
	}
	zero, missing := int64(0), int64(99)
	for _, tc := range []struct {
		sender, channel string
		reply           *int64
		want            error
	}{
		{"", "general", nil, ErrInvalidOperator},
		{"unknown", "general", nil, ErrInvalidOperator},
		{"zhangsan", "missing", nil, ErrChannelNotFound},
		{"zhangsan", "tech", &root.ID, ErrReplyNotFound},
		{"zhangsan", "general", &zero, ErrReplyNotFound},
		{"zhangsan", "general", &missing, ErrReplyNotFound},
	} {
		_, err := s.CreateMessage(ctx, CreateMessageInput{
			WorkspaceID: "default", ChannelID: tc.channel, SenderID: tc.sender, Content: "回复", ReplyToID: tc.reply,
		})
		if !errors.Is(err, tc.want) {
			t.Fatalf("发送校验 %+v: %v", tc, err)
		}
	}
	if _, _, err := s.ListMessages(ctx, "other", "general", nil, 0); !errors.Is(err, ErrChannelNotFound) {
		t.Fatalf("跨工作空间读取: %v", err)
	}
	empty, more, err := s.ListMessages(ctx, "default", "tech", nil, 0)
	if err != nil || more || empty == nil || len(empty) != 0 {
		t.Fatalf("空频道错误: %#v, %t, %v", empty, more, err)
	}
	reply, err := s.CreateMessage(ctx, CreateMessageInput{
		WorkspaceID: "default", ChannelID: "general", SenderID: "zhangsan", Content: "回复", ReplyToID: &root.ID,
	})
	want := MessageReplyPreview{ID: root.ID, SenderID: root.SenderID, Content: preview}
	if err != nil || reply.ReplyToID == nil || *reply.ReplyToID != root.ID || reply.ReplyTo == nil || *reply.ReplyTo != want {
		t.Fatalf("发送时回复摘要错误: %+v, %v", reply, err)
	}
	got, more, err := s.ListMessages(ctx, "default", "general", nil, 0)
	if err != nil || more || !reflect.DeepEqual(got, []MessageRecord{root, reply}) {
		t.Fatalf("历史消息与发送结果不一致: %+v, %v", got, err)
	}
}

func TestChatFileRefs(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "codo.db"))
	ctx := t.Context()
	const key = "docs/readme.md"
	file := CommitVersionInput{WorkspaceID: "default", Path: "Docs/README.md", PathKey: key, SHA256: "abc"}
	commit := func() {
		t.Helper()
		if _, _, err := s.CommitFileVersion(ctx, file); err != nil {
			t.Fatal(err)
		}
	}
	commit()
	commit()
	in := CreateMessageInput{WorkspaceID: "default", ChannelID: "tech", SenderID: "wangwu"}
	v1, v2 := 1, 2
	in.FileRefs = []MessageFileRefInput{
		{PathKey: key}, {PathKey: key, Version: &v1}, {PathKey: key, Version: &v2}, {PathKey: key, Version: &v1},
	}
	msg, err := s.CreateMessage(ctx, in)
	want := []MessageFileRef{{Path: file.Path, Version: 2}, {Path: file.Path, Version: 1}}
	if err != nil || !slices.Equal(msg.FileRefs, want) {
		t.Fatalf("引用路径、版本或去重顺序错误: %+v, %v", msg, err)
	}

	for _, version := range []int{-1, 0, 3} {
		in.FileRefs = []MessageFileRefInput{{PathKey: key}, {PathKey: key, Version: &version}}
		if _, err := s.CreateMessage(ctx, in); !errors.Is(err, ErrVersionNotFound) {
			t.Fatalf("无效版本 %d: %v", version, err)
		}
	}
	in.FileRefs = []MessageFileRefInput{{PathKey: "missing"}}
	if _, err := s.CreateMessage(ctx, in); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("引用不存在的文件: %v", err)
	}
	file.Path = "docs/Readme.md"
	commit()
	if err := s.MarkFileDeleted(ctx, "default", key, "lisi", ""); err != nil {
		t.Fatal(err)
	}
	in.FileRefs = []MessageFileRefInput{{PathKey: key, Version: &v1}}
	if _, err := s.CreateMessage(ctx, in); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("引用软删除文件的历史版本: %v", err)
	}
	got, more, err := s.ListMessages(ctx, "default", "tech", nil, 0)
	if err != nil || more || !reflect.DeepEqual(got, []MessageRecord{msg}) {
		t.Fatalf("更新和软删除后应只保留原始引用: %+v, %v", got, err)
	}
}

func TestChatMessagePages(t *testing.T) {
	s := openTestStore(t, filepath.Join(t.TempDir(), "codo.db"))
	ctx := t.Context()
	in := CreateMessageInput{WorkspaceID: "default", ChannelID: "general", SenderID: "lisi", Content: "测试"}
	send := func(n int) {
		t.Helper()
		for range n {
			if _, err := s.CreateMessage(ctx, in); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(after *int64, limit int, first, last int64, wantMore bool) {
		t.Helper()
		got, more, err := s.ListMessages(ctx, "default", "general", after, limit)
		if err != nil || got == nil || int64(len(got)) != last-first+1 || more != wantMore {
			t.Fatalf("预期 %d~%d, hasMore=%t，实际 %d 条, hasMore=%t, %v", first, last, wantMore, len(got), more, err)
		}
		for i, m := range got {
			if m.ID != first+int64(i) || m.ChannelID != "general" || m.FileRefs == nil {
				t.Fatalf("第 %d 条消息错误: %+v", i, m)
			}
		}
	}
	send(105)
	check(nil, 0, 6, 105, true)
	check(nil, 5, 101, 105, true)
	after := int64(0)
	check(&after, 100, 1, 100, true)
	after = 100
	check(&after, 3, 101, 103, true)
	after = 103
	check(&after, 2, 104, 105, false)
	after = 105
	check(&after, 100, 106, 105, false)

	in.ChannelID = "tech"
	send(1)
	channels, err := s.ListChannels(ctx, "default")
	if err != nil || len(channels) != 3 || channels[0].MessageCount != 105 || channels[0].LastMessageID != 105 ||
		channels[1].MessageCount != 0 || channels[1].LastMessageID != 0 ||
		channels[2].MessageCount != 1 || channels[2].LastMessageID != 106 {
		t.Fatalf("各频道的消息统计错误: %+v, %v", channels, err)
	}
	check(&after, 100, 106, 105, false)

	// 继续写入，验证上限与跨频道产生的 ID 间隔。
	in.ChannelID = "general"
	send(201)
	check(nil, 201, 108, 307, true)
	check(&after, 201, 107, 306, true)
}
