package agent

import (
	"strings"

	"github.com/xertionqwq/co-do/backend/internal/storage"
)

const historyBudget = 48 << 10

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
		if !ok {
			return nil
		}
		messages = append(messages, ChatMessage{Role: "tool", ToolCallID: call.ID, Content: result.Content, resultID: result.ID})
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

func runMessages(events []storage.AgentEventRecord) ([]ChatMessage, string) {
	if len(events) == 0 || events[0].Kind != "user_message" {
		return nil, ""
	}
	messages := []ChatMessage{{Role: "user", RunID: events[0].RunID, Content: events[0].Content}}
	for i := 1; i < len(events); {
		j := i + 1
		for j < len(events) && events[j].Step == events[i].Step {
			j++
		}
		messages = append(messages, closedStep(events[i:j])...)
		i = j
	}
	return messages, strings.TrimSpace(events[0].ActorID)
}

func messageBytes(messages []ChatMessage) int {
	n := 0
	for _, m := range messages {
		n += len(m.Role) + len(m.Content) + len(m.Reasoning) + len(m.ToolCallID)
		for _, c := range m.ToolCalls {
			n += len(c.ID) + len(c.Name) + len(c.Arguments)
		}
	}
	return n
}

func buildMessages(events []storage.AgentEventRecord, currentRunID string) []ChatMessage {
	return buildMessagesWithMembers(events, currentRunID, nil)
}

type preparedRound struct {
	runID    string
	messages []ChatMessage
}

// 同一会话的运行互斥，按事件编号可直接分组。先过滤残缺轮次并计算确定性的发言人切换标注，
// 再倒序按 48 KiB 预算（含元信息标签字节）整轮裁剪、正序发送；当前运行完整保留。
func buildMessagesWithMembers(events []storage.AgentEventRecord, currentRunID string, memberNames map[string]string) []ChatMessage {
	messages, _ := buildContextWithMembers(events, currentRunID, memberNames)
	return messages
}

func buildContextWithMembers(events []storage.AgentEventRecord, currentRunID string, memberNames map[string]string) ([]ChatMessage, visibleEventIDs) {
	var valid []preparedRound
	prevActor := ""
	for i := 0; i < len(events); {
		j := i + 1
		id := events[i].RunID
		for j < len(events) && events[j].RunID == id {
			j++
		}
		round, actorID := runMessages(events[i:j])
		i = j
		if len(round) == 0 || (id != currentRunID && len(round) < 2) {
			continue
		}
		if actorID != "" {
			round[0].Content = formatUserTurn(round[0].Content, actorID, prevActor, memberNames)
			prevActor = actorID
		}
		valid = append(valid, preparedRound{runID: id, messages: round})
	}

	var kept [][]ChatMessage
	remaining := historyBudget
	for i := len(valid) - 1; i >= 0; i-- {
		r := valid[i]
		remaining -= messageBytes(r.messages)
		if r.runID != currentRunID && remaining < 0 {
			break
		}
		kept = append(kept, r.messages)
	}
	out := []ChatMessage{{Role: "system", Content: buildSystemPrompt()}}
	for i := len(kept) - 1; i >= 0; i-- {
		out = append(out, kept[i]...)
	}
	visible := make(visibleEventIDs)
	for _, m := range out {
		if m.resultID > 0 {
			visible[m.resultID] = true
		}
	}
	return out, visible
}
