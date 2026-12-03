package agentsetup

import (
	"encoding/json"
	"path/filepath"
)

// ClaudeDir is Claude Code's folder: $CLAUDE_CONFIG_DIR, else ~/.claude.
func ClaudeDir(e Env) string { return e.dir("CLAUDE_CONFIG_DIR", ".claude") }

// ClaudeAliases are always accepted by Claude Code, whatever the account.
var ClaudeAliases = []string{"opus", "sonnet", "haiku"}

// Claude: signed in or given a key, by any of the ways Claude Code accepts. model is its default as
// the runner reads it (all the settings files Claude loads); "" reads the personal settings only.
func Claude(e Env, model string) Setup {
	var s Setup
	dir := ClaudeDir(e)
	var settings struct {
		Env          map[string]string `json:"env"`
		APIKeyHelper string            `json:"apiKeyHelper"`
		Model        string            `json:"model"`
	}
	readJSON(&s, filepath.Join(dir, "settings.json"), &settings)
	set := func(name string) bool { return settings.Env[name] != "" || e.env(name) != "" }
	ok := set("ANTHROPIC_API_KEY") || set("ANTHROPIC_AUTH_TOKEN") || settings.APIKeyHelper != "" ||
		set("CLAUDE_CODE_USE_BEDROCK") || set("CLAUDE_CODE_USE_VERTEX") ||
		fileExists(filepath.Join(dir, ".credentials.json"))
	if !ok {
		// The account Claude signed in with: ~/.claude.json, or in the config folder when it is moved.
		for _, f := range []string{filepath.Join(e.Home, ".claude.json"), filepath.Join(dir, ".claude.json")} {
			var state map[string]json.RawMessage
			if readJSON(&Setup{}, f, &state) && filled(state["oauthAccount"]) {
				ok = true
				break
			}
		}
	}
	if !ok && e.Keychain != nil {
		ok = e.Keychain("Claude Code-credentials")
	}
	if model == "" {
		model = settings.Model
	}
	if m := e.env("ANTHROPIC_MODEL"); m != "" {
		model = m
	}
	for _, a := range ClaudeAliases {
		s.add(Model{ID: a, Source: SourceBuiltin})
	}
	if model != "" {
		s.Default = model
		s.add(Model{ID: model, Source: SourceConfig})
	}
	if ok {
		s.State = Configured
	} else {
		s.State = NotConfigured
		s.Detail = "Claude Code is not signed in: run claude and /login, or set ANTHROPIC_API_KEY"
	}
	return s
}
