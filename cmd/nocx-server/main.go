// Command nocx-server is the nocx coordinator: the Go backend running as a
// process of its own rather than as a part of the Wails window, so a
// session and the work in it outlive the window (design §1).
//
// It is a normal foreground process. It does NOT daemonise itself: setsid,
// the /dev/null stdio and the readiness wait are the LAUNCHER's job, which
// is deliberate — the thing that must decide whether a daemon is already
// running is the thing that would otherwise raise a second one, and it is
// on the other side of this binary (design §4, "Client startup").
//
// What it adds over cmd/devharness, which is otherwise the same two calls,
// is the discovery socket: devharness prints its port and token on stdout
// for a test runner to grep, and a token on stdout is exactly what the
// coordinator's threat model forbids (design §6). Here the token leaves the
// process only through a unix socket whose peer uid has been checked.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/shady2k/nocx/internal/app"
	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/deploy/artifacts"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/toolendpoint"
	"github.com/shady2k/nocx/internal/version"
)

func main() {
	// The same descriptor supplied to app.about by app.New. No app, profile,
	// socket or keystore is opened for packaged-artifact metadata inspection.
	if len(os.Args) == 2 && os.Args[1] == "--build-info" {
		if err := writeBuildInfo(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	// Answered before anything is constructed: no app, no socket, no lock.
	// A release smoke check needs the COORDINATOR's version, and asking the
	// application for it answers a different question — today the two are
	// linked from one -ldflags in one step and cannot differ, which is
	// exactly why nobody would notice the day they did.
	//
	// Printed on stdout, unlike everything else this binary says. The
	// "stdout carries nothing" rule is about the detached daemon, whose
	// stdout is /dev/null; this invocation is not that daemon, and a person
	// or a script running `nocx-server --version` reads stdout.
	//
	// [version.Requested] is a scan, not a flag parser: this binary accepts
	// no flag that takes a value, so that a token cannot arrive by argv
	// (design §6).
	if version.Requested(os.Args[1:]) {
		fmt.Printf("nocx-server %s (commit %s, built %s)\n", version.Version, version.Commit, version.Date)
		return
	}

	// Every diagnostic goes to stderr: stdout carries nothing, because a
	// detached daemon's stdout is /dev/null and anything written there is
	// a fact nobody will ever read.
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	if err := run(logger); err != nil {
		logger.Error("nocx-server stopped", "error", err)
		// A second daemon refusing to start is the lock working, not a
		// crash, and a launcher racing another window has to be able to
		// tell the two apart from an exit status alone.
		if errors.Is(err, coordinator.ErrAlreadyRunning) {
			os.Exit(3)
		}
		os.Exit(1)
	}
}

func writeBuildInfo() error {
	if os.Getenv("NOCX_BUILD_INFO_LOCAL_HELPER") != "1" {
		return json.NewEncoder(os.Stdout).Encode(version.Info())
	}
	// Inspect the very same bytes that local installation reads, for the
	// slice of the packaged server the release runner invoked.
	source, ok := artifacts.DefaultSource.(deploy.LocalArtifactSource)
	if !ok {
		return errors.New("embedded local helper source is unavailable")
	}
	archive, _, err := source.LocalArtifact(
		deploy.Platform{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH},
	)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(archive)
	return err
}

// run is the composition root: it constructs the real implementations and
// wires them, so nothing below has to choose between a real one and a
// double (AD-8).
func run(logger *slog.Logger) error {
	paths, err := storage.NewAppPaths()
	if err != nil {
		return err
	}

	// No options. The WS server's default is loopback with an OS-chosen
	// port, and a coordinator that could be told to bind elsewhere is a
	// coordinator that can be told to bind off loopback (design §6). The
	// keystore stance is D10's, not a flag's.
	a, err := app.New(app.WithSudoAcceptance(sudoAcceptanceEnabled()))
	if err != nil {
		return err
	}

	// ONE SINK FROM HERE ON (nocx-halpn, nocx-4l2a5.2). The logger above
	// writes to stderr, and internal/coordinator/spawn.go gives the daemon it
	// launches no stderr at all — os/exec makes a nil Stderr /dev/null. So
	// every line this process wrote through it was discarded in the shipped
	// product, including the tool endpoint's diagnostic for the one failure
	// that most needs one: an error nobody classified. It survived a dev run
	// only because scripts/dev-web.sh redirects into a temp file nobody is
	// told about.
	//
	// The app opens the backend log file and logs to it AND to stderr, so
	// taking its logger is what makes the two halves of this process one log.
	// It cannot be taken earlier: the file lives in the profile directory the
	// app resolves, and nothing above this line has anywhere to write.
	logger = a.Slog()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// This composition root's own copy of the wiring App.Start does
	// internally (nocx-n14oo.9): a.Shutdown below and anything else this
	// file calls with ctx directly — not through App — answer log.From(ctx)
	// with the same logger, rather than the package default.
	ctx = nocxlog.WithLogger(ctx, nocxlog.NewSlogAdapter(logger))
	if startErr := a.Start(ctx); startErr != nil {
		return startErr
	}
	defer a.Shutdown(ctx)
	workerSocket, err := startToolEndpoint(a, coordinator.RuntimeDir(paths),
		coordinator.SystemPeerCredentials{}, coordinator.SystemPathOwner{},
		coordinator.SelfUID(), logger)
	if err != nil {
		return err
	}
	if workerSocket != nil {
		// A local pane is opened on a SEPARATE process — this machine's own
		// helper daemon (cmd/nocx-helper) — and that process learns this
		// backend's tool.sock only by being told: see
		// App.SetLocalToolSocketPath and, past the process boundary,
		// internal/helper/endpoint.Ensure (nocx-2tesu). Asked of the
		// endpoint rather than recomputed from its directory, because
		// internal/toolendpoint is the one owner of the socket's name
		// (AD-8) and this is the only call site outside it that needs to
		// know the value.
		a.BindAssistantEndpoint(workerSocket)
		a.SetLocalToolSocketPath(workerSocket.SocketPath())
		defer func() {
			if closeErr := workerSocket.Close(); closeErr != nil {
				logger.Error("closing the worker socket", "error", closeErr)
			}
		}()
	}

	// After Start, so the address and the token exist to be handed out.
	// The token is read by the socket and by nothing else on this path: it
	// is not printed, not written to a file and not put in the
	// environment.
	socket, err := coordinator.NewServer(coordinator.Config{
		Dir:     coordinator.RuntimeDir(paths),
		Build:   coordinator.Build{Version: version.Version, Commit: version.Commit, BuiltAt: version.Date},
		Backend: backend{ws: a.Transport},
		// THE WINDOW'S DROPPED FILES ARE MINTED HERE (nocx-4qlbd). The
		// window process is the only party that ever sees a native drop's absolute
		// paths, and it hands them over on this socket; the daemon turns them into
		// source tickets with the transport's own store, so the gesture lands on
		// the one mint instead of a second one beside it.
		Dropper: a.UploadSources,
		Peers:   coordinator.SystemPeerCredentials{},
		Owner:   coordinator.SystemPathOwner{},
		SelfUID: coordinator.SelfUID(),
		Logger:  logger,
	})
	if err != nil {
		return err
	}
	if err := socket.Start(); err != nil {
		return err
	}
	defer func() {
		if err := socket.Close(); err != nil {
			logger.Error("closing the discovery socket", "error", err)
		}
	}()

	logger.Info("nocx-server ready",
		"version", version.Version,
		"commit", version.Commit,
		"protocol", coordinator.ProtocolVersion,
		"socket", socket.SocketPath(),
	)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	logger.Info("nocx-server shutting down")
	return nil
}

// startToolEndpoint publishes the worker socket only when the application has
// both sides of the common worker pipeline. A missing authorizer is a deliberate
// refusal to publish, not a socket that rejects every request.
func startToolEndpoint(a *app.App, dir string, peers coordinator.PeerCredentials, owner coordinator.PathOwner, selfUID uint32, logger *slog.Logger) (*toolendpoint.Endpoint, error) {
	if a == nil || a.ToolAuthorizer == nil || a.ToolDispatcher == nil {
		return nil, nil
	}
	endpoint, err := toolendpoint.New(toolendpoint.Config{
		Dir:      dir,
		Peers:    peers,
		Owner:    owner,
		SelfUID:  selfUID,
		Auth:     a.ToolAuthorizer,
		Dispatch: a.ToolDispatcher,
		Observer: a.ToolSurfaceObserver,
		Logger:   logger,
		// THE LANE: the process whose forwarded connections may name a pane.
		// Asked of the app rather than decided here because the answer is
		// which process this coordinator dialed its helper as, and the app is
		// what holds that connection (nocx-50w7p.16).
		Lane: a.ToolLane,
	})
	if err != nil {
		return nil, err
	}
	if err := endpoint.Start(); err != nil {
		return nil, err
	}
	return endpoint, nil
}

// wsBackend is the part of the running WS server this binary needs, which
// is two facts and no more. *transport.WSServer satisfies it.
type wsBackend interface {
	Addr() string
	Token() string
}

// backend adapts the transport to coordinator.Backend. The adapter is here,
// at the composition root, rather than on either side of it, so the
// coordinator package never sees a transport it could reach further into
// (AD-8).
type backend struct {
	ws wsBackend
}

func (b backend) WSAddress() string { return b.ws.Addr() }
func (b backend) WSToken() string   { return b.ws.Token() }
