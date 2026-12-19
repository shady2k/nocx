// Command nocx-helper is the helper binary. It runs on EVERY machine,
// including yours (level-1 design D11), and it has one boundary: a private
// Unix socket, mode 0600, in a 0700 directory (§5).
//
//	nocx-helper serve            hold the endpoint for this generation and
//	                             serve every connection that reaches it
//	nocx-helper bridge <gen>     connect to that generation's endpoint and
//	                             copy bytes between it and stdin/stdout
//	nocx-helper --licenses       print the third-party notices this binary
//	                             carries (it links libghostty-vt statically)
//
// Locally the coordinator connects to the endpoint directly. Remotely
// `bridge` runs over the pty-less ssh exec lane and the coordinator speaks the
// same protocol through it. There is no second mechanism, no local special
// case, and no code path that exists only for one of them: SSH is a transport
// for REACHING the helper, not the terminal protocol — the same relationship
// internal/apisend/ssh_dialer.go already has with HTTP.
//
// AD-1 is therefore untouched. The binary data plane is not re-wrapped in
// JSON-RPC; it is the same plane on a different socket.
//
// The helper serves the git service and the SESSION service — it spawns the
// shell and owns its PTY, which is what makes it the integration rather than a
// script (D3); files and ports are still reserved names.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/shady2k/nocx/internal/coordinator"
	fshostsvc "github.com/shady2k/nocx/internal/filesystem/hostsvc"
	filesystemlocal "github.com/shady2k/nocx/internal/filesystem/local"
	"github.com/shady2k/nocx/internal/git/hostsvc"
	"github.com/shady2k/nocx/internal/git/local"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/fishchannel"
	"github.com/shady2k/nocx/internal/helper/host"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/notices"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/helper/session"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/mcpstdio"
	"github.com/shady2k/nocx/internal/portsprobe"
	portshostsvc "github.com/shady2k/nocx/internal/portsprobe/hostsvc"
	"github.com/shady2k/nocx/internal/sudoask"
	"github.com/shady2k/nocx/internal/version"
)

