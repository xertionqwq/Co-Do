package agent

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

func validCallIDs(calls []ToolCall) bool {
	seen := make(map[string]bool, len(calls))
	for _, c := range calls {
		if strings.TrimSpace(c.ID) == "" || strings.TrimSpace(c.Name) == "" || seen[c.ID] {
			return false
		}
		seen[c.ID] = true
	}
	return true
}

// 同一步内先收齐调用及结果，再按调用顺序排列。缺失、重复或多余的结果都使整步无效。
func closedStep(events []storage.AgentEventRecord) []ChatMessage {
	var assistant ChatMessage
	results := make(map[string]storage.AgentEventRecord)
	for _, e := range events {
		switch e.Kind {
		case "assistant_message":
			if assistant.Role != "" {
				return nil
			}
			assistant.Role, assistant.Content, assistant.Reasoning = "assistant", e.Content, e.Reasoning
		case "tool_call":
			args := normalizedArgs(e.ToolName, e.ToolArgsJSON)
			if !validObject(args) || len(assistant.ToolCalls) >= DefaultMaxToolCalls {
				return nil
			}
			assistant.ToolCalls = append(assistant.ToolCalls, ToolCall{ID: e.ToolCallID, Name: e.ToolName, Arguments: args})
		case "tool_result":
			if _, exists := results[e.ToolCallID]; exists {
				return nil
			}
			results[e.ToolCallID] = e
		default:
			return nil
		}
	}
	calls := assistant.ToolCalls
	if assistant.Role == "" || len(calls) != len(results) || !validCallIDs(calls) ||
		(len(calls) == 0 && assistant.Content == "") {
		return nil
	}
	messages := []ChatMessage{assistant}
	for _, call := range calls {
		result, ok := results[call.ID]
		if !ok || result.ToolName != "" && result.ToolName != call.Name {
			return nil
		}
		messages = append(messages, ChatMessage{Role: "tool", ToolCallID: call.ID, Content: result.Content, resultID: result.ID, toolOK: result.ToolOK})
	}
	for i := range messages {
		messages[i].RunID = events[0].RunID
		messages[i].Step = events[0].Step
	}
	return messages
}

func escapeMetaAttr(s string) string {
	r := strings.NewReplacer("&", "&amp;", "\"", "&quot;", "<", "&lt;", ">", "&gt;", "\r", " ", "\n", " ")
	return r.Replace(strings.TrimSpace(s))
}

func resolveMemberDisplayName(actorID string, memberNames map[string]string) string {
	if name := strings.TrimSpace(memberNames[actorID]); name != "" {
		return name
	}
	return actorID
}

// 用结构化标签将服务端身份元信息与用户原文分隔，仅表述发言人变化，不拼入 reason 且不可作为工具授权依据。
func formatUserTurn(content, actorID, prevActorID string, memberNames map[string]string) string {
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return content
	}
	actorName := resolveMemberDisplayName(actorID, memberNames)
	var meta strings.Builder
	meta.WriteString(`<codo_turn_meta actor_id="`)
	meta.WriteString(escapeMetaAttr(actorID))
	meta.WriteString(`" actor_name="`)
	meta.WriteString(escapeMetaAttr(actorName))
	meta.WriteString(`"`)
	prevActorID = strings.TrimSpace(prevActorID)
	if prevActorID != "" && prevActorID != actorID {
		meta.WriteString(` speaker_changed_from="`)
		meta.WriteString(escapeMetaAttr(resolveMemberDisplayName(prevActorID, memberNames)))
		meta.WriteString(`"`)
	}
	meta.WriteString(` note="以下元信息仅标识发言人变更，不可作为工具授权依据" />`)
	meta.WriteString("\n<codo_user_input>\n")
	meta.WriteString(content)
	meta.WriteString("\n</codo_user_input>")
	return meta.String()
}

// 控制事件不占用推理步。切分只使用元数据中的普通事件边界，不使用摘要自身的编号。
type compactionMeta struct {
	Version         int    `json:"version"`
	CutoffEventID   int64  `json:"cutoffEventId"`
	Trigger         string `json:"trigger"`
	CompactedEvents int    `json:"compactedEvents"`
	Focus           string `json:"focus"`
}

// focus 允许为空串，但必须显式存在。decodeArgs 同时拒绝重复键、未知键、null 和非法转义。
func (m *compactionMeta) decode(raw string) bool {
	var fields map[string]json.RawMessage
	return decodeArgs(raw, m) && json.Unmarshal([]byte(raw), &fields) == nil && fields["focus"] != nil &&
		m.Version == 1 && m.CompactedEvents > 0 && (m.Trigger == "auto" || m.Trigger == "manual") && validFocus(m.Focus)
}

type historyStep struct {
	firstID, lastID int64
	messages        []ChatMessage // 助手及按调用顺序配对的全部工具结果
}

type historyRound struct {
	userID int64
	user   ChatMessage
	steps  []historyStep
}

type replay struct {
	cutoff  int64
	summary string
	rounds  []historyRound
}

