// Package claude runs Claude Code (`claude -p --output-format stream-json`) as a mob runner.
package claude

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xrdavies/mobd/internal/agentsetup"
	"github.com/xrdavies/mobd/internal/config"
	"github.com/xrdavies/mobd/internal/runner"
	"github.com/xrdavies/mobd/internal/runner/cli"
	"github.com/xrdavies/mobd/internal/task"
)

// Name identifies the Claude Code runner.
const Name = "claude"

// Efforts are Claude Code's --effort levels.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// ApproveTool answers Claude's permission prompts in "approve" mode.
const ApproveTool = "mcp__mob-mcp__approve_tool"

// safeTools run without approval in "approve" mode: desktop actuation,
// asking the user, reading and searching.
var safeTools = []string{"mcp__mob-mcp", "Read", "Glob", "Grep", "TodoWrite", "WebSearch", "WebFetch"}

type Runner struct {
	cfg config.Config
}

func New(cfg config.Config) *Runner { return &Runner{cfg: cfg} }

var _ runner.Runner = (*Runner)(nil)
var _ runner.Configurable = (*Runner)(nil)

func (r *Runner) Options() []runner.Option {
	return []runner.Option{
		runner.PathOption("bin", "Program", "Claude Code's executable", r.cfg.ClaudeBin),
		runner.PathOption("workdir", "Works in", "The folder Claude Code works in", r.cfg.ClaudeWorkDir),
		{Key: "settingSources", Label: "Settings it loads", Type: "choice", Value: r.cfg.ClaudeSettingSources, Restart: true,
			Help:    "Project: only the project's settings (and your sign-in). All: also your personal ~/.claude",
			Choices: []runner.Choice{{Value: "project", Label: "Project"}, {Value: "all", Label: "All"}}},
	}
}

func (r *Runner) Info() runner.Info {
	model, effort := r.defaults()
	// The aliases and the default; not Setup(), which may ask the macOS keychain.
	models := slices.Clone(agentsetup.ClaudeAliases)
	if model != "" && !slices.Contains(models, model) {
		models = append(models, model)
	}
	return runner.Info{Protocol: "native", Approvals: true, Name: Name, Label: "Claude Code", Efforts: Efforts, Install: "curl -fsSL https://claude.ai/install.sh | bash", DefaultModel: model, DefaultEffort: effort,
		Models: models, Images: true, Resume: true, Cost: true}
}

// Setup tells whether Claude Code is signed in or has a key, without running it (docs/agent-models.md).
func (r *Runner) Setup() agentsetup.Setup {
	model, _ := r.defaults()
	return agentsetup.Claude(agentsetup.System(), model)
}

// Check reports whether Claude Code is installed and finds credentials with mobd's settings.
func (r *Runner) Check(ctx context.Context) runner.Status {
	st := cli.Version(ctx, "Claude Code", r.cfg.ClaudeBin, "MOBD_CLAUDE_BIN")
	if !st.OK {
		return st
	}
	path, err := exec.LookPath(r.cfg.ClaudeBin)
	if err != nil {
		return st
	}
	res := r.checkLogin(ctx, path, st.Detail)
	res.Bin, res.Version = st.Bin, st.Version
	return res
}

func (r *Runner) Start(ctx context.Context, t *task.Task, opts runner.Options, emit runner.EmitFunc) error {
	if emit == nil {
		emit = func(task.Event) error { return nil }
	}
	path, err := exec.LookPath(r.cfg.ClaudeBin)
	if err != nil {
		return cli.Missing("claude", r.cfg.ClaudeBin, "MOBD_CLAUDE_BIN", err, emit)
	}
	if t.Workdir != "" {
		// Keep the shared runner's defaults unchanged for other conversations.
		scoped := *r
		scoped.cfg.ClaudeWorkDir = t.Workdir
		r = &scoped
	}
	stdin, err := promptMessage(t.Prompt, opts.Images)
	if err != nil {
		return err
	}
	settings, err := r.connectionSettings()
	if err != nil {
		// Claude may still log in another way (claude /login, the environment).
		if err := emit(task.Event{Type: "log", Message: "personal Claude login settings not passed on: " + err.Error()}); err != nil {
			return err
		}
		settings = ""
	}
	env := append(os.Environ(), opts.Env...)
	if opts.ToolTimeout > 0 {
		// Lets ask_user block while the user decides.
		env = append(env, fmt.Sprintf("MCP_TOOL_TIMEOUT=%d", opts.ToolTimeout.Milliseconds()))
	}
	return cli.Run(ctx, cli.Command{
		Name: "claude", Path: path, Args: r.buildArgs(t, opts, settings), Dir: r.cfg.ClaudeWorkDir, Env: env, Stdin: bytes.NewReader(stdin),
		Cgroup: opts.Cgroup, OOMScoreAdj: opts.OOMScoreAdj, Started: opts.Started,
	}, newParser(emit, opts.SaveImage), emit)
}

// settings is the --settings file with the personal login settings, or "".
func (r *Runner) buildArgs(t *task.Task, opts runner.Options, settings string) []string {
	server := map[string]any{"command": r.cfg.MobMCPCommand, "args": r.cfg.MobMCPArgs}
	if r.cfg.MobMCPArgs == nil {
		server["args"] = []string{}
	}
	if len(opts.MCPEnv) > 0 {
		server["env"] = opts.MCPEnv
	}
	mcpConfig, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"mob-mcp": server}})
	args := []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		// Only mob's MCP server; the user's own servers and plugins do not apply.
		"--strict-mcp-config", "--mcp-config", string(mcpConfig),
	}
	args = append(args, r.settingArgs(settings)...)
	if opts.Approve() {
		args = append(args, "--permission-mode", "manual", "--permission-prompt-tool", ApproveTool,
			"--allowedTools", strings.Join(safeTools, ","))
	} else {
		args = append(args, "--permission-mode", "bypassPermissions")
	}
	if opts.Instructions != "" {
		args = append(args, "--append-system-prompt", opts.Instructions)
	}
	if t.Model != "" {
		args = append(args, "--model", t.Model)
	}
	if t.Effort != "" {
		args = append(args, "--effort", t.Effort)
	}
	if t.ResumeID != "" {
		args = append(args, "--resume", t.ResumeID)
	}
	return args
}

// promptMessage is the stream-json user message: the prompt plus attached images.
func promptMessage(prompt string, images []string) ([]byte, error) {
	content := []map[string]any{{"type": "text", "text": prompt}}
	for _, path := range images {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read attachment: %w", err)
		}
		content = append(content, map[string]any{"type": "image", "source": map[string]any{
			"type": "base64", "media_type": imageType(path), "data": base64.StdEncoding.EncodeToString(data),
		}})
	}
	msg, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	return append(msg, '\n'), err
}

func imageType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return "image/png"
}
