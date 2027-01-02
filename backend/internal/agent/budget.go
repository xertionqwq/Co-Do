package agent

import (
	"encoding/json"
	"math"

	"github.com/xertionqwq/co-do/backend/internal/config"
)

// 分别向上取整，避免混排内容的小数部分相互抵消。
func textTokens(s string) int {
	ascii, other := 0, 0
	for _, r := range s {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return (ascii*2+6)/7 + (other*3+1)/2
}

func (x *execution) messageTokens(messages ...ChatMessage) int {
	n := 0
	for _, m := range messages {
		n += 4 + textTokens(m.Role) + textTokens(m.Content) + textTokens(m.ToolCallID)
		if sendsReasoning(m, x.RunID, x.Model.Provider, x.Model.Model, x.Model.ReasoningMode) {
			n += 4 + textTokens(m.Reasoning)
		}
		for _, c := range m.ToolCalls {
			n += 12 + textTokens(c.ID) + textTokens(c.Name) + textTokens(c.Arguments)
		}
	}
	return n
}

func outputReserve(window int) int {
	return min(max(window/4, 1024), 16384, window/3)
}

// rawFixed 保留原始值供账单校准；剩余预算允许为负，极小窗口无法承载固定提示词。
type inputBudget struct {
	rawFixed, available int
	scale               float64
}

func (b inputBudget) scaled(raw int) int { return int(math.Ceil(float64(raw) * b.scale)) }

// 窗口为显式 int 配置，避免大窗口在乘以百分数时发生整数溢出。
func (b inputBudget) atLeast(raw, percent int) bool {
	return float64(b.scaled(raw))*100 >= float64(b.available)*float64(percent)
}

func (x *execution) budget(system ChatMessage, tools []ToolSpec) inputBudget {
	window := config.EffectiveContextWindow(x.Model)
	b := inputBudget{rawFixed: x.messageTokens(system), scale: x.tokenScale}
	if b.scale == 0 {
		b.scale = 1
	}
	if len(tools) > 0 {
		raw, err := json.Marshal(map[string]any{"tools": wireTools(tools)})
		if err != nil {
			return b
		}
		b.rawFixed += textTokens(string(raw))
	}
	b.available = window - outputReserve(window) - b.scaled(b.rawFixed)
	return b
}

func (x *execution) calibrate(actual int64) {
	if actual > 0 && x.rawEstAtLastReq > 0 {
		x.tokenScale = min(2.5, max(0.85, float64(actual)/float64(x.rawEstAtLastReq)))
	}
}