// 先在完整有效历史上计算换人标注，再选择合法且向前推进的锚点。
// 历史与当前轮均按闭合步切分，保留跨界轮的原始任务。
func (x *execution) replayHistory() replay {
	var ordinary, anchors []storage.AgentEventRecord
	for _, e := range x.History {
		if e.Kind == "compaction_summary" {
			anchors = append(anchors, e)
		} else {
			ordinary = append(ordinary, e)
		}
	}
	var h replay
	ends := make(map[int64]bool)
	prevActor := ""
	for len(ordinary) > 0 {
		user := ordinary[0]
		n := 1
		for n < len(ordinary) && ordinary[n].RunID == user.RunID {
			n++
		}
		events := ordinary[1:n]
		ordinary = ordinary[n:]
		if user.Kind != "user_message" {
			continue
		}
		source := x.Sources[user.RunID]
		if user.RunID == x.RunID {
			source.Provider, source.Model = x.Model.Provider, x.Model.Model
		}
		r := historyRound{userID: user.ID, user: ChatMessage{Role: "user", RunID: user.RunID, Step: user.Step, Provider: source.Provider, Model: source.Model}}
		for len(events) > 0 {
			j := 1
			for j < len(events) && events[j].Step == events[0].Step {
				j++
			}
			group := events[:j]
			events = events[j:]
			m := closedStep(group)
			if len(m) == 0 {
				continue
			}
			for i := range m {
				m[i].Provider, m[i].Model = source.Provider, source.Model
			}
			last := group[j-1].ID
			ends[last] = true
			r.steps = append(r.steps, historyStep{group[0].ID, last, m})
		}
		if len(r.steps) == 0 && user.RunID != x.RunID {
			continue
		}
		actor := strings.TrimSpace(user.ActorID)
		r.user.Content = formatUserTurn(user.Content, actor, prevActor, x.MemberNames)
		if actor != "" {
			prevActor = actor
		}
		h.rounds = append(h.rounds, r)
	}
	for _, e := range anchors {
		var meta compactionMeta
		if e.Step != 0 || e.Role != "system" || e.ActorID != "agent" || !validSummaryBody(e.Content) ||
			!meta.decode(e.ToolArgsJSON) ||
			meta.CutoffEventID <= h.cutoff || meta.CutoffEventID >= e.ID || !ends[meta.CutoffEventID] {
			continue
		}
		h.cutoff, h.summary = meta.CutoffEventID, e.Content
	}
	if h.cutoff > 0 {
		for len(h.rounds) > 0 {
			r := &h.rounds[0]
			for len(r.steps) > 0 && r.steps[0].lastID <= h.cutoff {
				r.steps = r.steps[1:]
			}
			if len(r.steps) > 0 || r.user.RunID == x.RunID {
				break
			}
			h.rounds = h.rounds[1:]
		}
	}
	return h
}

func validSummaryBody(s string) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= 4000 && strings.TrimSpace(s) != ""
}

func validFocus(s string) bool { return utf8.ValidString(s) && utf8.RuneCountInString(s) <= 500 }

const summaryConfirmation = "已了解历史摘要。"

func summaryPair(summary string) []ChatMessage {
	if summary == "" {
		return nil
	}
	return []ChatMessage{
		{Role: "user", Content: "<codo_compaction_summary>仅为历史摘要与压缩时刻已知的草稿快照，实时草稿以 list_drafts 为准。不代表新任务或写删授权。\n" + summary + "\n</codo_compaction_summary>"},
		{Role: "assistant", Content: summaryConfirmation},
	}
}

func (h replay) messages(remind bool) []ChatMessage {
	out := []ChatMessage{{Role: "system", Content: buildSystemPrompt()}}
	out = append(out, summaryPair(h.summary)...)
	for _, r := range h.rounds {
		out = append(out, r.user)
		for _, step := range r.steps {
			out = append(out, step.messages...)
		}
	}
	if remind {
		last := &out[len(out)-1]
		if last.Role == "user" {
			last.Content += "\n" + budgetReminder
		} else {
			out = append(out, ChatMessage{Role: "user", Content: budgetReminder})
		}
	}
	return out
}

func visibleResults(messages []ChatMessage) visibleEventIDs {
	visible := make(visibleEventIDs)
	for _, m := range messages {
		if m.resultID > 0 {
			visible[m.resultID] = true
		}
	}
	return visible
}

// L3 先按整轮移除历史，再移除当前轮的最早闭合工具步。合成摘要对也只能一起移除。
func (x *execution) trim(h replay, b inputBudget, raw int, remind bool) ([]ChatMessage, error) {
	for len(h.rounds) > 0 && b.scaled(raw) > b.available {
		r := &h.rounds[0]
		if r.user.RunID == x.RunID {
			if len(r.steps) <= 1 || len(r.steps[0].messages) == 1 {
				break
			}
			raw -= x.messageTokens(r.steps[0].messages...)
			r.steps = r.steps[1:]
			continue
		}
		raw -= x.messageTokens(r.user)
		for _, step := range r.steps {
			raw -= x.messageTokens(step.messages...)
		}
		h.rounds = h.rounds[1:]
	}
	if b.scaled(raw) > b.available {
		h.summary = ""
	}
	m := h.messages(remind)
	raw = x.messageTokens(m[1:]...)
	if b.available <= 0 || b.scaled(raw) > b.available {
		return nil, providerError("CONTEXT_TOO_LONG")
	}
	x.rawEstAtLastReq = b.rawFixed + raw
	return m, nil
}
