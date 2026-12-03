package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xrdavies/mobd/internal/agentsetup"
)

// ReadFile reads a config file without a leading UTF-8 byte-order mark, which Windows tools
// (PowerShell 5's Set-Content -Encoding UTF8, older Notepad) write and JSON does not allow.
func ReadFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	return bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), err
}

// Config is shared by foreground and launchd-managed servers.
type Config struct {
	ControlSocket string `json:"controlSocket"`
	ListenAddr    string `json:"listen"`
	// StreamPort carries every live desktop session's WebRTC media on one UDP port, so a
	// firewall or tailnet rule can name it; 0 picks a random port per session.
	StreamPort int `json:"streamPort"`
	// StreamUDP is the socket bound to StreamPort by serve.
	StreamUDP     net.PacketConn `json:"-"`
	CodexBin      string         `json:"codexBin"`
	CodexWorkDir  string         `json:"workdir"`
	MobMCPCommand string         `json:"mcpCommand"`
	MobMCPArgs    []string       `json:"mcpArgs"`
	SharedSecret  string         `json:"sharedSecret,omitempty"`
	StatePath     string         `json:"statePath"`
	CORSOrigins   []string       `json:"corsOrigins"`
	MaxRunning    int            `json:"maxRunning"`
	DataDir       string         `json:"dataDir"`
	// FilesDir is the folder shared with paired devices: uploads land here, downloads come from here.
	FilesDir             string   `json:"filesDir"`
	CodexMode            string   `json:"codexMode"`
	Runners              []string `json:"runners"`
	ClaudeBin            string   `json:"claudeBin"`
	ClaudeWorkDir        string   `json:"claudeWorkdir"`
	ClaudeSettingSources string   `json:"claudeSettingSources"`
	PiBin                string   `json:"piBin"`
	// Agents are per-agent sections (agents.go): native agents' keys, and ACP agents.
	Agents          map[string]AgentConfig `json:"agents,omitempty"`
	QuestionTimeout time.Duration          `json:"-"`
	// ExchangeTurns bounds the delivered turns of one agent collaboration exchange; 0 means no limit.
	ExchangeTurns int `json:"exchangeTurns"`

	// Desktops (desktop.go). Linux only, except desktopMode; inert until the Linux desktop manager.
	DesktopMode           string        `json:"desktopMode"`
	DesktopSleepAfter     time.Duration `json:"-"`
	DesktopSleepCPU       float64       `json:"desktopSleepCPU"`
	DesktopSize           string        `json:"desktopSize"`
	DesktopScale          int           `json:"desktopScale"`
	DesktopKeyboardLayout string        `json:"desktopKeyboardLayout"`
	DesktopDisplayBase    int           `json:"desktopDisplayBase"`
	MaxDesktops           int           `json:"maxDesktops"`
	MemoryWarnPercent     int           `json:"memoryWarnPercent"`
	MemoryFloorPercent    int           `json:"memoryFloorPercent"`
	DiskWarnPercent       int           `json:"diskWarnPercent"`
	DiskWarnBytes         Bytes         `json:"diskWarnBytes"`
	DiskFloorBytes        Bytes         `json:"diskFloorBytes"`
	DesktopBrowserSeed    string        `json:"desktopBrowserSeed,omitempty"`

	// Relay connects live views through a self-hosted Mob relay with WebRTC (relay.go).
	Relay *Relay `json:"relay,omitempty"`
}

// JSON uses Go duration strings so user configs and service snapshots share a format.
func (c Config) MarshalJSON() ([]byte, error) {
	type plain Config
	return json.Marshal(struct {
		plain
		QuestionTimeout   string `json:"questionTimeout"`
		DesktopSleepAfter string `json:"desktopSleepAfter"`
	}{plain(c), c.QuestionTimeout.String(), c.DesktopSleepAfter.String()})
}

func (c *Config) UnmarshalJSON(data []byte) error {
	type plain Config
	value := struct {
		*plain
		QuestionTimeout   *string `json:"questionTimeout"`
		DesktopSleepAfter *string `json:"desktopSleepAfter"`
	}{plain: (*plain)(c)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&value); err != nil {
		return err
	}
	if value.QuestionTimeout != nil {
		duration, err := time.ParseDuration(*value.QuestionTimeout)
		if err != nil {
			return fmt.Errorf("questionTimeout: %w", err)
		}
		c.QuestionTimeout = duration
	}
	if value.DesktopSleepAfter != nil {
		duration, err := time.ParseDuration(*value.DesktopSleepAfter)
		if err != nil {
			return fmt.Errorf("desktopSleepAfter: %w", err)
		}
		c.DesktopSleepAfter = duration
	}
	return nil
}

