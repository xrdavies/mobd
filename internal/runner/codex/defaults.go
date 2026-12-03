package codex

import "github.com/xrdavies/mobd/internal/agentsetup"

// defaults reads the model and reasoning effort Codex uses when a turn names none: the
// top-level model and model_reasoning_effort of $CODEX_HOME/config.toml (~/.codex), overridden
// by the selected profile's.
func defaults() (model, effort string) { return agentsetup.CodexDefaults(agentsetup.System()) }
