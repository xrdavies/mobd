package api

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os/exec"
	"slices"
	"sync"
	"time"

	"github.com/xrdavies/mobd/internal/agentsetup"
	"github.com/xrdavies/mobd/internal/desktop"
	"github.com/xrdavies/mobd/internal/maintenance"
	"github.com/xrdavies/mobd/internal/runner"
)

// APIVersion is advertised on /health; clients gate features on it.
const APIVersion = 3

var baseFeatures = []string{"queue", "activities", "sessionAdmin", "events", "screen", "uploads", "taskOptions", "runners", "questions", "steer", "pairing", "stream", "streamResize", "settings", "fileTransfers", "fileFolders", "sessionHistory", "agentCollaboration", "usbRedirection", "screenUse", "unpair", "agentOptions", "sessionWorkdir"}

// features adds what this server's desktops can do: sessionDesktops where each conversation
// has its own desktop (Linux).
func (s *Server) features() []string {
	f := baseFeatures
	if s.desktops.PerSession() {
		f = append(slices.Clone(f), "sessionDesktops")
		// Conversation desktops with their own sound server (Linux; docs/desktop-audio.md).
		if p, ok := s.desktops.(interface{ Sound() bool }); ok && p.Sound() {
			f = append(f, "streamAudio")
		}
	} else if audioBackend() {
		// The shared desktop's sound, where the backend captures it (macOS; docs/desktop-audio.md).
		f = append(slices.Clone(f), "streamAudio")
	}
	// Remote config and restart (docs/remote-maintenance.md).
	if s.maint != nil {
		f = append(slices.Clone(f), "maintenance")
	}
	// The relay's STUN/TURN servers at GET /stream/ice (mob-relay docs/media-path.md).
	if s.cfg.Relay != nil && s.cfg.Relay.TURN != nil {
		f = append(slices.Clone(f), "streamIce")
	}
	return f
}

// audioBackend reports whether this OS's backend captures desktop sound; swapped in tests.
var audioBackend = func() bool {
	_, ok := desktop.Current().(desktop.AudioSource)
	return ok
}

// backendName is the desktop backend's name; swapped in tests.
var backendName = func() string { return desktop.Current().Name() }