func DefaultPath() (string, error) {
	dir, err := Dir()
	return filepath.Join(dir, "config.json"), err
}

// Load applies defaults, JSON, exported environment, then command-line flags.
// An absent default config is fine; an explicitly selected file must exist.
func Load(args []string) (Config, string, error) {
	var cli Config
	var path string
	fs := flag.NewFlagSet("mobd", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&path, "config", "", "JSON config path")
	fs.StringVar(&cli.ControlSocket, "control-socket", "", "Local management socket")
	fs.StringVar(&cli.ListenAddr, "listen", "", "HTTP listen address")
	fs.StringVar(&cli.CodexBin, "codex-bin", "", "Codex executable")
	fs.StringVar(&cli.CodexWorkDir, "workdir", "", "Codex working directory")
	fs.StringVar(&cli.StatePath, "state-path", "", "Conversation snapshot")
	fs.IntVar(&cli.MaxRunning, "max-running", 0, "Concurrent tasks")
	if err := fs.Parse(args); err != nil {
		return Config{}, "", err
	}
	if fs.NArg() != 0 {
		return Config{}, "", fmt.Errorf("unexpected argument: %s", fs.Arg(0))
	}
	explicit := path != ""
	var err error
	if !explicit {
		path, err = DefaultPath()
	}
	if err != nil {
		return Config{}, "", err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return Config{}, "", err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return Config{}, path, err
	}
	stateDir, err := dataHome()
	if err != nil {
		return Config{}, path, err
	}
	cfg := Config{
		ListenAddr: ":8080", StreamPort: 9527, CodexBin: "codex", CodexWorkDir: cwd,
		// Keep existing history visible when upgrading from environment-only releases.
		StatePath:   filepath.Join(stateDir, "state.json"),
		CORSOrigins: []string{"http://localhost:1420", "http://127.0.0.1:1420", "tauri://localhost", "http://tauri.localhost"},
		MaxRunning:  maxRunningUnset,
		Runners:     []string{"codex", "claude"},
		CodexMode:   "app-server",
		ClaudeBin:   "claude", ClaudeSettingSources: "project",
		PiBin:           "pi",
		QuestionTimeout: 30 * time.Minute,
		ExchangeTurns:   66,
	}
	defaultDesktop(&cfg)
	data, err := ReadFile(path)
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
			return cfg, path, errors.New("config must be a JSON object")
		}
		if err := movedKeys(path, data); err != nil {
			return cfg, path, err
		}
		if err = dec.Decode(&cfg); err != nil {
			return cfg, path, fmt.Errorf("config %s: %w", path, err)
		}
		if err = dec.Decode(new(any)); err != io.EOF {
			return cfg, path, fmt.Errorf("config %s: unexpected trailing data", path)
		}
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(data, &raw)
		if err := nativeSections(&cfg, raw); err != nil {
			return cfg, path, fmt.Errorf("config %s: %w", path, err)
		}
	} else if explicit || !os.IsNotExist(err) {
		return cfg, path, fmt.Errorf("config %s: %w", path, err)
	}
	for key, dest := range map[string]*string{
		"MOBD_CONTROL_SOCKET": &cfg.ControlSocket,
		"MOBD_LISTEN":         &cfg.ListenAddr, "MOBD_CODEX_BIN": &cfg.CodexBin,
		"MOBD_CODEX_WORKDIR": &cfg.CodexWorkDir, "MOBD_MOB_MCP_COMMAND": &cfg.MobMCPCommand,
		"MOBD_SHARED_SECRET": &cfg.SharedSecret,
		"MOBD_STATE_PATH":    &cfg.StatePath, "MOBD_DATA_DIR": &cfg.DataDir, "MOBD_FILES_DIR": &cfg.FilesDir,
		"MOBD_CODEX_MODE": &cfg.CodexMode, "MOBD_CLAUDE_BIN": &cfg.ClaudeBin,
		"MOBD_CLAUDE_WORKDIR": &cfg.ClaudeWorkDir, "MOBD_CLAUDE_SETTING_SOURCES": &cfg.ClaudeSettingSources,
		"MOBD_PI_BIN": &cfg.PiBin,
	} {
		if value, ok := os.LookupEnv(key); ok {
			*dest = value
		}
	}
	var movedEnv []string
	for _, key := range movedEnvVars {
		if _, ok := os.LookupEnv(key); ok {
			movedEnv = append(movedEnv, key)
		}
	}
	if len(movedEnv) > 0 {
		return cfg, path, fmt.Errorf("these environment variables moved to settings.json and are set in the apps (Settings → Agents); unset them: %s",
			strings.Join(movedEnv, ", "))
	}
	for key, dest := range map[string]*[]string{
		"MOBD_CORS_ORIGINS": &cfg.CORSOrigins, "MOBD_RUNNERS": &cfg.Runners,
	} {
		if value, ok := os.LookupEnv(key); ok {
			*dest = splitList(value)
		}
	}
	if value, ok := os.LookupEnv("MOBD_MOB_MCP_ARGS"); ok {
		cfg.MobMCPArgs = nil
		if strings.TrimSpace(value) != "" {
			if err := json.Unmarshal([]byte(value), &cfg.MobMCPArgs); err != nil {
				return cfg, path, fmt.Errorf("MOBD_MOB_MCP_ARGS must be a JSON string array: %w", err)
			}
		}
	}
	if err := desktopEnv(&cfg); err != nil {
		return cfg, path, err
	}
	if value, ok := os.LookupEnv("MOBD_STREAM_PORT"); ok {
		cfg.StreamPort, err = strconv.Atoi(value)
		if err != nil {
			return cfg, path, fmt.Errorf("MOBD_STREAM_PORT: %w", err)
		}
	}
	if value, ok := os.LookupEnv("MOBD_MAX_RUNNING"); ok {
		cfg.MaxRunning, err = strconv.Atoi(value)
		if err != nil {
			return cfg, path, fmt.Errorf("MOBD_MAX_RUNNING: %w", err)
		}
	}
	if value, ok := os.LookupEnv("MOBD_EXCHANGE_TURNS"); ok {
		cfg.ExchangeTurns, err = strconv.Atoi(value)
		if err != nil {
			return cfg, path, fmt.Errorf("MOBD_EXCHANGE_TURNS: %w", err)
		}
	}
	if value, ok := os.LookupEnv("MOBD_QUESTION_TIMEOUT"); ok {
		cfg.QuestionTimeout, err = time.ParseDuration(value)
		if err != nil {
			return cfg, path, fmt.Errorf("MOBD_QUESTION_TIMEOUT: %w", err)
		}
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "control-socket":
			cfg.ControlSocket = cli.ControlSocket
		case "listen":
			cfg.ListenAddr = cli.ListenAddr
		case "codex-bin":
			cfg.CodexBin = cli.CodexBin
		case "workdir":
			cfg.CodexWorkDir = cli.CodexWorkDir
		case "state-path":
			cfg.StatePath = cli.StatePath
		case "max-running":
			cfg.MaxRunning = cli.MaxRunning
		}
	})
	if cfg.SharedSecret != "" {
		return cfg, path, errors.New("sharedSecret/MOBD_SHARED_SECRET is no longer supported; remove it and pair clients with mobd link (history is preserved)")
	}
	if cfg.ControlSocket == "" {
		cfg.ControlSocket, err = ControlSocketDefault()
		if err != nil {
			return cfg, path, err
		}
	}
	cfg.ControlSocket, err = filepath.Abs(cfg.ControlSocket)
	if err != nil {
		return cfg, path, err
	}
	if cfg.MaxRunning == maxRunningUnset {
		cfg.MaxRunning = defaultMaxRunning(cfg)
	}
	if cfg.MaxRunning < 1 {
		return cfg, path, errors.New("maxRunning must be positive")
	}
	if cfg.QuestionTimeout <= 0 {
		return cfg, path, errors.New("questionTimeout must be positive")
	}
	if cfg.ExchangeTurns < 0 {
		return cfg, path, errors.New("exchangeTurns must be 0 (no limit) or positive")
	}
	if err := validateDesktop(&cfg); err != nil {
		return cfg, path, err
	}
	if err := validateRelay(&cfg); err != nil {
		return cfg, path, err
	}
	if cfg.CodexMode != "app-server" && cfg.CodexMode != "exec" {
		return cfg, path, errors.New("codexMode must be app-server or exec")
	}
	if len(cfg.Runners) == 0 {
		return cfg, path, errors.New("runners must name at least one agent (codex, claude, pi, …)")
	}
	enabled := make(map[string]bool)
	known := cfg.KnownAgents()
	for _, name := range cfg.Runners {
		if _, section := cfg.Agents[name]; !section && !slices.Contains(known, name) {
			return cfg, path, fmt.Errorf("unknown runner %q (known: %s; others need an agents.%s section with protocol acp)", name, strings.Join(known, ", "), name)
		}
		if enabled[name] {
			return cfg, path, fmt.Errorf("duplicate runner %q", name)
		}
		enabled[name] = true
	}
	if enabled["pi"] && cfg.PiBin == "" {
		return cfg, path, errors.New("piBin must not be empty when pi is enabled")
	}
	for name, addr := range map[string]string{"listen": cfg.ListenAddr} {
		_, port, err := net.SplitHostPort(addr)
		n, parseErr := strconv.Atoi(port)
		if err != nil || parseErr != nil || n < 1 || n > 65535 {
			return cfg, path, fmt.Errorf("%s must be host:port with port 1–65535", name)
		}
	}
	if cfg.StreamPort < 0 || cfg.StreamPort > 65535 {
		return cfg, path, errors.New("streamPort must be 0–65535 (0: a random port per session)")
	}
	if cfg.CodexBin == "" || cfg.CodexWorkDir == "" || cfg.StatePath == "" || cfg.ClaudeBin == "" {
		return cfg, path, errors.New("codexBin, claudeBin, workdir and statePath must not be empty")
	}
	if cfg.ClaudeWorkDir == "" {
		cfg.ClaudeWorkDir = cfg.CodexWorkDir
	}
	for _, p := range []*string{&cfg.CodexWorkDir, &cfg.ClaudeWorkDir, &cfg.StatePath} {
		*p, err = filepath.Abs(*p)
		if err != nil {
			return cfg, path, err
		}
	}
	if err := acpAgents(&cfg); err != nil {
		return cfg, path, err
	}
	if cfg.DataDir == "" {
		cfg.DataDir = filepath.Dir(cfg.StatePath)
	}
	cfg.DataDir, err = filepath.Abs(cfg.DataDir)
	if err != nil {
		return cfg, path, err
	}
	// A visible folder without spaces, outside the folders macOS protects (Documents, Downloads).
	if cfg.FilesDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return cfg, path, err
		}
		cfg.FilesDir = filepath.Join(home, "mob-files")
	}
	cfg.FilesDir, err = filepath.Abs(cfg.FilesDir)
	if err != nil {
		return cfg, path, err
	}
	if strings.TrimSpace(cfg.MobMCPCommand) == "" {
		cfg.MobMCPCommand, cfg.MobMCPArgs = BuiltinMCP()
	}
	return cfg, path, nil
}

