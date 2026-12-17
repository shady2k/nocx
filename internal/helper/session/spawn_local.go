package session

import (
	"context"
	"io"
	"log/slog"
	"os"
	"sort"
	"syscall"

	"github.com/shady2k/nocx/internal/lifecyclechannel"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/loginshell"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/shellintegration"
)

// LocalSpawner starts the shell through internal/pty — the same package the
// coordinator's own local sessions go through, and deliberately not a second
// one. "How do you start a shell under a PTY on this OS" is already answered
// in this repository, complete with the environment scrubbing, the UTF-8
// locale and the login-shell resolution that answer took to get right; a
// helper-local reimplementation would be a second answer that agrees
// everywhere anybody looks.
//
// # The shell is chosen HERE, and never over the wire
//
// SpawnParams carries no command and no argv: host.Register refuses any op
// whose params carry a free-form []string (D3), and the point of that refusal
// is that a remote caller may not name a program. So the shell is a
// composition-root decision — internal/loginshell by default, an explicit one
// when a test or a future product decision names it — and it travels by
// construction rather than by request.
type LocalSpawner struct {
	log   log.Logger
	shell Shell
	// openPTY is internal/pty's constructor, held as a value so the failure
	// arms of Spawn can be driven without a real shell. Production wires
	// pty.NewLocal in NewLocalSpawner; nothing else may replace it, which is
	// why it is unexported and has no option or setter — a spawner that could
	// be told what to start over an API would be a second answer to the
	// question the doc comment above says only the composition root may ask.
	openPTY func(log.Logger, pty.Config) (localPTY, error)
	// agentHelperPath is the executable a pane's shell should exec to reach
	// this generation's MCP adapter, and it is DAEMON-scoped on purpose: it is
	// a property of this binary rather than of any caller, and there is
	// exactly one such binary per daemon. The pane's tool ENDPOINT is the
	// opposite case and is therefore not here — see
	// SpawnRequest.AgentToolEndpoint.
	//
	// It is a path and never a bare name: the wrapper's own fallback is
	// `${NOCX_AGENT_HELPER_PATH:-nocx-helper}`, and nothing in this product
	// puts a `nocx-helper` on PATH — `make helpers` writes gzipped
	// per-platform artifacts for deployment to a remote host. Unset, that
	// fallback stands and an agent's MCP server fails to start with every
	// other fact about it correct (nocx-o36tr).
	//
	// The path is the DAEMON'S OWN executable, so the pane execs the
	// generation that owns it: nothing else in this process knows a better
	// answer, and a path handed down from the coordinator could name a
	// different generation than the one that forked the shell.
	agentHelperPath string
}

// localPTY is everything Spawn and localProcess need from internal/pty, named
// as an interface so a test can supply a PTY whose Write fails — the one
// failure this function must survive and cannot provoke with a real terminal.
//
// It is deliberately larger than session.Process: Dir and SignalProcessGroup
// are what localProcess re-exports as Cwd and the ProcessGroupSignaller seam,
// and service.go reaches both by TYPE ASSERTION. An interface that omitted
// them would still compile and would silently stop the helper signalling a job
// on the host, so they are stated here where the compiler checks them.
type localPTY interface {
	Process
	Dir() string
	SignalProcessGroup(pgid int, sig syscall.Signal) error
	// InterruptWrite, WaitReadable and RawReadChunk are the session I/O
	// owner's local-PTY read/write seam (nocx-6q1uh.3, internal/pty's
	// master_nonblock_{linux,darwin}.go and RawReadChunk). Stated here
	// for the same reason Dir and SignalProcessGroup already are: localPTY
	// embeds Process, an INTERFACE, so a method the concrete *pty.LocalPty
	// has but this interface does not name is never promoted to
	// localProcess below — a blind type assertion in owner.go would fail
	// silently and fall back to the reader-goroutine path for every local
	// session, never only for the ones that lack the seam.
	InterruptWrite() error
	WaitReadable(ctx context.Context) error
	RawReadChunk(buf []byte) (n int, barrier bool, err error)
}

