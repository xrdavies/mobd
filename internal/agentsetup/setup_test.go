package agentsetup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// home makes a home folder with files (path relative to home → content) and an Env on it.
func home(t *testing.T, files map[string]string, env map[string]string) Env {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Env{Home: dir, Getenv: func(k string) string { return env[k] }}
}

func TestPiModelsFromProvidersAndDefault(t *testing.T) {
	e := home(t, map[string]string{
		".pi/agent/models.json": `{"providers": {
			"detoken-cc": {"apiKey": "sk-x", "models": [{"id": "claude-opus-5-5", "name": "opus"}, {"id": "claude-sonnet-5-5"}]},
			"unused": {"models": [{"id": "m"}]}}}`,
		".pi/agent/settings.json": "\xef\xbb\xbf" + `{"defaultProvider": "detoken-cc", "defaultModel": "claude-sonnet-5-5"}`,
		".pi/agent/auth.json":     `{}`,
	}, nil)
	s := Pi(e)
	if s.State != Configured || s.Default != "detoken-cc/claude-sonnet-5-5" || len(s.Problems) != 0 {
		t.Fatalf("%+v", s)
	}
	if got := s.IDs(); !slices.Equal(got, []string{"detoken-cc/claude-opus-5-5", "detoken-cc/claude-sonnet-5-5"}) {
		t.Fatalf("models %v", got)
	}
	if s.Models[0].Label != "opus" || s.Models[0].Provider != "detoken-cc" {
		t.Fatalf("%+v", s.Models[0])
	}
}

// Found on the Mac Studio: a default naming a provider that no longer exists (D3).
func TestPiDefaultWithoutItsProviderIsAProblem(t *testing.T) {
	e := home(t, map[string]string{
		".pi/agent/models.json":   `{"providers": {"p": {"apiKey": "k", "models": [{"id": "m"}]}}}`,
		".pi/agent/settings.json": `{"defaultProvider": "relay", "defaultModel": "gpt-6.1-sol"}`,
	}, nil)
	s := Pi(e)
	if s.Default != "" || slices.Contains(s.IDs(), "relay/gpt-6.1-sol") || len(s.Problems) != 1 || !strings.Contains(s.Problems[0], "relay") {
		t.Fatalf("%+v", s)
	}
}

func TestPiSignedInOrKeyVariable(t *testing.T) {
	s := Pi(home(t, map[string]string{".pi/agent/auth.json": `{"anthropic": {"type": "oauth"}}`, ".pi/agent/settings.json": `{"defaultProvider": "anthropic", "defaultModel": "claude-opus-5-5"}`}, nil))
	if s.State != Configured || s.Default != "anthropic/claude-opus-5-5" {
		t.Fatalf("%+v", s)
	}
	if s := Pi(home(t, nil, map[string]string{"OPENAI_API_KEY": "k"})); s.State != Configured {
		t.Fatalf("%+v", s)
	}
	if s := Pi(home(t, nil, nil)); s.State != NotConfigured || s.Detail == "" {
		t.Fatalf("%+v", s)
	}
	moved := home(t, map[string]string{"elsewhere/auth.json": `{"openai": {"key": "k"}}`}, nil)
	moved.Getenv = func(k string) string {
		if k == "PI_CODING_AGENT_DIR" {
			return filepath.Join(moved.Home, "elsewhere")
		}
		return ""
	}
	if s := Pi(moved); s.State != Configured {
		t.Fatalf("PI_CODING_AGENT_DIR: %+v", s)
	}
}