// movedSettings are agent settings that moved from config.json to settings.json (the apps'
// Settings → Agents); a config that still has them is refused, naming them, so it is cleaned once.
var movedSettings = []string{"defaultRunner", "codexModels", "claudeModels", "piModels", "codexPermissions", "claudePermissions", "piPermissions"}

var movedEnvVars = []string{"MOBD_DEFAULT_RUNNER", "MOBD_MODELS", "MOBD_CODEX_MODELS", "MOBD_CLAUDE_MODELS", "MOBD_PI_MODELS",
	"MOBD_CODEX_PERMISSIONS", "MOBD_CLAUDE_PERMISSIONS", "MOBD_PI_PERMISSIONS"}

func movedKeys(path string, data []byte) error {
	var keys map[string]json.RawMessage
	if json.Unmarshal(data, &keys) != nil {
		return nil // the decoder reports the syntax error
	}
	var found []string
	for _, k := range movedSettings {
		if _, ok := keys[k]; ok {
			found = append(found, k)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("%s: these settings moved to settings.json and are set in the apps (Settings → Agents); delete them from %s: %s"+
		" (mobd start rewrites service.json from config.json)", path, filepath.Base(path), strings.Join(found, ", "))
}

// initAgents are the agents `mobd init` turns on when it finds their program, in this order.
var initAgents = [][2]string{{"codex", "codex"}, {"claude", "claude"}, {"pi", "pi"}, {"opencode", "opencode"}, {"dsh", "dsh"}}

// installedAgents are the initAgents whose program is on PATH or in a usual install folder (Mob
// Desktop runs `mobd init` with a GUI app's short PATH).
func installedAgents() []string {
	home, _ := os.UserHomeDir()
	dirs := []string{filepath.Join(home, ".local", "bin"), "/opt/homebrew/bin", "/usr/local/bin"}
	var out []string
	for _, a := range initAgents {
		if _, err := exec.LookPath(a[1]); err == nil {
			out = append(out, a[0])
			continue
		}
		for _, d := range dirs {
			if info, err := os.Stat(filepath.Join(d, a[1])); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				out = append(out, a[0])
				break
			}
		}
	}
	return out
}

// initLabels name the initAgents in `mobd init`'s report.
var initLabels = map[string]string{"codex": "Codex", "claude": "Claude Code", "pi": "Pi", "opencode": "OpenCode", "dsh": "DeepSeek Harness"}

// detectEnv is where init looks for the agents' setup (tests replace it).
var detectEnv = agentsetup.System

// AgentFound is what `mobd init` found for one agent.
type AgentFound struct {
	Name, Label string
	Setup       agentsetup.Setup
	Enabled     bool
}

// FindAgents reports every agent init knows: missing, or installed with its setup read from its
// own files (docs/agent-models.md). Set-up agents and those whose setup cannot be read are turned on;
// when none is, every installed one is, so a default agent exists and health says what to set up.
func FindAgents() []AgentFound {
	installed := installedAgents()
	var out []AgentFound
	picked := false
	for _, a := range initAgents {
		f := AgentFound{Name: a[0], Label: initLabels[a[0]], Setup: agentsetup.Setup{State: agentsetup.Missing}}
		if slices.Contains(installed, a[0]) {
			f.Setup = agentsetup.For(a[0], f.Label, detectEnv())
			f.Enabled = f.Setup.State == agentsetup.Configured || f.Setup.State == agentsetup.Unknown
			picked = picked || f.Enabled
		}
		out = append(out, f)
	}
	if !picked {
		for i := range out {
			out[i].Enabled = out[i].Setup.State != agentsetup.Missing
		}
	}
	return out
}

// Init creates a private config without overwriting an existing file, turning on the agents
// FindAgents picks; with none installed, runners is left out (the default, which then names what
// to install).
func Init(path string) error {
	_, err := InitAgents(path)
	return err
}

// InitAgents is Init, returning what it found for `mobd init` to print.
func InitAgents(path string) ([]AgentFound, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	// maxRunning is left out so the per-OS default applies.
	content := map[string]any{"listen": "0.0.0.0:8080"}
	found := FindAgents()
	var runners []string
	for _, f := range found {
		if f.Enabled {
			runners = append(runners, f.Name)
		}
	}
	if len(runners) > 0 {
		content["runners"] = runners
	}
	data, err := json.MarshalIndent(content, "", "  ")
	if err != nil {
		file.Close()
		return nil, err
	}
	_, writeErr := file.Write(append(data, '\n'))
	closeErr := file.Close()
	return found, errors.Join(writeErr, closeErr)
}

func BuiltinMCP() (string, []string) {
	exe, err := os.Executable()
	if err != nil {
		exe = "mobd"
	} else if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe, []string{"mcp"}
}

func (c Config) UsesBuiltinMCP() bool {
	exe, args := BuiltinMCP()
	return c.MobMCPCommand == exe && len(c.MobMCPArgs) == 1 && c.MobMCPArgs[0] == args[0]
}

func splitList(raw string) []string {
	var items []string
	for item := range strings.SplitSeq(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// SelfURL is how local child processes reach the configured listener.
func (c Config) SelfURL() string {
	host, port, _ := net.SplitHostPort(c.ListenAddr)
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func (c Config) PortHint() int {
	_, port, _ := net.SplitHostPort(c.ListenAddr)
	n, _ := strconv.Atoi(port)
	return n
}