// Shell pins what a LocalSpawner starts. Its ZERO VALUE means "ask
// internal/loginshell", which is what production passes and what makes the
// login-shell resolution stay in one place.
//
// It is a constructor argument rather than a functional option because a
// variadic option that only tests ever pass is dead code by the one measure
// this repository actually gates on — and because "which shell" is not
// optional, it is the composition root's central decision. Passing it
// explicitly is what makes the alternative visible at the call site: a caller
// naming a shell here is a caller that decided, and no caller over the WIRE
// can decide it at all (D3).
type Shell struct {
	Path string
	Args []string
}

// NewLocalSpawner builds the spawner. Production passes a zero Shell and this
// daemon's own executable as agentHelperPath — the two facts that ARE the
// daemon's. It deliberately takes no tool endpoint: that is a fact about the
// coordinator that asked for a pane, so it arrives on each SpawnRequest
// (nocx-50w7p.18), where a constructor argument would have frozen it to
// whichever coordinator started this process.
func NewLocalSpawner(logger *slog.Logger, shell Shell, agentHelperPath string) *LocalSpawner {
	return &LocalSpawner{
		log:             log.NewSlogAdapter(logger),
		shell:           shell,
		agentHelperPath: agentHelperPath,
		openPTY: func(l log.Logger, cfg pty.Config) (localPTY, error) {
			// Returned through the named nil rather than as one expression:
			// a (*pty.LocalPty)(nil) handed back as an interface is not nil,
			// and every failure arm below is keyed on the error, not on lp.
			lp, err := pty.NewLocal(l, cfg)
			if err != nil {
				return nil, err
			}
			return lp, nil
		},
	}
}