func TestCodex(t *testing.T) {
	e := home(t, map[string]string{
		".codex/config.toml": "model_provider = \"OpenAI\"\nmodel = \"gpt-6.1-sol\" # chat\n[profiles.fast]\nmodel = \"gpt-6-mini\"\n",
		".codex/auth.json":   `{"OPENAI_API_KEY": "sk-x"}`,
	}, nil)
	s := Codex(e)
	if s.State != Configured || s.Default != "gpt-6.1-sol" || !slices.Equal(s.IDs(), []string{"gpt-6.1-sol", "gpt-6-mini"}) {
		t.Fatalf("%+v", s)
	}
	if s := Codex(home(t, map[string]string{".codex/auth.json": `{"OPENAI_API_KEY": null, "tokens": {"id_token": "t"}}`}, nil)); s.State != Configured {
		t.Fatalf("ChatGPT login: %+v", s)
	}
	envKey := home(t, map[string]string{".codex/config.toml": "model_provider = \"ds\"\n[model_providers.ds]\nenv_key = \"DS_KEY\"\n"}, map[string]string{"DS_KEY": "k"})
	if s := Codex(envKey); s.State != Configured {
		t.Fatalf("env_key: %+v", s)
	}
	if s := Codex(home(t, map[string]string{".codex/auth.json": `{"OPENAI_API_KEY": null}`}, nil)); s.State != NotConfigured {
		t.Fatalf("%+v", s)
	}
}

func TestClaude(t *testing.T) {
	gateway := home(t, map[string]string{".claude/settings.json": `{"env": {"ANTHROPIC_BASE_URL": "https://gw", "ANTHROPIC_AUTH_TOKEN": "t"}, "model": "sonnet"}`}, nil)
	s := Claude(gateway, "")
	if s.State != Configured || s.Default != "sonnet" || !slices.Equal(s.IDs(), []string{"opus", "sonnet", "haiku"}) {
		t.Fatalf("%+v", s)
	}
	oauth := home(t, map[string]string{".claude.json": `{"oauthAccount": {"emailAddress": "x"}}`}, nil)
	if s := Claude(oauth, "claude-fable-5-2"); s.State != Configured || s.Default != "claude-fable-5-2" || len(s.Models) != 4 {
		t.Fatalf("oauth: %+v", s)
	}
	keychain := home(t, nil, nil)
	keychain.Keychain = func(service string) bool { return service == "Claude Code-credentials" }
	if s := Claude(keychain, ""); s.State != Configured {
		t.Fatalf("keychain: %+v", s)
	}
	if s := Claude(home(t, map[string]string{".claude.json": `{"customApiKeyResponses": {}}`}, nil), ""); s.State != NotConfigured {
		t.Fatalf("%+v", s)
	}
}

func TestOpenCode(t *testing.T) {
	e := home(t, map[string]string{
		".config/opencode/opencode.jsonc": `{
			// my providers
			"model": "local/qwen-coder",
			"provider": {"local": {"options": {"baseURL": "http://x"}, "models": {"qwen-coder": {"name": "Qwen"}, "llama": {},}}},
		}`,
		".local/share/opencode/auth.json": `{"ttt": {"type": "api", "key": "k"}}`,
	}, nil)
	s := OpenCode(e)
	if s.State != Configured || s.Default != "local/qwen-coder" || !slices.Equal(s.IDs(), []string{"local/llama", "local/qwen-coder"}) || len(s.Problems) != 0 {
		t.Fatalf("%+v", s)
	}
	// Found on the Mac Studio: a key in the provider's options and no models listed.
	keyOnly := home(t, map[string]string{".config/opencode/opencode.json": `{"provider": {"anthropic": {"options": {"apiKey": "k", "baseURL": "https://x"}}}}`}, nil)
	if s := OpenCode(keyOnly); s.State != Configured || len(s.Models) != 0 {
		t.Fatalf("%+v", s)
	}
	if s := OpenCode(home(t, nil, nil)); s.State != NotConfigured {
		t.Fatalf("%+v", s)
	}
}

func TestBrokenFilesAreProblemsNotFailures(t *testing.T) {
	s := Pi(home(t, map[string]string{".pi/agent/models.json": `{"providers": `}, nil))
	if s.State != NotConfigured || len(s.Problems) != 1 || !strings.Contains(s.Problems[0], "not valid JSON") {
		t.Fatalf("%+v", s)
	}
}

func TestUnreadable(t *testing.T) {
	if s := For("dsh", "DeepSeek Harness", home(t, nil, nil)); s.State != Unknown || !strings.Contains(s.Detail, "DeepSeek Harness") {
		t.Fatalf("%+v", s)
	}
}
