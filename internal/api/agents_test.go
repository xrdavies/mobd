package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xrdavies/mobd/internal/agentsetup"
	"github.com/xrdavies/mobd/internal/config"
	"github.com/xrdavies/mobd/internal/runner/claude"
	"github.com/xrdavies/mobd/internal/runner/codex"
	"github.com/xrdavies/mobd/internal/runner/pi"
	"github.com/xrdavies/mobd/internal/task"
)

func fakeBin(t *testing.T, name, version string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	os.WriteFile(path, []byte("#!/bin/sh\necho '"+version+"'\n"), 0o700)
	warm(t, path)
	return path
}

// warm runs a freshly written fake once, outside any timed check: macOS scans a new executable on
// its first run, which took over 10 s under the full parallel suite.
func warm(t *testing.T, path string, args ...string) {
	t.Helper()
	_ = exec.Command(path, args...).Run()
}

// An installed agent with no login says what to set up, enabled or not (docs/agent-models.md).
func TestInstalledButNotSetUpAgentIsReported(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "")
	cfg := config.Config{ListenAddr: ":0", DataDir: t.TempDir(), CodexWorkDir: t.TempDir(), MobMCPCommand: "mob-mcp",
		CodexBin: fakeBin(t, "codex", "codex-cli 9.9.9"), ClaudeBin: fakeBin(t, "claude", "2.0.0 (Claude Code)")}
	s := newTestServer(t, cfg, task.NewStore(), codex.New(cfg))
	t.Cleanup(s.Close)
	s.SetSupported(codex.New(cfg), claude.New(cfg))
	byName := map[string]agentStatus{}
	for _, a := range s.agentStatuses(context.Background()) {
		byName[a.Name] = a
	}
	if a := byName["codex"]; a.State != "error" || a.Setup.State != agentsetup.NotConfigured || !strings.Contains(a.Detail, "codex login") {
		t.Fatalf("codex %+v", a)
	}
}

// Every supported agent is reported, enabled or not: ready, installed but not enabled, missing
// (with how to install it), or failing.
func TestEverySupportedAgentsInstallationIsReported(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "test") // signed in: set up (docs/agent-models.md)
	cfg := config.Config{ListenAddr: ":0", DataDir: t.TempDir(), CodexWorkDir: t.TempDir(), MobMCPCommand: "mob-mcp",
		CodexBin: fakeBin(t, "codex", "codex-cli 9.9.9"), ClaudeBin: fakeBin(t, "claude", "2.0.0 (Claude Code)"),
		PiBin: filepath.Join(t.TempDir(), "pi-not-installed")}
	s := newTestServer(t, cfg, task.NewStore(), codex.New(cfg))
	t.Cleanup(s.Close)
	s.SetSupported(codex.New(cfg), claude.New(cfg), pi.New(cfg))

	// A client that went away mid-check must not leave a failed check behind.
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	byName := map[string]agentStatus{}
	for _, a := range s.agentStatuses(gone) {
		byName[a.Name] = a
	}
	if a := byName["codex"]; a.State != "ready" || !a.Enabled || !strings.Contains(a.Detail, "9.9.9") {
		t.Fatalf("codex %+v", a)
	}
	// The program and its version, for the apps' agent pages; resolved even when not enabled.
	if a := byName["codex"]; a.Bin != cfg.CodexBin || a.Version != "codex-cli 9.9.9" {
		t.Fatalf("codex program %q version %q", a.Bin, a.Version)
	}
	if a := byName["claude"]; a.Bin != cfg.ClaudeBin || a.Version != "2.0.0 (Claude Code)" {
		t.Fatalf("claude program %q version %q", a.Bin, a.Version)
	}
	if a := byName["pi"]; a.Bin != "" || a.Version != "" {
		t.Fatalf("missing pi reports a program: %+v", a)
	}
	if a := byName["claude"]; a.State != "disabled" || a.Enabled || !strings.Contains(a.Detail, `add "claude" to "runners"`) {
		t.Fatalf("claude %+v", a)
	}
	if a := byName["pi"]; a.State != "missing" || !strings.Contains(a.Install, "@earendil-works/pi-coding-agent") {
		t.Fatalf("pi %+v", a)
	}

	// /health lists them; only enabled agents are readiness checks (no warning for the others).
	var health struct {
		Agents        []agentStatus
		Checks        map[string]check
		Workdir       string
		ClaudeWorkdir string
	}
	json.Unmarshal(doJSON(t, s, http.MethodGet, "/health", "").Body.Bytes(), &health)
	if len(health.Agents) != 3 || !health.Checks["codex"].OK {
		t.Fatalf("health %+v", health)
	}
	if health.Workdir != cfg.CodexWorkDir {
		t.Fatalf("health workdir %q, want %q", health.Workdir, cfg.CodexWorkDir)
	}
	if _, ok := health.Checks["pi"]; ok {
		t.Fatal("a disabled agent is a readiness check")
	}
	var view settingsView
	json.Unmarshal(doJSON(t, s, http.MethodGet, "/settings", "").Body.Bytes(), &view)
	if len(view.Installed) != 3 {
		t.Fatalf("settings installed %+v", view.Installed)
	}

	// An installed Pi older than 1.4 is failing, not missing.
	old := cfg
	old.PiBin = fakeBin(t, "pi", "0.73.1")
	if st := pi.New(old).Check(context.Background()); st.OK || st.Missing || !strings.Contains(st.Detail, "0.73.1") {
		t.Fatalf("old pi %+v", st)
	}
}
