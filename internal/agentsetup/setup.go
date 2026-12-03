// Package agentsetup tells, from an agent's own files and the environment, whether it is set up
// and which models it is configured with (docs/agent-models.md). It never runs the agent, so it
// works on a new computer before anything is configured, and it never returns a credential: only
// whether one exists.
package agentsetup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// State is an agent's setup (D2).
type State string

const (
	// Missing: the program is not installed (decided by the runner's check, not here).
	Missing State = "missing"
	// NotConfigured: installed, with no login, key or provider found.
	NotConfigured State = "not-configured"
	// Configured: a login, key or provider was found.
	Configured State = "configured"
	// Unknown: the setup cannot be read without running the agent.
	Unknown State = "unknown"
)

// Model sources, also used by the API for models it adds (learned from an agent, added in Mob).
const (
	SourceConfig  = "config"  // listed in the agent's configuration
	SourceBuiltin = "builtin" // always accepted by the agent (Claude Code's aliases)
)

// Model is one model the agent can be given.
type Model struct {
	// ID is what the agent takes (Pi and OpenCode: provider/model).
	ID       string `json:"id"`
	Provider string `json:"provider,omitempty"`
	Label    string `json:"label,omitempty"`
	Source   string `json:"source"`
}

// Setup is what detection found.
type Setup struct {
	State State `json:"setup"`
	// Detail says what to do when the agent is not set up, or why the setup is unknown.
	Detail string  `json:"setupDetail,omitempty"`
	Models []Model `json:"models,omitempty"`
	// Default is the agent's own default model, when it names a configured one.
	Default string `json:"defaultModel,omitempty"`
	// Problems are things found wrong in the agent's configuration (an unknown default, a file
	// that is not valid JSON).
	Problems []string `json:"problems,omitempty"`
}

// IDs are the models' IDs, in order.
func (s Setup) IDs() []string {
	ids := make([]string, 0, len(s.Models))
	for _, m := range s.Models {
		ids = append(ids, m.ID)
	}
	return ids
}

func (s *Setup) add(m Model) {
	if m.ID == "" || slices.ContainsFunc(s.Models, func(x Model) bool { return x.ID == m.ID }) {
		return
	}
	s.Models = append(s.Models, m)
}

func (s *Setup) problem(format string, args ...any) {
	s.Problems = append(s.Problems, fmt.Sprintf(format, args...))
}

// Env is where detection looks: the home folder, the environment and, on macOS, the keychain.
type Env struct {
	Home   string
	Getenv func(string) string
	GOOS   string
	// Keychain reports whether a generic-password item exists (macOS); nil checks none.
	Keychain func(service string) bool
}

// System is this process's environment.
func System() Env {
	home, _ := os.UserHomeDir()
	e := Env{Home: home, Getenv: os.Getenv, GOOS: runtime.GOOS}
	if runtime.GOOS == "darwin" {
		e.Keychain = func(service string) bool {
			// Without -w only the item's attributes are printed (discarded), never its secret.
			return exec.Command("/usr/bin/security", "find-generic-password", "-s", service).Run() == nil
		}
	}
	return e
}

func (e Env) env(name string) string {
	if e.Getenv == nil {
		return ""
	}
	return strings.TrimSpace(e.Getenv(name))
}

// dir is $variable, else Home joined with elems.
func (e Env) dir(variable string, elems ...string) string {
	if v := e.env(variable); v != "" {
		return v
	}
	return filepath.Join(append([]string{e.Home}, elems...)...)
}

// providerKeys are environment variables that set up a built-in provider of Pi or OpenCode.
var providerKeys = map[string]string{
	"anthropic": "ANTHROPIC_API_KEY", "openai": "OPENAI_API_KEY", "google": "GEMINI_API_KEY",
	"deepseek": "DEEPSEEK_API_KEY", "openrouter": "OPENROUTER_API_KEY", "xai": "XAI_API_KEY",
	"groq": "GROQ_API_KEY", "mistral": "MISTRAL_API_KEY",
}

// envProviders are the built-in providers whose key variable is set.
func (e Env) envProviders() []string {
	var out []string
	for p, v := range providerKeys {
		if e.env(v) != "" || (p == "google" && e.env("GOOGLE_API_KEY") != "") {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// readJSON reads path into v. A missing file is not an error (ok false); an unreadable or invalid
// one is reported in s.
func readJSON(s *Setup, path string, v any) (ok bool) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		s.problem("cannot read %s: %v", path, err)
		return false
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		return false
	}
	if strings.HasSuffix(path, ".jsonc") || bytes.Contains(data, []byte("//")) || bytes.Contains(data, []byte("/*")) {
		data = jsonc(data)
	}
	if err := json.Unmarshal(data, v); err != nil {
		s.problem("%s is not valid JSON: %v", path, err)
		return false
	}
	return true
}

// filled reports whether a JSON value is set: a non-empty string, a non-empty object or array, true.
func filled(raw json.RawMessage) bool {
	switch t := strings.TrimSpace(string(raw)); t {
	case "", "null", `""`, "{}", "[]", "false":
		return false
	}
	return true
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// jsonc turns JSON with comments and trailing commas into JSON.
func jsonc(in []byte) []byte {
	var out []byte
	inString, escaped := false, false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if inString {
			out = append(out, c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch {
		case c == '"':
			inString = true
			out = append(out, c)
		case c == '/' && i+1 < len(in) && in[i+1] == '/':
			for i < len(in) && in[i] != '\n' {
				i++
			}
			out = append(out, '\n')
		case c == '/' && i+1 < len(in) && in[i+1] == '*':
			i += 2
			for i+1 < len(in) && !(in[i] == '*' && in[i+1] == '/') {
				i++
			}
			i++
		case c == '}' || c == ']':
			// Drop a trailing comma before the closing bracket.
			j := len(out) - 1
			for j >= 0 && (out[j] == ' ' || out[j] == '\t' || out[j] == '\n' || out[j] == '\r') {
				j--
			}
			if j >= 0 && out[j] == ',' {
				out = append(out[:j], out[j+1:]...)
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}

// For detects a supported agent by name (config.json's runners); label names it in messages.
func For(name, label string, e Env) Setup {
	switch name {
	case "pi":
		return Pi(e)
	case "codex":
		return Codex(e)
	case "claude":
		return Claude(e, "")
	case "opencode":
		return OpenCode(e)
	}
	return Unreadable(label)
}

// Unreadable is the setup of an agent whose configuration mobd cannot read (DeepSeek Harness).
func Unreadable(label string) Setup {
	return Setup{State: Unknown, Detail: label + " composes its setup when it starts, so mobd cannot read it; a chat shows whether it works"}
}
