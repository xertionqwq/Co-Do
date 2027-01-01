package config

import "strings"

// EffectiveContextWindow 只在组装请求时解析窗口，公开档案仍保留显式配置的原值。
func EffectiveContextWindow(p AgentModelProfile) int {
	if p.ContextWindow > 0 {
		return p.ContextWindow
	}
	switch p.Model {
	case "deepseek-chat", "deepseek-reasoner", "gpt-4o", "gpt-4.1":
		return 128000
	case "o1", "o3", "o4-mini":
		return 200000
	case "mock-co-do":
		return 64000
	}
	if strings.HasPrefix(p.Model, "claude-") {
		return 200000
	}
	return 32768
}