// Spawn starts one shell under one PTY. The PTY is created with setsid, so the
// shell leads its own process group and the helper owns that group — which is
// what makes signalling a job on the host possible at all (D3).
func (s *LocalSpawner) Spawn(req SpawnRequest) (Process, error) {
	if req.PlainSSH != nil {
		return s.spawnPlainSSH(req)
	}
	shellPath, shellArgs := s.shell.Path, s.shell.Args
	if shellPath == "" {
		shell := loginshell.New().Resolve()
		shellPath = shell.Path
		shellArgs = nil
	}

	cfg := pty.Config{
		Command: shellPath,
		Args:    shellArgs,
		Cwd:     req.Cwd,
		Env:     envSlice(req.Env),
		Cols:    req.Cols,
		Rows:    req.Rows,
		// TIOCSWINSZ's own units — the whole text area — exactly what the
		// wire carried here; the per-cell decode is cellGeometry's, at the
		// runtime, not the pty start's business.
		XPixel: req.XPixel,
		YPixel: req.YPixel,
	}
	var launch shellintegration.LocalLaunch
	var lifecycleParent, lifecycleChild *os.File
	var err error

	// release is the ONE unwind every failure arm below runs, and it is one
	// function rather than four copies because the copies drifted: the
	// bootstrap-write arm closed the parent end of the lifecycle socketpair
	// and returned with the child end still open, leaking a descriptor per
	// occurrence in a daemon that lives as long as the host session
	// (nocx-k6p18.28). Closing over the three variables rather than taking
	// them as parameters is what makes that impossible to repeat: an arm
	// cannot pass the wrong set, and a fifth arm gets the whole unwind by
	// writing one call.
	//
	// It is deliberately NOT launch.Cleanup, which the lines below compose to
	// close lifecycleChild after a SUCCESSFUL exec has duplicated it into the
	// shell. Cleanup closes the in-memory script's reader and leaves its
	// writer goroutine to finish; Abort closes the writer, waits for that
	// goroutine and then the reader. A spawn that failed has no shell to
	// deliver a script to, so Abort is the correct half of that pair, and the
	// socketpair is closed here explicitly the way the surviving arms already
	// closed it.
	release := func() {
		if launch.Abort != nil {
			launch.Abort()
		}
		if lifecycleParent != nil {
			_ = lifecycleParent.Close()
		}
		if lifecycleChild != nil {
			_ = lifecycleChild.Close()
		}
	}

	// THE LAUNCH DECISION, SAID BEFORE IT IS ACTED ON (nocx-n14oo.2).
	//
	// Everything about whether a pane can ever integrate is decided in the
	// next few lines, and none of it was written down. A pane that takes the
	// plain arm gets no capability and no lifecycle, so a caller that asked
	// for one waits out its whole hello budget and learns only that the
	// channel was lost — in another process, ten seconds later, with nothing
	// naming the shell or the tier that made it inevitable.
	//
	// Enhancement requires a session id, no explicit shell arguments, and a
	// native tier for the account shell. Fish additionally verifies its startup
	// layout before any credential descriptor is passed. Other shells remain
	// conventional; none is substituted with Bash.
	launchKind := shellintegration.LocalShellKind(shellPath)
	enhanced := req.SessionID != "" && len(shellArgs) == 0 &&
		(launchKind == shellintegration.ShellBash || launchKind == shellintegration.ShellZsh || launchKind == shellintegration.ShellFish)
	s.log.Info("pane launch decided",
		"session", req.SessionID,
		"shell", shellPath,
		"shell_kind", string(launchKind),
		"enhanced", enhanced,
		"explicit_shell_args", len(shellArgs),
		"tool_endpoint", req.AgentToolEndpoint,
		"lifecycle_requested", req.Lifecycle != nil)

	if enhanced {
		kind := launchKind
		if req.Lifecycle != nil {
			lifecycleParent, lifecycleChild, err = lifecyclechannel.NewSocketPair()
			if err != nil {
				release()
				return nil, err
			}
		}
		opts := shellintegration.LaunchOptions{
			SessionID:    req.SessionID,
			Enhanced:     true,
			NativePrompt: req.Lifecycle == nil,
			// The enabled agents this pane's shell offers wrappers for
			// (nocx-t5e7d), from the request: the daemon has no profile to
			// read, and a list is the fact it needs.
			Agents:       req.Agents,
			EnvOverrides: cfg.Env,
			// The REQUEST's endpoint, and nothing else's: this is the
			// coordinator that opened this pane, which is the only party
			// that knows which endpoint the pane's tools belong to
			// (nocx-50w7p.18). Empty renders no NOCX_TOOL_SOCKET at all,
			// which is the soft degrade for a caller that runs none.
			AgentToolSocketPath: req.AgentToolEndpoint,
			AgentHelperPath:     s.agentHelperPath,
			// The pane's bearer, on the road every bearer takes
			// (launcher.go says why it is not in the env block):
			// nocx-e2bws, and the same value the ssh route carries for a
			// far pane this machine's helper dials.
			AgentToolToken: req.AgentToolToken,
		}
		if req.Lifecycle != nil {
			opts.Lane = req.Lifecycle.Lane
			opts.Domain = req.Lifecycle.Domain
			opts.Epoch = req.Lifecycle.Epoch
			opts.Capability = req.Lifecycle.Capability
			opts.Recovery = req.Lifecycle.Recovery
			opts.LifecycleFD = 4
		}
		launch, err = shellintegration.LocalEnhancedLaunchInMemory(shellPath, kind, opts)
		if err != nil {
			s.log.Error("pane launch: the enhanced tier could not be built",
				"session", req.SessionID, "shell", shellPath, "shell_kind", string(kind), "error", err)
			release()
			return nil, err
		}
		if launch.Refusal != shellintegration.ReasonNone {
			// A conventional Fish fallback must not inherit either end
			// of a transport whose credential it was never given.
			release()
			lifecycleParent, lifecycleChild = nil, nil
		}
		// The argv SHAPE and not its contents: the capability reaches the
		// shell through a descriptor's text (or, for zsh, through a
		// transient ZDOTDIR whose bearer is read from that descriptor),
		// and printing it would put a bearer in a log file.
		s.log.Info("pane launch: the enhanced tier is built",
			"session", req.SessionID, "shell", launch.Command, "argv", len(launch.Args),
			"extra_files", len(launch.ExtraFiles),
			"lifecycle_fd", opts.LifecycleFD, "lane", opts.Lane, "epoch", opts.Epoch, "refusal", launch.Refusal)
		if lifecycleChild != nil {
			launch.ExtraFiles = append(launch.ExtraFiles, lifecycleChild)
			previousCleanup := launch.Cleanup
			launch.Cleanup = func() {
				previousCleanup()
				_ = lifecycleChild.Close()
			}
		}
		if launch.AgentToolTokenFile != nil {
			launch.ExtraFiles = append(launch.ExtraFiles, launch.AgentToolTokenFile)
		}
		cfg.Command = launch.Command
		cfg.Args = launch.Args
		cfg.Env = append(cfg.Env, launch.Env...)
		// THE ACTIVATION MARKER GOES IN THE SPAWN'S ENVIRONMENT, not only
		// in the script the shell reads later (nocx-1ebrs.8). A startup
		// file that asks "am I under a terminal that has taken this shell
		// over" reads it BEFORE any rcfile of ours runs — a Fig-family
		// wrapper re-execs the login shell from ~/.zprofile — and its guard
		// is this variable. Absent here, the guard is false, the wrapper
		// takes the shell, and the integration arrives at a process that is
		// no longer there. `pty`'s scrub keeps it out of every shell this
		// launch did not integrate, so the value always means what it says.
		if launch.Refusal == shellintegration.ReasonNone {
			cfg.Env = append(cfg.Env, shellintegration.SpawnActivationEnv()...)
		}
		cfg.ExtraFiles = launch.ExtraFiles
	}
	lp, err := s.openPTY(s.log, cfg)
	if err != nil {
		s.log.Error("pane launch: the pty could not be opened",
			"session", req.SessionID, "shell", cfg.Command, "error", err)
		release()
		return nil, err
	}
	// NOTHING IS TYPED INTO THE TERMINAL (nocx-1ebrs.8). This used to write a
	// bootstrap LINE into the pty — `. /dev/fd/3` for the zsh tier — which was
	// the one thing a launch shared with the user's own input: it was echoed
	// by the tty's line discipline before the shell had read anything, redrawn
	// by zle when it was finally consumed after the user's startup, and lost
	// outright whenever a startup file read or closed the descriptor it named.
	// Every tier now delivers during the shell's own startup — an rcfile on
	// the descriptor, or a transient ZDOTDIR — so there is no line and no
	// window, and the transcript carries nothing the person did not type.
	if launch.Cleanup != nil {
		launch.Cleanup()
	}
	return &localProcess{
		localPTY: lp, lifecycle: lifecycleParent,
		integrationRefusal: string(launch.Refusal), shellVersion: launch.ShellVersion,
	}, nil
}

