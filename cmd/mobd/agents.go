package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/xrdavies/mobd/internal/agentsetup"
	"github.com/xrdavies/mobd/internal/config"
)

// printAgents is `mobd init`'s report: each agent, whether it is set up and turned on, its default
// and models from its own files, and what to do when it is not set up (docs/agent-models.md).
func printAgents(found []config.AgentFound) { writeAgents(cliOut, found) }

func writeAgents(w io.Writer, found []config.AgentFound) {
	fmt.Fprintln(w, "Agents:")
	for _, f := range found {
		on := ""
		if f.Enabled {
			on = ", turned on"
		}
		state := map[agentsetup.State]string{agentsetup.Missing: "not installed", agentsetup.NotConfigured: "installed, not set up",
			agentsetup.Configured: "set up", agentsetup.Unknown: "installed"}[f.Setup.State]
		fmt.Fprintf(w, "  %-17s %s%s\n", f.Label, state, on)
		if ids := f.Setup.IDs(); len(ids) > 0 {
			for i, id := range ids {
				if id == f.Setup.Default {
					ids[i] += " (default)"
				}
			}
			fmt.Fprintf(w, "  %-17s models: %s\n", "", strings.Join(ids, ", "))
		}
		if f.Setup.Detail != "" {
			fmt.Fprintf(w, "  %-17s %s\n", "", f.Setup.Detail)
		}
		for _, p := range f.Setup.Problems {
			fmt.Fprintf(w, "  %-17s warning: %s\n", "", p)
		}
	}
}
