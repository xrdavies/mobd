package agentsetup

import (
	"encoding/json"
	"path/filepath"
	"slices"
)

// PiDir is Pi's configuration folder: $PI_CODING_AGENT_DIR, else ~/.pi/agent.
func PiDir(e Env) string { return e.dir("PI_CODING_AGENT_DIR", ".pi", "agent") }

// Pi reads models.json (custom providers and their models), auth.json (providers signed in with
// `pi`) and settings.json (the default). Models are named <provider key>/<model id>, as `pi --model`
// takes them.
func Pi(e Env) Setup {
	dir := PiDir(e)
	var s Setup
	var models struct {
		Providers map[string]struct {
			APIKey json.RawMessage `json:"apiKey"`
			Models []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"models"`
		} `json:"providers"`
	}
	readJSON(&s, filepath.Join(dir, "models.json"), &models)
	var auth map[string]json.RawMessage
	readJSON(&s, filepath.Join(dir, "auth.json"), &auth)
	var settings struct {
		DefaultProvider string `json:"defaultProvider"`
		DefaultModel    string `json:"defaultModel"`
	}
	readJSON(&s, filepath.Join(dir, "settings.json"), &settings)

	configured := map[string]bool{}
	for name, raw := range auth {
		if filled(raw) {
			configured[name] = true
		}
	}
	for _, p := range e.envProviders() {
		configured[p] = true
	}
	keys := make([]string, 0, len(models.Providers))
	for key, p := range models.Providers {
		keys = append(keys, key)
		if filled(p.APIKey) {
			configured[key] = true
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		if !configured[key] {
			continue
		}
		for _, m := range models.Providers[key].Models {
			if m.ID != "" {
				s.add(Model{ID: key + "/" + m.ID, Provider: key, Label: m.Name, Source: SourceConfig})
			}
		}
	}

	if p, m := settings.DefaultProvider, settings.DefaultModel; p != "" && m != "" {
		id := p + "/" + m
		switch {
		case !configured[p]:
			// Pi then quietly uses another model (D3).
			s.problem("Pi's default model %s names provider %q, which is not configured; Pi uses another model instead", id, p)
		default:
			s.Default = id
			s.add(Model{ID: id, Provider: p, Source: SourceConfig})
		}
	}
	if len(configured) == 0 {
		s.State = NotConfigured
		s.Detail = "Pi has no provider: add one to " + filepath.Join(dir, "models.json") + ", sign in with pi, or set a key such as ANTHROPIC_API_KEY"
	} else {
		s.State = Configured
	}
	return s
}
