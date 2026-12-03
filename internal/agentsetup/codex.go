package agentsetup

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// CodexDir is Codex's folder: $CODEX_HOME, else ~/.codex.
func CodexDir(e Env) string { return e.dir("CODEX_HOME", ".codex") }

// codexTables reads config.toml's quoted string values, by table ("" is the top level). Codex's
// TOML is simple enough; anything that is not a quoted string is left out.
func codexTables(e Env) map[string]map[string]string {
	tables := map[string]map[string]string{}
	f, err := os.Open(filepath.Join(CodexDir(e), "config.toml"))
	if err != nil {
		return tables
	}
	defer f.Close()
	table := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			table = strings.Trim(line, "[] ")
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		if v, err := strconv.Unquote(strings.TrimSpace(stripComment(value))); err == nil {
			if tables[table] == nil {
				tables[table] = map[string]string{}
			}
			tables[table][strings.TrimSpace(key)] = v
		}
	}
	return tables
}

// stripComment drops a trailing # comment outside a quoted string.
func stripComment(v string) string {
	quoted := false
	for i, c := range v {
		switch {
		case c == '"' && (i == 0 || v[i-1] != '\\'):
			quoted = !quoted
		case c == '#' && !quoted:
			return v[:i]
		}
	}
	return v
}

// CodexDefaults are the model and reasoning effort Codex uses when a turn names none: config.toml's
// top-level model and model_reasoning_effort, overridden by the selected profile's.
func CodexDefaults(e Env) (model, effort string) {
	tables := codexTables(e)
	top := tables[""]
	model, effort = top["model"], top["model_reasoning_effort"]
	if p := tables["profiles."+top["profile"]]; top["profile"] != "" && p != nil {
		if p["model"] != "" {
			model = p["model"]
		}
		if p["model_reasoning_effort"] != "" {
			effort = p["model_reasoning_effort"]
		}
	}
	return model, effort
}

// Codex: signed in (auth.json: an API key or ChatGPT tokens), OPENAI_API_KEY, or the selected
// provider's env_key set. Models: the default and each profile's model.
func Codex(e Env) Setup {
	var s Setup
	tables := codexTables(e)
	var auth map[string]json.RawMessage
	readJSON(&s, filepath.Join(CodexDir(e), "auth.json"), &auth)
	ok := filled(auth["OPENAI_API_KEY"]) || filled(auth["tokens"]) || e.env("OPENAI_API_KEY") != ""
	if p := tables[""]["model_provider"]; p != "" {
		if v := tables["model_providers."+p]["env_key"]; v != "" && e.env(v) != "" {
			ok = true
		}
	}
	model, _ := CodexDefaults(e)
	if model != "" {
		s.Default = model
		s.add(Model{ID: model, Source: SourceConfig})
	}
	var profiles []string
	for t := range tables {
		if strings.HasPrefix(t, "profiles.") {
			profiles = append(profiles, t)
		}
	}
	slices.Sort(profiles)
	for _, t := range profiles {
		s.add(Model{ID: tables[t]["model"], Source: SourceConfig})
	}
	if ok {
		s.State = Configured
	} else {
		s.State = NotConfigured
		s.Detail = "Codex is not signed in: run codex login, or set OPENAI_API_KEY"
	}
	return s
}
