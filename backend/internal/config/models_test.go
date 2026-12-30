package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestAgentModelSelection(t *testing.T) {
	testRepo(t)
	t.Setenv("OPENAI_API_KEY", "host-secret")
	if c := mustLoad(t); len(c.Models) != 1 || c.AgentProvider != "mock" {
		t.Fatal(c)
	}
	t.Setenv("OPENAI_MODEL", "gpt")
	if c := mustLoad(t); c.AgentProvider != "openai" {
		t.Fatal(c)
	}
	t.Setenv("DEEPSEEK_API_KEY", "first-secret")
	if c := mustLoad(t); c.AgentProvider != "deepseek" {
		t.Fatal(c)
	}
	t.Setenv("TEAM_API_KEY", "team-secret")
	t.Setenv("CODO_AGENT_MODELS_JSON", `[{"provider":"team","model":"x","apiKeyEnv":"TEAM_API_KEY","baseURL":"https://private.example/v1","includeUsage":false,"isDefault":true}]`)
	c, s, e := LoadWithSecrets()
	if e != nil || c.AgentProvider != "team" || len(c.Models) != 4 || !c.Models[2].IsDefault || c.Models[2].IncludeUsage || s.APIKeys["workspace:team"] != "team-secret" {
		t.Fatal(c, e)
	}
	mock := mockProfile()
	mock.IsDefault = false
	if c.Models[3] != mock || c.Models[0].IsDefault || c.Models[1].IsDefault {
		t.Fatal("自定义默认项应唯一，演示档案排在最后", c.Models)
	}
	data, _ := json.Marshal([]any{c.Models, s})
	for _, v := range []string{"secret", "private.example", "API_KEY", "apiKeyEnv", "baseURL"} {
		if strings.Contains(string(data)+fmt.Sprintf("%v %#v", s, s), v) {
			t.Fatal("配置泄露")
		}
	}
	t.Setenv("CODO_AGENT_PROVIDER", "mock")
	c, s, e = LoadWithSecrets()
	if e != nil || len(c.Models) != 1 || c.Models[0] != mockProfile() || len(s.APIKeys) != 0 {
		t.Fatal(c, e)
	}
	t.Setenv("CODO_AGENT_PROVIDER", "deepseek")
	if c = mustLoad(t); len(c.Models) != 1 || c.Models[0].Provider != "deepseek" || !c.Models[0].Configured || !c.Models[0].IsDefault {
		t.Fatal(c.Models)
	}
	t.Setenv("DEEPSEEK_API_KEY", "")
	if c = mustLoad(t); len(c.Models) != 1 || c.AgentProvider != "deepseek" || c.Models[0].Configured {
		t.Fatal(c)
	}
}

func TestInvalidModelInputs(t *testing.T) {
	testRepo(t)
	const item = `{"provider":"p","model":"x","apiKeyEnv":"TEAM_API_KEY","baseURL":"https://hidden.example","isDefault":true}`
	for _, entry := range []string{item + "," + item, item + "," + strings.Replace(item, `"x"`, `"y"`, 1),
		strings.Replace(item, "TEAM_API_KEY", "PATH", 1), strings.Replace(item, "hidden.example", "[fd00::1]", 1),
		strings.Replace(item, "{", `{"model":"x",`, 1), strings.Replace(item, "{", `{"Model":"x",`, 1),
		strings.Replace(item, "{", `{"allowInsecureForTest":true,`, 1), strings.Replace(item, "true", "null", 1),
		item + "," + strings.NewReplacer(`"x"`, `"y"`, "true", "false", "TEAM_API_KEY", "OTHER_API_KEY").Replace(item)} {
		t.Setenv("CODO_AGENT_MODELS_JSON", "["+entry+"]")
		if _, e := Load(); e == nil || strings.Contains(e.Error(), "hidden.example") {
			t.Fatalf("未安全拒绝配置 %v", e)
		}
	}
}

func TestProviderDialGuard(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:443", "[::ffff:127.0.0.1]:443", "[fe80::1]:443", "[::]:443", "[fd00::1]:80", "169.254.169.254:80", "10.0.0.1:80"} {
		if _, e := DialProviderContext(t.Context(), "tcp", addr); e == nil || !strings.Contains(e.Error(), "禁止") {
			t.Fatal(addr, e)
		}
	}
}

func TestPublicProfileRejectsMisplacedSecrets(t *testing.T) {
	testRepo(t)
	t.Setenv("TEAM_API_KEY", "team-private-secret")
	for _, v := range []string{"TEAM_API_KEY", "team-private-secret", "https://hidden.example"} {
		t.Setenv("CODO_AGENT_MODELS_JSON", fmt.Sprintf(`[{"provider":"p","model":"x","label":%q,"apiKeyEnv":"TEAM_API_KEY","baseURL":"https://hidden.example"}]`, v))
		if _, err := Load(); err == nil || strings.Contains(err.Error(), v) {
			t.Fatal("未阻止敏感字段进入公开档案")
		}
	}
}

func TestAutoKeepsMockWithAndWithoutRealKey(t *testing.T) {
	testRepo(t)
	t.Setenv("OPENAI_MODEL", "chat")
	t.Setenv("OPENAI_API_KEY", "")
	for _, key := range []string{"", "configured-key"} {
		t.Setenv("OPENAI_API_KEY", key)
		cfg, sec, err := LoadWithSecrets()
		if err != nil || len(cfg.Models) != 2 {
			t.Fatal(cfg.Models, err)
		}
		real, mock := cfg.Models[0], cfg.Models[1]
		if real.ID != "openai:chat" || real.Configured != (key != "") || real.IsDefault != real.Configured || mock.IsDefault == real.IsDefault ||
			mock.ID != "mock:mock-co-do" || !mock.Configured || mock.CredentialRef != "" || sec.BaseURLs[mock.ID] != "" {
			t.Fatal(cfg.Models)
		}
	}
}
