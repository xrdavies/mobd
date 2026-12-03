package agentsetup

import (
	"encoding/json"
	"path/filepath"
	"slices"
)

// openCodeFiles are OpenCode's config file ($OPENCODE_CONFIG, else opencode.json or .jsonc in
// $XDG_CONFIG_HOME/opencode or ~/.config/opencode) and its auth.json (in $XDG_DATA_HOME/opencode
// or ~/.local/share/opencode).
func openCodeFiles(e Env) (configs []string, auth string) {
	if f := e.env("OPENCODE_CONFIG"); f != "" {
		configs = []string{f}
	} else {
		dir := filepath.Join(e.dir("XDG_CONFIG_HOME", ".config"), "opencode")
		configs = []string{filepath.Join(dir, "opencode.json"), filepath.Join(dir, "opencode.jsonc")}
	}
	return configs, filepath.Join(e.dir("XDG_DATA_HOME", ".local", "share"), "opencode", "auth.json")
}

// OpenCode: signed in to a provider (auth.json), a provider with options.apiKey, or a provider key
// variable. Models: each provider's models, as <provider>/<model>; the default is model.
func OpenCode(e Env) Setup {
	var s Setup
	configs, authFile := openCodeFiles(e)
	var cfg struct {
		Model    string `json:"model"`
		Provider map[string]struct {
			Options map[string]json.RawMessage `json:"options"`
			Models  map[string]struct {
				Name string `json:"name"`
			} `json:"models"`
		} `json:"provider"`
	}
	for _, f := range configs {
		if readJSON(&s, f, &cfg) {
			break
		}
	}
	var auth map[string]json.RawMessage
	readJSON(&s, authFile, &auth)
	ok := len(e.envProviders()) > 0
	for _, raw := range auth {
		ok = ok || filled(raw)
	}
	providers := make([]string, 0, len(cfg.Provider))
	for name, p := range cfg.Provider {
		providers = append(providers, name)
		ok = ok || filled(p.Options["apiKey"])
	}
	slices.Sort(providers)
	for _, p := range providers {
		names := make([]string, 0, len(cfg.Provider[p].Models))
		for m := range cfg.Provider[p].Models {
			names = append(names, m)
		}
		slices.Sort(names)
		for _, m := range names {
			s.add(Model{ID: p + "/" + m, Provider: p, Label: cfg.Provider[p].Models[m].Name, Source: SourceConfig})
		}
	}
	if cfg.Model != "" {
		s.Default = cfg.Model
		s.add(Model{ID: cfg.Model, Source: SourceConfig})
	}
	if ok {
		s.State = Configured
	} else {
		s.State = NotConfigured
		s.Detail = "OpenCode has no provider: run opencode auth login, or add one to " + configs[0]
	}
	return s
}
