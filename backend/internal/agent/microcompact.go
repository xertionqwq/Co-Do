package agent

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// 以完整工具步划分热区，多调用的一步只计一次，无工具最终答复不占名额。
func (h replay) hotStart() int64 {
	var start int64
	count := 0
	for i := len(h.rounds) - 1; i >= 0; i-- {
		steps := h.rounds[i].steps
		for j := len(steps) - 1; j >= 0; j-- {
			if len(steps[j].messages) > 1 {
				start = steps[j].firstID
				count++
				if count == 2 {
					return start
				}
			}
		}
	}
	return start
}

func foldedWrite(raw string) (string, bool) {
	var fields map[string]json.RawMessage
	var body string
	if !validObject(raw) || !validSurrogates(raw) || json.Unmarshal([]byte(raw), &fields) != nil ||
		json.Unmarshal(fields["content"], &body) != nil || len(body) <= 512 {
		return raw, false
	}
	fields["content"], _ = json.Marshal(fmt.Sprintf("[已折叠写入正文，原 %d bytes，修改前请重读]", len(body)))
	out, err := json.Marshal(fields)
	return string(out), err == nil
}

func foldedObservation(call ToolCall, output string) string {
	var args struct {
		Path, Dir           string
		StartLine, MaxLines int
	}
	_ = json.Unmarshal([]byte(call.Arguments), &args)
	if args.Path == "" {
		args.Path = args.Dir
	}
	var meta string
	for line := range strings.Lines(output) {
		if len(meta) > 256 {
			break
		}
		if !strings.HasPrefix(line, "version:") && !strings.HasPrefix(line, "range:") {
			break
		}
		meta += " " + runePrefix(strings.TrimSpace(line), 128)
	}
	if call.Name == "read_file" && !strings.Contains(meta, "range:") {
		meta += fmt.Sprintf(" startLine=%d", max(1, args.StartLine))
		if args.MaxLines > 0 {
			meta += fmt.Sprintf(" maxLines=%d", args.MaxLines)
		}
	}
	return fmt.Sprintf("[已折叠 %s path=%q%s 原 %d bytes，需要正文请重读]", call.Name, args.Path, meta, len(output))
}

type foldCandidate struct {
	call   *ToolCall
	result *ChatMessage
}

// 只修改本次回放副本。正文退出请求的同时撤回配对回执，防止旧写入继续授权整写。
func (c foldCandidate) fold() bool {
	switch c.call.Name {
	case "read_file", "search_files", "list_files", "list_drafts":
		if len(c.result.Content) <= 512 {
			return false
		}
		c.result.Content = foldedObservation(*c.call, c.result.Content)
	case "write_file":
		if !c.result.toolOK {
			return false
		}
		args, ok := foldedWrite(c.call.Arguments)
		if !ok {
			return false
		}
		c.call.Arguments = args
	default:
		return false
	}
	c.result.resultID = 0
	return true
}

// microCompact 实现 L1 确定性滞回微压缩（仅改发给模型的内存副本，绝不修改数据库账本）：
// 1) 每步先重放本 Run 已推进到的 microCompactCutoffID 折叠前缀，保证前缀字节稳定以命中 Prompt Cache；
// 2) 仅当水位达到 70% 时按结果事件 ID 顺序批量推进折叠直至压回 45% 或无候选，始终保护最近 2 个完整工具步。
func (x *execution) microCompact(h replay, b inputBudget, remind bool) int {
	hot := h.hotStart()
	var pending []foldCandidate
	for _, r := range h.rounds {
		for _, step := range r.steps {
			if step.firstID >= hot {
				continue
			}
			for i := range step.messages[0].ToolCalls {
				c := foldCandidate{&step.messages[0].ToolCalls[i], &step.messages[i+1]}
				if c.result.resultID <= 0 {
					continue
				}
				if c.result.resultID <= x.microCompactCutoffID {
					c.fold()
				} else {
					pending = append(pending, c)
				}
			}
		}
	}
	raw := x.messageTokens(h.messages(remind)[1:]...)
	if !b.atLeast(raw, 70) {
		return raw
	}
	// 回放按调用顺序排列，推进边界则必须按实际结果编号排列。
	slices.SortFunc(pending, func(a, b foldCandidate) int { return cmp.Compare(a.result.resultID, b.result.resultID) })
	for _, c := range pending {
		id := c.result.resultID
		before := textTokens(c.call.Arguments) + textTokens(c.result.Content)
		if c.fold() {
			x.microCompactCutoffID = id
			raw += textTokens(c.call.Arguments) + textTokens(c.result.Content) - before
			if float64(b.scaled(raw))*100 <= float64(b.available)*45 {
				break
			}
		}
	}
	return raw
}
