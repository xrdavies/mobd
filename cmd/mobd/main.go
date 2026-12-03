package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/xrdavies/mobd/internal/api"
	"github.com/xrdavies/mobd/internal/config"
	"github.com/xrdavies/mobd/internal/control"
	"github.com/xrdavies/mobd/internal/desktop"
	"github.com/xrdavies/mobd/internal/maintenance"
	"github.com/xrdavies/mobd/internal/mcpserver"
	"github.com/xrdavies/mobd/internal/pairing"
	"github.com/xrdavies/mobd/internal/runner"
	"github.com/xrdavies/mobd/internal/runner/acp"
	"github.com/xrdavies/mobd/internal/runner/claude"
	"github.com/xrdavies/mobd/internal/runner/codex"
	"github.com/xrdavies/mobd/internal/runner/pi"
	"github.com/xrdavies/mobd/internal/service"
	"github.com/xrdavies/mobd/internal/task"
)

// memoryLimit is mobd's soft heap limit (runtime/debug.SetMemoryLimit), unless GOMEMLIMIT is set.
const memoryLimit = 256 << 20

// version is set from the release tag with -ldflags.
var version = "0.7.1"

const usage = `Usage: mobd <command> [options]
  init       Create ~/.mobd/config.json (never overwrite)
  serve      Run in the foreground (also the default command)
  start      Start the background service (LaunchAgent / systemd user unit); --login starts it at login or boot
  stop       Stop the background service and disable start at login; on Linux asks whether to
             close the conversations' desktops (--close-desktops, --keep-desktops)
  restart    Reload configuration and restart; preserve login setting
  status     Show background service address and health
  permissions  Approve the macOS permissions mobd and its agents need (start and restart ask
             for missing ones when run in a terminal)
  logs       Follow background service logs
  link       print a one-use pairing link and QR for the remote address (mobd remote), else the
             LAN one; --lan: the LAN address; --url ORIGIN: that address; --close: close invitations
  remote     show remote access; setup: Tailscale Serve or Cloudflare Tunnel; off: turn it off
  clients    list | revoke CLIENT_ID | delete CLIENT_ID (local management)
  connections  List authenticated active requests and streams
  auth       reset --yes: invalidate all clients and invitations
  desktops   list | close SESSION | wake SESSION | logs SESSION | seed SESSION | doctor (Linux desktops)
  usb        status | setup | remove: import USB devices shared from Mob Desktop (Linux: the
             helper, needs sudo; macOS: the USB receiver app)
  uninstall  Close every desktop, stop mobd and remove its service; keeps settings and data
  upgrade    Install the latest mobd and restart it (refused while tasks run); --check only
             reports whether one is available; --version X.Y.Z; --json
  maintain   (started by mobd) run a restart requested from the apps: --operation ID
  mcp        Run the built-in MCP server over stdio
  --version  Print version
  --help     Show help

serve/start/restart options:
  --config PATH       JSON config (default ~/.mobd/config.json)
  --listen HOST:PORT  HTTP bind address
  --codex-bin PATH    Codex executable
  --workdir PATH      Codex working directory
  --state-path PATH   Conversation snapshot
  --control-socket PATH  Local management socket (default ~/.mobd/run/control.sock)
  --max-running N    Concurrent tasks (default 1)
Configuration: flags > exported MOBD_* environment > JSON > defaults.
Management commands accept --socket PATH or MOBD_CONTROL_SOCKET.
No .env file is read. Background commands operate on one service per user.
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(args []string) error {
	command := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") || command == "help" {
		fmt.Print(usage)
		return nil
	}
	if len(args) == 1 && args[0] == "--version" || command == "version" {
		fmt.Println("mobd", version)
		return nil
	}
	if command == "link" || command == "clients" || command == "connections" || command == "auth" {
		return manage(command, args)
	}
	if command == "desktops" {
		return desktopsCommand(args)
	}
	if command == "remote" {
		return remoteCommand(args)
	}
	if command == "usb" {
		return usbCommand(args)
	}
	if command == "usb-helper" {
		return usbHelper(args)
	}
	if command == "uninstall" {
		return uninstall(args)
	}
	if command == "upgrade" {
		return upgradeCommand(args)
	}
	if command == "maintain" {
		return maintainCommand(args)
	}
	if command == "permissions" {
		return permissionsCommand(args)
	}
	if command == "mcp" {
		if len(args) != 0 {
			return errors.New("usage: mobd mcp")
		}
		log.SetOutput(os.Stderr)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return mcpserver.Run(ctx, version)
	}
	if command == "init" {
		fs := flag.NewFlagSet("init", flag.ContinueOnError)
		path, err := config.DefaultPath()
		if err != nil {
			return err
		}
		fs.StringVar(&path, "config", path, "JSON config path")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("usage: mobd init [--config PATH]")
		}
		found, err := config.InitAgents(path)
		if err != nil {
			return err
		}
		fmt.Println("Created", path)
		printAgents(found)
		return nil
	}
	if command == "stop" {
		return stop(args)
	}
	if command == "status" || command == "logs" {
		if len(args) != 0 {
			return fmt.Errorf("%s does not take options", command)
		}
		manager, err := newService()
		if err != nil {
			return err
		}
		if command == "status" {
			return manager.Status()
		}
		return manager.Logs()
	}
	if command != "serve" && command != "start" && command != "restart" {
		return fmt.Errorf("unknown command %q\n%s", command, usage)
	}
	login := false
	if command != "serve" {
		filtered := make([]string, 0, len(args))
		for _, arg := range args {
			if arg == "--login" {
				login = true
			} else {
				filtered = append(filtered, arg)
			}
		}
		args = filtered
	}
	if command == "restart" && len(args) == 0 {
		manager, err := service.New()
		if err != nil {
			return err
		}
		args, err = manager.SavedArgs()
		if err != nil {
			return err
		}
	}
	cfg, path, err := config.Load(args)
	if err != nil {
		return err
	}
	if command != "serve" {
		manager, err := service.New()
		if err != nil {
			return err
		}
		st := maintenance.Store{Dir: manager.Dir()}
		if command == "restart" {
			// Validates first and falls back to the last config that worked (docs/remote-maintenance.md).
			login = login || manager.LoginEnabled()
			state, err := maintenance.Restart(st, manager, args, login, nil)
			if state == maintenance.StateRolledBack {
				fmt.Fprintf(os.Stderr, "%v\nmobd is running on the previous config; the refused one is in %s\n", err, st.Rejected())
				return err
			}
			if err != nil {
				return err
			}
		} else {
			if err := manager.Start(cfg, args, login); err != nil {
				return err
			}
			if err := st.SaveLastGood(path); err != nil {
				log.Printf("saving the last good config: %v", err)
			}
		}
		fmt.Printf("mobd started; listen=%s; health=%s/health\nconfig=%s; logs=%s\n", cfg.ListenAddr, service.LocalURL(cfg.ListenAddr), path, manager.LogPath())
		afterStart(cfg.ControlSocket, func() error {
			if err := manager.Stop(); err != nil {
				return err
			}
			return manager.Start(cfg, args, login)
		})
		return nil
	}
	return serve(cfg, path)
}

// stop stops the background service; desktops are kept unless closed with --close-desktops or
// a "y" at the prompt.
func stop(args []string) error {
	socket, err := controlSocket()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	fs.StringVar(&socket, "socket", socket, "Running mobd management socket")
	closeFlag := fs.Bool("close-desktops", false, "Close every conversation's desktop")
	keepFlag := fs.Bool("keep-desktops", false, "Keep desktops without asking (the default without a terminal)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: mobd stop [--close-desktops | --keep-desktops] [--socket PATH]")
	}
	desktops, err := stopDesktops(socket, *closeFlag, *keepFlag)
	if err != nil {
		return err
	}
	manager, err := newService()
	if err != nil {
		return err
	}
	if err := manager.Stop(); err != nil {
		return err
	}
	fmt.Fprintf(cliOut, "mobd stopped%s; login startup disabled\n", desktops)
	return nil
}

func streamPort(cfg config.Config) string {
	if cfg.StreamPort == 0 {
		return "random"
	}
	return strconv.Itoa(cfg.StreamPort)
}

func serve(cfg config.Config, path string) error {
	// The Windows service has no one capturing its output: it writes mobd.log itself.
	serviceLog(path)
	// Ask for missing macOS TCC grants before starting the remote API.
	desktop.RequestPermissions()

	// Bind before opening state so a duplicate server cannot modify the snapshot.
	listener, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return err
	}
	defer listener.Close()
	if cfg.StreamPort > 0 {
		udp, err := net.ListenUDP("udp", &net.UDPAddr{Port: cfg.StreamPort})
		if err != nil {
			return fmt.Errorf("live desktop UDP port %d: %w", cfg.StreamPort, err)
		}
		defer udp.Close()
		cfg.StreamUDP = udp
	}

	management, release, err := control.Listen(cfg.ControlSocket)
	if err != nil {
		return err
	}
	defer release()
	auth, err := pairing.Open(filepath.Join(cfg.DataDir, "auth.json"))
	if err != nil {
		return err
	}
	defer auth.Close()

	// A soft heap limit: the garbage collector works harder near it instead of letting the heap
	// grow to twice what is live. GOMEMLIMIT, when set, wins.
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(memoryLimit)
	}
	store, err := task.OpenStore(cfg.StatePath)
	if err != nil {
		return fmt.Errorf("open conversation state: %w", err)
	}
	store.SetExchangeBudget(cfg.ExchangeTurns)
	// Written last on the way out: turns finished by the shutdown are saved, pending changes too.
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("save conversation: %v", err)
		}
	}()
	available := map[string]runner.Runner{codex.Name: codex.New(cfg), claude.Name: claude.New(cfg), pi.Name: pi.New(cfg)}
	// Agents spoken to over the Agent Client Protocol (docs/agent-adapters.md): configured ones and presets.
	acpAgents := cfg.AllACP()
	for name, a := range acpAgents {
		acp.ClientVersion = version
		available[name] = acp.New(name, a, cfg)
	}
	var runners []runner.Runner
	for _, name := range cfg.Runners {
		rn, ok := available[name]
		if !ok {
			return fmt.Errorf("unknown runner %q", name)
		}
		runners = append(runners, rn)
	}
	desktops := newProvider(cfg, store)
	if desktops != nil {
		// Desktops outlive mobd; the next one finds them.
		defer desktops.Shutdown()
	}
	srv := api.New(cfg, store, auth, desktops, runners...)
	managed := false
	if m, err := maintenanceFor(path, os.Args[1:]); err != nil {
		log.Printf("remote config and restart unavailable: %v", err)
	} else {
		srv.SetMaintenance(m)
		managed = m.Service
	}
	supported := []runner.Runner{available[codex.Name], available[claude.Name], available[pi.Name]}
	for _, name := range slices.Sorted(maps.Keys(acpAgents)) {
		supported = append(supported, available[name])
	}
	srv.SetSupported(supported...)

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	defer httpSrv.Close()

	// A signal, or POST /shutdown on the control socket (`mobd stop` on Windows, which has none).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	adminSrv := &http.Server{Handler: control.Handler(control.Deps{Pairing: auth, Desktops: srv,
		Grants: serverGrants{list: desktop.Grants, probe: probePermissions}, Listen: cfg.ListenAddr,
		Version: version, Executable: executablePath(), LoginStartup: loginStartup(), Busy: srv.Busy, Managed: managed,
		Shutdown: stop}),
		// Closing every desktop (stop, uninstall) can take a while.
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 5 * time.Minute}
	defer adminSrv.Close()
	serveErr := make(chan error, 2)
	go func() { serveErr <- adminSrv.Serve(management) }()
	go func() {
		log.Printf("mobd listening on %s, live desktop UDP %s; health=%s/health (runners=%s default=%s)", cfg.ListenAddr, streamPort(cfg), cfg.SelfURL(), strings.Join(cfg.Runners, ","), srv.DefaultAgent())
		serveErr <- httpSrv.Serve(listener)
	}()

	select {
	case <-ctx.Done():
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			srv.Close()
			return err
		}
	}
	srv.Close()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	log.Printf("mobd stopped")
	return nil
}

// executablePath is this binary's resolved path ("" if unknown), reported on the control socket.
func executablePath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}

// loginStartup reports the background service's login startup, or nil without service management.
func loginStartup() func() bool {
	manager, err := service.New()
	if err != nil {
		return nil
	}
	return manager.LoginEnabled
}