// envSlice turns the wire's map into exec's slice, in a STABLE order. The wire
// shape is a map because a map cannot express a positional argument (so no
// caller can smuggle argv through it) and because a duplicate key is
// impossible rather than last-wins; sorting is what keeps the resulting
// environment reproducible rather than depending on Go's map iteration.
func envSlice(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// localProcess is internal/pty's LocalPty plus the two facts the launch record
// needs and the Pty interface does not carry: where the shell actually
// started, and which process group the helper owns for it.
type localProcess struct {
	localPTY
	lifecycle          *os.File
	integrationRefusal string
	shellVersion       string
}

func (p *localProcess) IntegrationLaunchFacts() (refusal, version string) {
	return p.integrationRefusal, p.shellVersion
}

func (p *localProcess) Lifecycle() io.ReadWriteCloser {
	if p.lifecycle == nil {
		return nil
	}
	return p.lifecycle
}

func (p *localProcess) Close() error {
	err := p.localPTY.Close()
	if p.lifecycle != nil {
		closeErr := p.lifecycle.Close()
		if err == nil {
			err = closeErr
		}
	}
	return err
}

// Cwd is the directory the shell was actually started in — the RESOLVED one.
// internal/pty owns that resolution (an empty request becomes the user's home,
// the way Terminal.app and iTerm do), so this asks it rather than repeating
// the rule.
func (p *localProcess) Cwd() string { return p.Dir() }

// ProcessGroup is the group the helper signals. It is pid by construction —
// the PTY is started with setsid, so the shell leads its own group — and the
// syscall is the CROSS-CHECK rather than the authority, which is why a failure
// falls back to the construction instead of failing the spawn. A shell that
// exists must not be refused because a bookkeeping call did not answer.
func (p *localProcess) ProcessGroup() int { return processGroupOf(p.Pid()) }