func main() {
	// A ticket entry point has one output: the password on sudo's private
	// pipe. Dispatch it before ordinary helper logging and initialization.
	if _, askpass := sudoask.TicketFromArgv0(os.Args[0]); askpass {
		if runtime.GOOS != "linux" {
			os.Exit(1)
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		err := sudoask.RunAskpass(ctx, os.Args[0], os.Stdout, coordinator.SystemPeerCredentials{}, coordinator.SelfUID(), nil)
		stop()
		if err != nil {
			os.Exit(1)
		}
		return
	}
	if ticket, launch := sudoask.LauncherFromArgv0(os.Args[0]); launch {
		if runtime.GOOS != "linux" || len(os.Args) != 1 {
			os.Exit(1)
		}
		args, err := sudoask.LaunchArguments(context.Background(), os.Args[0], coordinator.SystemPeerCredentials{}, coordinator.SelfUID())
		if err != nil {
			os.Exit(1)
		}
		entry := filepath.Join(filepath.Dir(os.Args[0]), "askpass-"+ticket)
		env := slices.DeleteFunc(os.Environ(), func(value string) bool {
			return strings.HasPrefix(value, "SUDO_ASKPASS=")
		})
		env = append(env, "SUDO_ASKPASS="+entry)
		// Replace the launcher so the original foreground job and sudo's
		// exit status remain the shell's own observations.
		const systemSudo = "/usr/bin/sudo"
		//nolint:gosec // The authenticated ticket supplies the approved argv. The sudo executable and flags are fixed.
		_ = syscall.Exec(systemSudo, append([]string{systemSudo, "-A", "--"}, args...), env)
		os.Exit(1)
	}
	// stdout is the wire — for the bridge it is literally the ssh channel —
	// so every diagnostic goes to stderr (D22).
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	args := os.Args[1:]
	if isBridgeAliasName(os.Args[0]) {
		os.Exit(runBridgeAlias(log, args))
	}
	if len(args) == 4 && args[0] == crashReceiverCommand {
		if err := receiveCrashReport(os.Stdin, args[1], args[2], args[3]); err != nil {
			ctx := nocxlog.WithLogger(context.Background(), nocxlog.NewSlogAdapter(log))
			nocxlog.From(ctx).Warn("helper crash report could not be saved", "path", args[1], "err", err)
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if len(args) > 0 && args[0] == "fish-channel" {
		code, err := fishchannel.Run(ctx, args[1:], os.Stdin, os.Stdout)
		if err != nil {
			fmt.Fprintf(os.Stderr, "nocx-helper: %v\n", err)
		}
		os.Exit(code)
	}
	if len(args) > 0 && args[0] == "agent-exec" {
		code, err := fishchannel.ExecAgent(ctx, args[1:])
		if err != nil {
			fmt.Fprintf(os.Stderr, "nocx-helper: %v\n", err)
		}
		os.Exit(code)
	}
	if len(args) == 3 && args[0] == "mcp" && args[1] == "--socket" && args[2] != "" {
		if err := mcpstdio.Serve(ctx, os.Stdin, os.Stdout, args[2], log); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("mcp", "err", err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 1 && args[0] == "--licenses" {
		// A binary that links libghostty-vt statically owes the licences of
		// what is inside it, and this helper is distributed twice over: it
		// ships inside the app for the local install, and it is written to
		// hosts nobody here controls. Carrying the notices INSIDE it is what
		// makes one installed file complete — D7's install is
		// content-addressed on this binary alone, so a sibling file would be
		// bytes the install's own completeness claim does not cover — and
		// printing them is what makes them readable there.
		//
		// Handled before the executable is hashed and before any socket is
		// touched: it answers a question about the FILE, so it must work on a
		// host where nothing else about this binary does.
		doc, err := notices.Document()
		if err != nil {
			fmt.Fprintf(os.Stderr, "nocx-helper: %v\n", err)
			os.Exit(1)
		}
		if _, err := os.Stdout.Write(doc); err != nil {
			fmt.Fprintf(os.Stderr, "nocx-helper: printing the third-party notices: %v\n", err)
			os.Exit(1)
		}
		return
	}

	exe, err := os.Executable()
	if err != nil {
		log.Error("executable", "err", err)
		os.Exit(1)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Error("home", "err", err)
		os.Exit(1)
	}
	dir := endpoint.Dir(home)
	startupCtx := nocxlog.WithLogger(ctx, nocxlog.NewSlogAdapter(log))
	if len(args) == 3 && args[0] == deploy.RetireCommand {
		if retireErr := retireGeneration(dir, exe, args[1], args[2]); retireErr != nil {
			if errors.Is(retireErr, errGenerationHeld) {
				os.Exit(deploy.RetireBusy)
			}
			nocxlog.From(startupCtx).Error("retire helper generation", "err", retireErr)
			os.Exit(1)
		}
		return
	}
	contentHash, err := hashFile(exe)
	if err != nil {
		log.Error("content hash", "err", err)
		os.Exit(1)
	}
	// The GENERATION is the content hash of this binary, because a helper
	// install is content-addressed: the generation is not a name assigned to
	// the build, it IS the build, so a durable session handle addresses the
	// exact install that minted it and needs no lookup service (D10).
	generation := proto.GenerationID(contentHash)

	switch {
	case isBridgeAliasName(exe):
		os.Exit(runBridgeAliasWithExe(log, exe, os.Args[0], args))
	case len(args) > 0 && (args[0] == endpoint.ServeCommand || args[0] == endpoint.PrepareRollbackCommand):
		release, err := serveRelease(args[0], args[1:])
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		if err != nil {
			nocxlog.From(startupCtx).Error("serve helper arguments", "err", err)
			os.Exit(2)
		}
		// THE FILE OPENS BEFORE THE FIRST THING THAT CAN REFUSE. The daemon
		// is started with no inherited streams (endpoint.startHelper), so a
		// refusal logged to stderr reaches /dev/null and the app has nothing
		// but "exit status 1" to report — measured 2026-12-11 (nocx-8y0f5):
		// the hold below refused in the AppImage gate's container and no
		// file, log or message anywhere said why. Everything from here
		// answers the daemon's own file.
		//
		// The DAEMON gets a file; the bridge keeps stderr alone, which is
		// where D22 puts it and where somebody is actually reading (servelog.go).
		serveLog, logFile := openServeLog(home, string(generation))
		// This composition root's own wiring (nocx-n14oo.9): everything
		// serve() calls with ctx from here on answers log.From(ctx) with
		// serveLog, the same sink openServeLog just built (stderr, plus the
		// generation's log file when one opened).
		ctx = nocxlog.WithLogger(ctx, nocxlog.NewSlogAdapter(serveLog))
		nocxlog.SetRoot(nocxlog.NewSlogAdapter(serveLog))
		// Use the deployed spelling if a home component was resolved by
		// os.Executable. The hold must name the same generation as SFTP.
		managedExe := exe
		if invoked := os.Args[0]; deploy.IsGenerationDir(filepath.Dir(invoked)) {
			managedExe = invoked
		}
		hold, err := holdServingGeneration(dir, managedExe)
		if err != nil {
			nocxlog.From(ctx).Error("hold helper generation", "err", err)
			if logFile != nil {
				_ = logFile.Close()
			}
			os.Exit(1)
		}
		bindGeneration := (*endpoint.GenerationAdmission).Activate
		if args[0] == endpoint.PrepareRollbackCommand {
			bindGeneration = (*endpoint.GenerationAdmission).BindForRollback
		}
		crash := startCrashReceiver(ctx, exe, home, string(generation))
		code := serve(ctx, serveLog, dir, home, generation, contentHash, exe, release, bindGeneration)
		crash.stop(ctx)
		if logFile != nil {
			_ = logFile.Close()
		}
		if hold != nil {
			_ = hold.Close()
		}
		os.Exit(code)
	case len(args) == 2 && args[0] == endpoint.BridgeCommand:
		ctx = nocxlog.WithLogger(ctx, nocxlog.NewSlogAdapter(log))
		nocxlog.SetRoot(nocxlog.NewSlogAdapter(log))
		os.Exit(bridge(ctx, log, dir, proto.GenerationID(args[1]), generation, exe))
	case len(args) == 1 && args[0] == endpoint.CurrentGenerationCommand:
		if err := printCurrentGeneration(startupCtx, dir, os.Stdout); err != nil {
			nocxlog.From(startupCtx).Error("resolve current helper generation", "err", err)
			os.Exit(1)
		}
	case len(args) == 1 && args[0] == endpoint.ResolveSpawnCommand:
		if err := resolveSpawnGeneration(startupCtx, dir, exe, generation, supportsSSH, os.Stdin, os.Stdout); err != nil {
			nocxlog.From(startupCtx).Error("resolve helper for new sessions", "err", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "usage: nocx-helper %s [-release-commit <commit> -release-built-at <UTC time>] | nocx-helper %s | nocx-helper %s <generation> | nocx-helper %s | nocx-helper %s | nocx-helper mcp --socket <path> | nocx-helper --licenses\n",
			endpoint.ServeCommand, endpoint.PrepareRollbackCommand, endpoint.BridgeCommand, endpoint.CurrentGenerationCommand, endpoint.ResolveSpawnCommand)
		os.Exit(2)
	}
}

// serve holds the endpoint for this generation and serves every connection
// that reaches it, local or bridged.
//
// Starting twice is not an error to a user and is not treated as one: a helper
// of this generation that is ALREADY serving is answered by exiting 0, having
// changed nothing. That is the race two coordinators reaching for the same
// generation at the same time produce, and the socket is the only authority
// present on both sides of it.
func serve(ctx context.Context, log *slog.Logger, dir, home string, generation proto.GenerationID, contentHash, exe string, release version.BuildIdentity, bindGeneration func(*endpoint.GenerationAdmission, context.Context, endpoint.GenerationSelection, func() error) error) int {
	// Everything that can fail and is not the endpoint happens BEFORE the
	// bind. The instance id used to be minted after it, which left one window
	// in which the socket existed and this process was about to exit without
	// ever serving it — a socket with nothing behind it. Nothing repairs that
	// from this side: the next helper's Listen dials it, is refused, and
	// unlinks it (endpoint.clearStale), while a coordinator only ever reports
	// it as no endpoint. Shrinking the window is cheap, so it is shrunk; what
	// remains is bind → Serve, which cannot be removed because binding is what
	// makes serving possible, and a prober cannot mistake it for a slow
	// daemon: net.Listen creates the socket ALREADY LISTENING, so there is no
	// state in which the file exists and nothing has bound it, and a daemon
	// that is merely slow to reach its accept loop still accepts (the kernel
	// queues it) and is told apart by the handshake budget rather than by the
	// file.
	instanceID, err := randomID()
	if err != nil {
		log.Error("instance id", "err", err)
		return 1
	}

	if alreadyServing(ctx, log, dir, generation) {
		if release != (version.BuildIdentity{}) {
			admission, admissionErr := endpoint.OpenGenerationAdmission(dir)
			if admissionErr == nil {
				admissionErr = admission.RefreshRelease(ctx, generation, release)
			}
			if admissionErr != nil {
				nocxlog.From(ctx).Error("refresh serving helper release", "err", admissionErr)
				return 1
			}
		}
		log.Info("a helper of this generation is already serving", "generation", generation)
		return 0
	}

	// The fs service's write sessions hold the SESSION service's daemon
	// admission (nocx-oalo1.12.5) — the last hosted session closing drains this
	// daemon, and an open write session is work that drain waits for. The
	// session service does not exist yet and cannot: its startup grace must not
	// begin before the endpoint does, and the journal must be opened before the
	// endpoint exists. admission is that binding, made between the two.
	admission := &daemonAdmission{}

	// The fs service is a property of the DAEMON, like the sessions: a write
	// session's temporary and the outcome a lost reply is answered with must
	// outlive the connection that started them, so one service serves every
	// host this process accepts and an id it never held is what answers
	// `unknown-outcome` after a restart (nocx-oalo1.12.3).
	//
	// Its write-session JOURNAL is a property of this RUN (nocx-oalo1.12.4): the
	// directory is named by the host and this process's instance id, so a
	// predecessor's directory is never shared, and the flock this construction
	// takes is what tells the next generation the difference between a directory
	// that was abandoned and one that is still serving. The sweep of those
	// predecessors happens inside the construction.
	//
	// It is built BEFORE the bind, with the instance id above, to keep the
	// promise this function's own comment makes: everything that can fail
	// happens before a socket exists, so a helper whose journal cannot be opened
	// never announces itself.
	hostname, err := os.Hostname()
	if err != nil {
		nocxlog.From(ctx).Error("hostname", "err", err)
		return 1
	}
	files, err := fshostsvc.New(filesystemlocal.New(), fshostsvc.JournalConfig{
		Root:       filepath.Join(home, ".nocx", "fs-writes"),
		Hostname:   hostname,
		InstanceID: instanceID,
	}, fshostsvc.WithAdmission(admission),
		// The watch ladder's clock is stated here rather than defaulted, for
		// the reason the keystore stance is: a process's own timers are a
		// decision the composition root makes once and every seam below it can
		// be told about, and a shipped helper that silently took whichever
		// clock a package happened to default to is one a test can never
		// substitute for.
		fshostsvc.WithWatchClock(fshostsvc.RealClock{}))
	if err != nil {
		nocxlog.From(ctx).Error("fs write journal", "err", err)
		return 1
	}
	// Closing the service is what ends the sessions still in flight and what
	// removes this run's directory once nothing is stranded in it. It runs after
	// endpoint.Serve has returned, and that function waits for every connection
	// handler before it does — so no request is in flight here, and a write-open
	// that has not started yet is refused rather than writing into a journal
	// that is already closed.
	defer func() {
		if closeErr := files.Close(); closeErr != nil {
			nocxlog.From(ctx).Warn("fs write journal close", "err", closeErr)
		}
	}()

	factory := local.NewFactory()
	defer factory.Stop()

	// The session service is PROCESS-scoped: it holds the PTYs, their windows
	// and the write capability, and it is constructed once, out here, beside
	// the accept loop rather than inside it. internal/helper/host is one
	// connection's protocol engine and is constructed per accept. That
	// division is the whole of D1 in code: a connection ending releases that
	// connection's reader and its write capability, and every session, window
	// and process survives it.
	// A pane's tool endpoint is NOT read here, and that is the fix rather than
	// an omission (nocx-50w7p.18). This process's environment is the one of
	// whichever coordinator happened to start this generation, and this
	// daemon's endpoint socket is keyed by the GENERATION rather than by a
	// coordinator — so several coordinators ride one daemon (D12), and a value
	// read here once described only the first of them. A pane opened by any
	// other coordinator then carried that coordinator's tool socket, reaching
	// an endpoint whose owner never asked for the pane. The endpoint travels
	// on each spawn instead (proto.SpawnParams.AgentToolEndpoint), named by
	// the only party that knows it.
	//
	// What a pane's shell must exec to reach this generation's MCP adapter IS
	// this daemon's own fact: THIS binary. Taken from os.Executable() rather
	// than handed down, because a path from the coordinator could name a
	// different generation than the one that forks the shell. Unreadable is
	// not fatal: the wrapper's PATH fallback stands and the pane says its tool
	// surface is unavailable, which is the honest degrade rather than a daemon
	// that refuses to serve (nocx-o36tr).
	agentHelperPath, err := os.Executable()
	if err != nil {
		log.Warn("nocx-helper: cannot name its own executable for a pane's agent", "error", err)
		agentHelperPath = ""
	}
	// THE SSH SERVICE THIS DAEMON SERVES, where the build has one
	// (nocx-50w7p.2). The client and the service are opened here, beside the
	// sessions and out of the accept loop, for the same reason they are: they
	// are properties of the DAEMON, not of one connection — one client serves
	// every host this machine hosts for its whole life — and they are released
	// at shutdown with them.
	//
	// It is opened BEFORE the sessions, and that ordering is load-bearing
	// rather than tidy: a helper-hosted pane's process is a shell channel on a
	// connection this client dialed, so the session service is constructed
	// WITH the spawner that client answers (nocx-50w7p.4). Building the
	// sessions first would leave the pane seam nil on a build that can dial —
	// which is the state the dependency test calls out by name: a local helper
	// that refuses every ssh pane while announcing nothing wrong.
	//
	// holdSSHClient is a build fact: a helper built with nocx_local_ssh opens
	// a client and a service and says so, and one built without it — every
	// artifact `make helpers` produces, which is what reaches a host nobody
	// here controls — returns a seam that registers nothing, so every ssh op is
	// answered `unknown_service`.
	sshCap, err := holdSSHClient(log, admission)
	if err != nil {
		log.Error("ssh client", "err", err)
		return 1
	}
	defer sshCap.release()

	daemonCtx, stopDaemon := context.WithCancel(ctx)
	defer stopDaemon()
	sudoBroker, closeSudoBroker := openSudoBroker(daemonCtx, agentHelperPath)
	defer closeSudoBroker()
	generationAdmission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		nocxlog.From(ctx).Error("open helper generation admission", "err", err)
		return 1
	}
	var ln net.Listener
	selection := endpoint.GenerationSelection{Generation: generation, Release: release, SSH: sshCap.sessionSpawner != nil}
	err = bindGeneration(generationAdmission, daemonCtx, selection, func() error {
		var listenErr error
		ln, listenErr = endpoint.Listen(dir, generation)
		return listenErr
	})
	if ln != nil {
		defer func() { _ = ln.Close() }()
	}
	if errors.Is(err, endpoint.ErrAlreadyServing) {
		nocxlog.From(ctx).Info("another helper took the endpoint first", "generation", generation)
		return 0
	}
	if err != nil {
		nocxlog.From(ctx).Error("bind helper generation", "generation", generation, "err", err)
		return 1
	}
	log.Info("serving", "endpoint", ln.Addr(), "generation", generation, "binary", exe)
	sessions := session.New(session.Options{
		ReserveGeneration: func(ctx context.Context) (func(), error) {
			return generationAdmission.Reserve(ctx, generation)
		},
		Generation:     generation,
		StartupGrace:   session.MeasuredStartupGrace,
		ConnectedGrace: session.ConnectedIdleGrace,
		OnDrained:      stopDaemon,
		Spawner:        session.NewLocalSpawner(log, session.Shell{}, agentHelperPath),
		SudoBroker:     sudoBroker,
		SSHSpawner:     sshCap.sessionSpawner,
		Inspector:      session.NewInspector(),
		Log:            log,
		Limits:         session.DefaultLimits(),
	})
	defer sessions.Close()
	// The daemon's admission is the session service's lifecycle; the fs service
	// was built with this binding before the endpoint existed.
	admission.sessions = sessions

	if err := endpoint.Serve(daemonCtx, ln, func(conn net.Conn) {
		h := host.New(conn, conn, contentHash, instanceID, log)
		// Which services this build answers is decided by
		// registerHelperServices, in one place (services.go) — including
		// whether an ssh service is among them, which is the whole of what
		// nocx_local_ssh changes about a helper.
		registerHelperServices(h, hostsvc.New(factory), sessions, files, portshostsvc.New(portsprobe.NewExecRunner()), sshCap, sudoBroker)
		// The connection is bound to the service, not the other way round:
		// the sessions outlive it. These are the two lines that used to sit
		// in main around one stdin/stdout connection and now sit inside the
		// accept loop, which is why Bind exists at all rather than the sink
		// being a constructor argument.
		release := sessions.Bind(h)
		defer release()

		if err := h.Serve(daemonCtx); err != nil {
			// A version mismatch ends this CONNECTION and nothing else. It
			// was the process's exit code while the helper served exactly one
			// connection over stdin/stdout; a daemon holding somebody's
			// running shell may not exit because one caller spoke the wrong
			// version at it.
			log.Info("connection ended", "err", err)
		}
	}); err != nil {
		log.Error("serve", "err", err)
		return 1
	}
	return 0
}

// alreadyServing asks whether a helper of this generation is already holding
// the endpoint, by CONNECTING TO IT AS A COORDINATOR DOES — the same
// endpoint.Dial, the same carrier, the same handshake. A socket that accepts
// is only evidence that something accepts; a completed hello, sentinel and
// hello-ok carrying this content hash is the fact (D4: liveness is a fact,
// never an inference from an error).
//
// It takes the generation and NOT a content hash beside it, because they are
// the same value — the generation IS this binary's content hash — and two
// parameters for one fact is a drift waiting to be introduced.
//
// A "no" here is never a verdict either: it means this process saw nothing
// serving and may try to bind. If it is wrong, Listen finds the live socket
// and refuses.
func alreadyServing(ctx context.Context, log *slog.Logger, dir string, generation proto.GenerationID) bool {
	// The local carrier, which is one thing and not two: the probe a daemon
	// makes of its own generation and the connection a coordinator makes to it
	// are the same dial, the same socket adapter and the same handshake, so
	// there is no second implementation to drift.
	//
	// No binary is offered, and that is the whole difference between this
	// caller and the coordinator's: a process that is about to bind the
	// endpoint must not start a competitor for it.
	c, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir:        dir,
		Generation: generation,
		Log:        log,
	})
	if err != nil {
		log.Info("nothing of this generation answers on the endpoint", "err", err)
		return false
	}
	_ = c.Close()
	return true
}

func isBridgeAliasName(argv0 string) bool {
	return filepath.Base(argv0) == path.Base(deploy.InstalledBridge(""))
}

func isValidBridgeGenerationArg(arg string) bool {
	if len(arg) != 64 {
		return false
	}
	for i := 0; i < len(arg); i++ {
		c := arg[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func runBridgeAlias(log *slog.Logger, args []string) int {
	if len(args) != 1 || !isValidBridgeGenerationArg(args[0]) {
		fmt.Fprintf(os.Stderr, "usage: %s <generation>\n", path.Base(deploy.InstalledBridge("")))
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		log.Error("executable", "err", err)
		return 1
	}
	return runBridgeAliasWithExe(log, exe, os.Args[0], args)
}

func runBridgeAliasWithExe(log *slog.Logger, exe, argv0 string, args []string) int {
	if len(args) != 1 || !isValidBridgeGenerationArg(args[0]) {
		fmt.Fprintf(os.Stderr, "usage: %s <generation>\n", path.Base(deploy.InstalledBridge("")))
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	home, err := os.UserHomeDir()
	if err != nil {
		log.Error("home", "err", err)
		return 1
	}
	contentHash, err := hashFile(exe)
	if err != nil {
		log.Error("content hash", "err", err)
		return 1
	}
	generation := proto.GenerationID(contentHash)
	dir := endpoint.Dir(home)
	serveExe := serveExecutableForBridge(exe, argv0)
	ctx = nocxlog.WithLogger(ctx, nocxlog.NewSlogAdapter(log))
	nocxlog.SetRoot(nocxlog.NewSlogAdapter(log))
	return bridge(ctx, log, dir, proto.GenerationID(args[0]), generation, serveExe)
}

// serveExecutableForBridge resolves the canonical nocx-helper path sibling to
// the running bridge so cold daemon spawns keep the nocx-helper process name and
// pass holdServingGeneration.
func serveExecutableForBridge(exe, argv0 string) string {
	dir := filepath.Dir(exe)
	if invokedDir := filepath.Dir(argv0); deploy.IsGenerationDir(invokedDir) {
		dir = invokedDir
	}
	return deploy.InstalledBinary(dir)
}

// bridge connects to the endpoint for the generation the coordinator asked for
// and copies bytes between it and this process's stdin and stdout — which, run
// over the pty-less ssh exec lane, are the ssh channel.
//
// It is stateless and disposable: it holds no session, no window and no lock,
// so killing it drops one attachment (D2) and ends nothing. Nothing is
// forwarded and no port forwarding is configured: the connection it makes is
// to a socket on the machine it is running on.
//
// It needs no authentication of its own, because reaching that socket already
// required becoming the account (D12). A non-ssh carrier must supply one; that
// is the carrier's problem, not this protocol's.
func bridge(ctx context.Context, log *slog.Logger, dir string, want, generation proto.GenerationID, exe string) int {
	conn, err := endpoint.Ensure(ctx, dir, want, generation, exe)
	if err != nil {
		log.Error("bridge", "generation", want, "err", err)
		if errors.Is(err, endpoint.ErrNoEndpoint) {
			return endpoint.ExitNoEndpoint
		}
		return 1
	}
	defer func() { _ = conn.Close() }()

	if err := endpoint.Bridge(ctx, os.Stdin, os.Stdout, conn); err != nil {
		log.Info("bridge ended", "err", err)
	}
	return 0
}

// hashFile hashes the running binary's bytes; the content hash travels in
// the hello-ok so the backend can verify the installed helper is the one it
// deployed (D7), and it is this install's generation (D10).
func hashFile(path string) (string, error) {
	data, err := os.ReadFile(path) // #nosec G304 — the path is the running binary, from os.Executable()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// randomID mints the instance id that distinguishes one helper run from
// another.
func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