// check is one readiness item; Unknown means mobd cannot tell yet.
type check struct {
	OK      bool   `json:"ok"`
	Unknown bool   `json:"unknown,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// healthCache keeps /health cheap for clients that poll it.
type healthCache struct {
	mu     sync.Mutex
	at     time.Time
	checks map[string]check
	agents []agentStatus
}

// agentStatus is whether one supported agent is set up on this machine, enabled or not.
type agentStatus struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// State is ready (enabled and working), disabled (installed, not in config.json's runners),
	// missing (not installed) or error (installed but failing, e.g. an unsupported version).
	State   string `json:"state"`
	Enabled bool   `json:"enabled"`
	Detail  string `json:"detail,omitempty"`
	// Install installs a missing agent.
	Install string `json:"install,omitempty"`
	// Bin is the program mobd runs (resolved path) and Version what its --version printed.
	Bin     string `json:"bin,omitempty"`
	Version string `json:"version,omitempty"`
	// Protocol is native (mobd's own adapter) or acp; Options are its config.json settings
	// (agents.<name>.<key>, docs/agent-adapters.md), drawn by the apps (feature agentOptions).
	Protocol string        `json:"protocol,omitempty"`
	Options  []agentOption `json:"options,omitempty"`
	// Setup is what its own files say, without running it (docs/agent-models.md): setup
	// (missing, not-configured, configured, unknown), setupDetail, its configured models, its
	// default model and problems found in its configuration.
	agentsetup.Setup
}

type agentOption struct {
	runner.Option
	// Overridden: set by a flag or environment variable on the computer; read-only in the apps.
	Overridden bool `json:"overridden,omitempty"`
}

// agentCheckTimeout bounds one agent's check; they run in parallel, so one slow agent (Pi's
// first run can take seconds) neither delays nor fails the others.
const agentCheckTimeout = 12 * time.Second

const healthTTL = 10 * time.Second

// runnerHealth is a runner's capabilities plus its readiness on the office computer.
type runnerHealth struct {
	runner.Info
	Available bool   `json:"available"`
	Detail    string `json:"detail,omitempty"`
	Default   bool   `json:"default"`
	// Permissions is "bypass" or "approve" (settings.json).
	Permissions string `json:"permissions"`
	// ModelSources says where each of Models comes from: config (the agent's own files), builtin
	// (always accepted), agent (it reported it in a session) or mob (added in Mob, settings.json).
	ModelSources map[string]string `json:"modelSources,omitempty"`
}

// menu is an agent's model menu (docs/agent-models.md, D4): its models (configured, then reported
// in sessions), then those added in Mob, each once, with where it comes from.
func menu(info runner.Info, setup agentsetup.Setup, added []string) ([]string, map[string]string) {
	sources := map[string]string{}
	models := []string{}
	for _, m := range setup.Models {
		sources[m.ID] = m.Source
	}
	add := func(id, source string) {
		if _, ok := sources[id]; !ok {
			sources[id] = source
		}
		if !slices.Contains(models, id) {
			models = append(models, id)
		}
	}
	for _, id := range info.Models {
		add(id, "agent")
	}
	for _, id := range added {
		add(id, "mob")
	}
	for id := range sources {
		if !slices.Contains(models, id) {
			delete(sources, id)
		}
	}
	return models, sources
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	checks := s.readiness(r.Context())
	set := s.settings.Get()
	setups := map[string]agentsetup.Setup{}
	for _, a := range s.agentStatuses(r.Context()) {
		setups[a.Name] = a.Setup
	}
	var runners []runnerHealth
	for _, rn := range s.runners.All() {
		info := rn.Info()
		c := checks[info.Name]
		// The agent's models plus those added in Mob; settings.json's default wins over the agent's.
		a := set.Agents[info.Name]
		var sources map[string]string
		info.Models, sources = menu(info, setups[info.Name], a.Models)
		if a.DefaultModel != "" {
			info.DefaultModel = a.DefaultModel
		}
		if a.DefaultEffort != "" {
			info.DefaultEffort = a.DefaultEffort
		}
		runners = append(runners, runnerHealth{Info: info, Available: c.OK, Detail: c.Detail, Default: info.Name == s.runners.Default(), Permissions: a.Permissions, ModelSources: sources})
	}
	body := map[string]any{
		"ok": true, "service": "mobd", "apiVersion": APIVersion,
		"runner": s.runners.Default(), "runners": runners, "mobMcp": s.cfg.MobMCPCommand,
		"maxRunning": max(s.cfg.MaxRunning, 1), "features": s.features(),
		"checks":         checks,
		"agents":         s.agentStatuses(r.Context()),
		"streamSessions": s.streams.Count(),
		// Where agents work: Codex and Pi use workdir; Claude its own when set (config.json).
		"workdir": s.cfg.CodexWorkDir, "claudeWorkdir": s.cfg.ClaudeWorkDir,
		// Agents' desktop tools and live view control in progress (screenUse events on /events).
		"screenUse": s.screen.list(),
		// Whether USB devices can be imported now: usbRedirection says only that the API exists.
		"usb": s.usb.Readiness(),
	}
	if s.maint != nil {
		// The restart in progress, if any; null otherwise.
		body["maintenance"] = s.maint.Store.Running()
	}
	if s.desktops.PerSession() {
		// Memory and disk are cheap and change fast: read live, not from the cache.
		checks = maps.Clone(checks)
		res := s.desktops.Resources()
		for name, c := range map[string]desktop.Check{"memory": desktop.MemoryCheck(res.Memory), "disk": desktop.DiskCheck(res.Disk)} {
			checks[name] = check{OK: c.OK, Unknown: c.Unknown, Detail: c.Detail}
		}
		body["checks"], body["maxDesktops"], body["desktops"] = checks, s.cfg.MaxDesktops, s.desktopsSummary()
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) readiness(ctx context.Context) map[string]check {
	s.health.mu.Lock()
	defer s.health.mu.Unlock()
	if s.health.checks != nil && time.Since(s.health.at) < healthTTL {
		return s.health.checks
	}
	// Not the request's context: a client that disconnects must not cache a failed check.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	checks := map[string]check{"actuation": binaryCheck(s.cfg.MobMCPCommand)}
	agents := s.checkAgents(context.WithoutCancel(ctx))
	for _, a := range agents {
		// Only enabled agents are readiness checks; the apps warn about those.
		if a.Enabled {
			checks[a.Name] = check{OK: a.State == "ready", Detail: a.Detail}
		}
	}
	if s.cfg.UsesBuiltinMCP() {
		checks["actuation"] = check{OK: true, Detail: "built-in (mobd mcp)"}
	}
	if name := backendName(); name == "macos" {
		checks["accessibility"], checks["screenRecording"] = permissionChecks()
		checks["files"], checks["localNetwork"] = agentGrantChecks(ctx)
		checks["display"] = displayCheck()
	} else {
		// API v3 clients warn on a failed check, so grants other systems do not have read as ok.
		notNeeded := check{OK: true, Detail: "not needed on " + desktop.OSName(name)}
		checks["accessibility"], checks["screenRecording"] = notNeeded, notNeeded
		checks["files"], checks["localNetwork"] = notNeeded, notNeeded
		checks["display"] = check{Unknown: true, Detail: "no desktop on this " + desktop.ComputerName(name) + " yet"}
	}
	if c, ok := s.desktops.(desktop.Checker); ok {
		for name, v := range c.Checks(ctx) {
			checks[name] = check{OK: v.OK, Unknown: v.Unknown, Detail: v.Detail}
		}
	}
	s.health.at, s.health.checks, s.health.agents = time.Now(), checks, agents
	return checks
}

// agentStatuses is every supported agent's installation state (cached like the checks).
func (s *Server) agentStatuses(ctx context.Context) []agentStatus {
	s.readiness(ctx)
	s.health.mu.Lock()
	defer s.health.mu.Unlock()
	return s.health.agents
}

// checkAgents checks every supported agent at once, each with its own time limit.
func (s *Server) checkAgents(ctx context.Context) []agentStatus {
	supported := s.supported
	if supported == nil {
		supported = s.runners.All()
	}
	out := make([]agentStatus, len(supported))
	var wg sync.WaitGroup
	for i, rn := range supported {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, agentCheckTimeout)
			defer cancel()
			info := rn.Info()
			_, enabled := s.runners.Get(info.Name)
			st := rn.Check(ctx)
			a := agentStatus{Name: info.Name, Label: info.Label, Enabled: enabled, Detail: st.Detail, Bin: st.Bin, Version: st.Version,
				Protocol: info.Protocol, Options: s.agentOptions(rn)}
			if sr, ok := rn.(runner.SetupReporter); ok {
				a.Setup = sr.Setup()
			}
			switch {
			case st.Missing:
				a.State, a.Install = "missing", info.Install
				a.Setup.State, a.Setup.Detail = agentsetup.Missing, ""
			case !st.OK:
				a.State = "error"
			case a.Setup.State == agentsetup.NotConfigured:
				// Installed, but its first turn would fail: say what to set up.
				a.State, a.Detail = "error", joinDetail(st.Detail, a.Setup.Detail)
				if !enabled {
					a.State = "disabled"
				}
			case !enabled:
				a.State = "disabled"
				a.Detail = st.Detail + fmt.Sprintf(`; add %q to "runners" in config.json and restart mobd`, info.Name)
			default:
				a.State = "ready"
			}
			out[i] = a
		})
	}
	wg.Wait()
	return out
}

func joinDetail(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "; " + b
}

// agentOptions are an adapter's options, marked when the computer overrides them.
func (s *Server) agentOptions(rn runner.Runner) []agentOption {
	c, ok := rn.(runner.Configurable)
	if !ok {
		return nil
	}
	var overridden []string
	if s.maint != nil {
		overridden = maintenance.Overridden(s.maint.Args)
	}
	name := rn.Info().Name
	var out []agentOption
	for _, o := range c.Options() {
		out = append(out, agentOption{Option: o, Overridden: slices.Contains(overridden, "agents."+name+"."+o.Key)})
	}
	return out
}

// permissionChecks reports macOS TCC grants as seen by mobd; `mobd mcp`
// children launched through Codex share the same responsible app.
func permissionChecks() (check, check) {
	p, err := currentPermissions()
	if err != nil {
		return check{Unknown: true, Detail: err.Error()}, check{Unknown: true, Detail: err.Error()}
	}
	ax := check{OK: p.Accessibility}
	if !ax.OK {
		ax.Detail = "grant Accessibility to the app that launches mobd (System Settings > Privacy & Security > Accessibility)"
	}
	sr := check{OK: p.ScreenRecording}
	if !sr.OK {
		sr.Detail = "grant Screen Recording to the app that launches mobd (System Settings > Privacy & Security > Screen & System Audio Recording)"
	}
	return ax, sr
}

// agentGrantChecks reports the folder and local network grants the agents share with mobd;
// `mobd permissions` on the office computer asks for missing ones.
func agentGrantChecks(ctx context.Context) (check, check) {
	files, network := check{Unknown: true}, check{Unknown: true}
	for _, g := range currentGrants(ctx) {
		c := check{OK: g.State == desktop.GrantGranted, Unknown: g.State == desktop.GrantUnknown, Detail: g.Detail}
		if !c.OK && !c.Unknown {
			c.Detail += "; run mobd permissions on the office computer"
		}
		switch g.Name {
		case "files":
			files = c
		case "localNetwork":
			network = c
		}
	}
	return files, network
}

// displayCheck reports a locked console or sleeping display: screen capture running as the
// user sees no display then, so snapshots and the live view have no picture.
func displayCheck() check {
	st, err := displayState()
	switch {
	case err != nil:
		return check{Unknown: true, Detail: err.Error()}
	case st.Asleep:
		return check{Detail: "the display is asleep; snapshots need it awake (the live view wakes it)"}
	case st.Locked:
		// Capture shows the lock screen while the display is awake, and the live view can unlock it.
		return check{OK: true, Detail: "locked; the live view shows the lock screen"}
	}
	return check{OK: true, Detail: "unlocked and awake"}
}

// displayState is swapped in tests.
var displayState = desktop.State

// currentPermissions and currentGrants are swapped in tests.
var (
	currentPermissions = desktop.CurrentPermissions
	currentGrants      = desktop.Grants
)

func binaryCheck(bin string) check {
	path, err := exec.LookPath(bin)
	if err != nil {
		return check{Detail: fmt.Sprintf("%q not found; set MOBD_MOB_MCP_COMMAND", bin)}
	}
	return check{OK: true, Detail: path}
}

func dialCheck(ctx context.Context, addr string) check {
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return check{Detail: fmt.Sprintf("%s unreachable: %v", addr, err)}
	}
	conn.Close()
	return check{OK: true, Detail: addr + " reachable"}
}
