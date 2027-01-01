package config

import "testing"

func TestEffectiveContextWindow(t *testing.T) {
	for name, want := range map[string]int{
		"deepseek-chat": 128000, "deepseek-reasoner": 128000, "gpt-4o": 128000, "gpt-4.1": 128000,
		"o1": 200000, "o3": 200000, "o4-mini": 200000, "claude-test": 200000, "mock-co-do": 64000,
		"gpt-4o-custom": 32768, "": 32768,
	} {
		p := AgentModelProfile{Model: name}
		if got := EffectiveContextWindow(p); got != want || p.ContextWindow != 0 {
			t.Errorf("%s: %d", name, got)
		}
		p.ContextWindow = 99
		if EffectiveContextWindow(p) != 99 {
			t.Error(name)
		}
	}
}
