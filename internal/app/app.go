package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/agentapproval"
	"github.com/shady2k/nocx/internal/agentcalib"
	"github.com/shady2k/nocx/internal/agentdetect"
	"github.com/shady2k/nocx/internal/agentdriver"
	"github.com/shady2k/nocx/internal/agentrecord"
	"github.com/shady2k/nocx/internal/agentrule"
	"github.com/shady2k/nocx/internal/agenttools"
	"github.com/shady2k/nocx/internal/apicoll"
	"github.com/shady2k/nocx/internal/apifetch"
	"github.com/shady2k/nocx/internal/apisend"
	"github.com/shady2k/nocx/internal/app/clienthost"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/backup"
	"github.com/shady2k/nocx/internal/capability"
	"github.com/shady2k/nocx/internal/commandnames"
	"github.com/shady2k/nocx/internal/completion"
	"github.com/shady2k/nocx/internal/connection"
	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/contentkey"
	"github.com/shady2k/nocx/internal/credential"
	"github.com/shady2k/nocx/internal/diagnostics"
	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/filesystem"
	"github.com/shady2k/nocx/internal/filesystem/helperfs"
	"github.com/shady2k/nocx/internal/filesystem/local"
	gitlocal "github.com/shady2k/nocx/internal/git/local"
	"github.com/shady2k/nocx/internal/git/registry"
	"github.com/shady2k/nocx/internal/harness"
	"github.com/shady2k/nocx/internal/harness/claude"
	"github.com/shady2k/nocx/internal/harness/codex"
	"github.com/shady2k/nocx/internal/harness/omp"
	"github.com/shady2k/nocx/internal/harness/pi"
	"github.com/shady2k/nocx/internal/helper/consent"
	"github.com/shady2k/nocx/internal/helper/deploy"
	helperartifacts "github.com/shady2k/nocx/internal/helper/deploy/artifacts"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclechannel"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/lifecycleremote"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/nativeports"
	"github.com/shady2k/nocx/internal/note"
	"github.com/shady2k/nocx/internal/notify"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/paneobserve"
	"github.com/shady2k/nocx/internal/paneview"
	"github.com/shady2k/nocx/internal/peerpin"
	"github.com/shady2k/nocx/internal/procwatch"
	"github.com/shady2k/nocx/internal/profile"
	"github.com/shady2k/nocx/internal/reveal"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/settings"
	"github.com/shady2k/nocx/internal/shellintegration"
	"github.com/shady2k/nocx/internal/snippet"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/toolendpoint"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/uistate"
	"github.com/shady2k/nocx/internal/update"
	"github.com/shady2k/nocx/internal/vault"
	"github.com/shady2k/nocx/internal/vault/file"
	"github.com/shady2k/nocx/internal/vaultreset"
	"github.com/shady2k/nocx/internal/version"
	"github.com/shady2k/nocx/internal/workers"
	"github.com/shady2k/nocx/internal/workspace"
)

// noteBackupAdapter is the backup's view of the notes store. The store takes
// a context (it is a database); the backup's interfaces do not, because they
// are the shape ADR-0027 settled on. The adapter supplies the background
// context and nothing else — no policy lives here.
type noteBackupAdapter struct {
	store note.Store
}

func (a *noteBackupAdapter) LoadAllNotes() ([]note.Note, error) {
	return a.store.LoadAll(context.Background())
}

func (a *noteBackupAdapter) ReplaceNotes(notes []note.Note) error {
	return a.store.ReplaceAll(context.Background(), notes)
}

type App struct {
	sudoAcceptance bool
	sudoTicketDir  string
	// lifecycleStopping is raised when Shutdown begins (ADR-0077's
	// teardown rule).
	lifecycleStopping   *atomic.Bool
	Logger              log.Logger
	Session             *session.Reg
	Transport           *transport.WSServer
	ToolDispatcher      assistant.ToolDispatcher
	ToolAuthorizer      toolendpoint.Authorizer
	ToolSurfaceObserver toolendpoint.Observer
	agentEnroller       *paneEnroller
	assistantTools      *assistantToolBinding
	assistantAgent      *pi.Connector
	claudeAgent         *claude.Connector
	codexAgent          *codex.Connector
	ompAgent            *omp.Connector
	assistantRoles      profile.RoleRepository
	// workerRestorations are classified once while New owns the persisted
	// restart document, then relaunched from Start after the local helper has
	// been installed and before the transport accepts a client.
	workerRestorations      []workers.Restoration
	workerRestoreEnrolments workerRestoreEnroller
	ShellIntegration        shellintegration.ShellIntegration
	Updater                 update.Updater
	Profiles                profile.ProfileRepository
	Credentials             credential.SecretStore
	// vaultCloser releases the vault's background worker and seals it at
	// shutdown. Held as a minimal interface rather than *vault.Vault so the
	// composition root keeps depending on behaviour instead of a type.
	vaultCloser interface{ Close() }
	vaultState  interface {
		State() vault.State
		SetOnUnsealed(func())
	}
	vaultRetryMu              sync.Mutex
	vaultRetryCtx             context.Context
	vaultRetryCancel          context.CancelFunc
	vaultRetryWake            chan struct{}
	vaultSealedIDs            map[string]struct{}
	vaultRetryQueued          map[string]struct{}
	vaultRetryRunning         bool
	vaultRetryStartupActive   bool
	vaultRetryStartupDeadline time.Time
	// vaultRetryAdopter overrides a.Transport in unit tests driving App's
	// triggered reconciliation without a full WebSocket server.
	vaultRetryAdopter sessionAdopter
	// vaultRetryStageAttemptCtx overrides per-session staging timeout
	// derivation in unit tests so attempt expiry is deterministic.
	vaultRetryStageAttemptCtx func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc)
	toolSurfaceCloser         interface{ Close() }
	// noteCloser closes the notes database on shutdown; nil when the store
	// never opened.
	noteCloser interface{ Close() error }
	// panelSource is the loopback origin the server panel is framed from
	// (ALX-3108). It holds a listener, so it is closed with the window that
	// holds the tabs: no other surface owns it, and a reconnect must not open
	// a second one.
	panelSource *serverpanel.Source
	// contentCloser owns the encrypted store after New opens it.
	contentCloser interface{ Close() error }

	// discoverySched owns the port-discovery cadence (nocx-wzc4.2); closed
	// at shutdown so no timer outlives the process.
	discoverySched *discovery.Scheduler

	// gitFactory owns the background git-environment resolution
	// (nocx-6pz0); stopped at shutdown so no resolution child outlives
	// the process.
	gitFactory *gitlocal.Factory
	// workerCheckouts is the durable record of the checkouts nocx's spawns
	// create and the repository's leftovers answer (nocx-xn63t.1.4). Held
	// here, like gitFactory beside it, so the composition root's ownership
	// is explicit and a wiring test can see what New built.
	workerCheckouts *workerCheckouts
	// workerClose is the seam a coordinator's workers.close reaches
	// (nocx-xn63t.4.6): the participant ends, its tab leaves the window and
	// every connected renderer is told. Held here, like workerCheckouts
	// beside it, so a test drives the closer THIS function wired — the whole
	// point of the bead's acceptance finding of 2026-10-18, where the close
	// path was complete, every unit was green, and the closer the product
	// built announced to nobody because this function left one of its seams
	// out.
	workerClose *workerCloser
	// checkoutSweeper removes the checkouts the record shows nobody has
	// used past the idle period (nocx-xn63t.1.6). Held here, like the
	// service it sweeps through, so the composition root's ownership is
	// explicit: Start runs the first pass and the daily cadence, Shutdown
	// stops the cadence.
	checkoutSweeper *checkoutSweeper
	// stopCheckoutSweep ends the sweep's cadence; nil until Start began it,
	// and safe to call twice.
	stopCheckoutSweep func()

	// helperRegistry owns the live helper channels shared by git and the
	// sessions inventory. Kept here so the composition root's ownership is
	// explicit; the registry itself remains private to app.
	helperRegistry *helperRegistry
	// farHelpers is the per-connection far-helper axis (ADR-727g63tr
	// decision 2): the background decision, the client Git and Files will
	// share, and the redial policy. Held here because Shutdown must close it
	// before the local helper's connection it rides.
	farHelpers *farhelper.Registry
	// helperArtifacts is where the helper binaries come from. It is held
	// rather than reached for because THIS MACHINE is one of the hosts they
	// are installed on (L1): the remote path takes it through the registry,
	// and Start installs the local generation from the same source, so one
	// artifact source answers "which build" for every host including this
	// one.
	helperArtifacts deploy.ArtifactSource
	// localHelper is this machine's own entry in that inventory: the route a
	// local pane is opened through. Held here because Start is what tells it
	// which generation was installed, and Shutdown is what releases its
	// connection — the sessions behind it survive both, which is the epic.
	localHelper *localHelperOpener
	// sessionReconciler and sessionRoutes are reconcileSessions's own two
	// inputs (nocx-73aln), held here rather than closed over at New because
	// the CALL moved to Start. A REMOTE session's re-adoption dials THIS
	// machine's own local helper for its lane's carrier
	// (nocx-50w7p.10 — the coordinator itself opens no ssh exec lane any
	// more), and that carrier answers nothing until installLocalHelper has
	// run: before it, localHelperOpener.installed is empty and every such
	// lane refuses with "this machine's nocx helper is not installed" — the
	// refusal a re-adoption attempt met at New, silently, because New runs
	// before Start installs anything. A carried-over LOCAL session was
	// unaffected (its ask dials the generation the binding names, on a probe
	// connection that may not start one — routeDir's own doc), which is why
	// this went unnoticed until a REMOTE one crossed a restart. Reconciling
	// from Start, after installLocalHelper and still before Transport.Start
	// begins listening, keeps the "the pass finishes before a client can ask"
	// invariant reconcileSessions's own doc names, while giving it a carrier
	// that can actually answer.
	sessionReconciler   content.SessionReconciler
	helperUpdateJournal storage.DocumentStore
	sessionRoutes       hostRouteResolver
	// paneViews is the store every observation, typing decision and worker
	// read goes through (nocx-ygxjv.3): the composition root's object, held
	// here for the same reason the enroller and the registry are.
	paneViews *paneview.Store

	// procs owns the process observation (nocx-cgzc); closed at shutdown so
	// its kernel queue and its goroutine do not outlive the process.
	procs procwatch.Watcher
	// logFilePath is where the backend log file lives — the stable,
	// findable copy of the log the delivery-path decisions are written
	// to (the P0 that had to be diagnosed from a JSON file's mtime). ""
	// means file logging is unavailable and only stderr carries the log.
	logFilePath string
	// logFile is the open append handle, closed at shutdown after the
	// final line. nil when file logging is unavailable.
	logFile *log.File

	// attentionHost is the late-bound implementation behind the notify
	// router's banner route (ADR-0047). The route itself was decided when
	// the table was built; this is only the surface it reaches, and it stays
	// UnavailableHost on every host that never calls SetAttentionHost.
	attentionHost *notify.HostHolder

	// notifyToast is the late-bound implementation behind the notify
	// router's toast route (ADR-0047, plan D2). Same shape as attentionHost
	// and for the same reason: the route was decided when the table was
	// built, and only the surface it reaches arrives later — here, the
	// WebSocket server, which New constructs after the router.
	notifyToast *notify.ToastHolder

	// notifyFeed and notifyIngress are the notification centre: ingress is
	// the pipeline's one entry point (it stamps, records, then submits) and
	// the feed is the bounded in-memory record the bell reads. Held here so
	// the composition root's wiring is assertable — a feature whose write
	// path is reachable only from its own tests is the shape nocx-rtg0
	// shipped.
	notifyFeed    *notify.Feed
	notifyIngress *notify.Ingress

	// notifyWindow is the live read of the debounce-window setting: the very
	// closure the attention policy was given (notify.WithWindowSource), kept
	// here so a test can watch the running pipeline's window follow a
	// settings.set without waiting out a real window. It answers on every
	// call — nothing caches the number, so nothing has to be invalidated
	// when it moves.
	notifyWindow notify.WindowSource

	// UploadSources is the mint for upload SOURCE tickets (design R2): a
	// file that lives on THIS machine is named to the renderer by an opaque
	// backend-minted id, never by a path. Exported for the two callers that
	// mint: the native picker adapter a client host reaches, and the window
	// drop the discovery socket delivers (nocx-4qlbd) — both of which used
	// to be main.go's, back when the window was the backend. A host with no
	// Wails never mints, and dialog.openFileForUpload then reports itself
	// unavailable.
	UploadSources *transport.SourceTicketStore

	// UIState owns what the app must remember without being asked
	// (ADR-0048) — window geometry and the shell's layout. Exported because
	// main.go is the only place a Wails context exists, and the window half
	// of this document can only be sampled and applied there.
	UIState *uistate.Store

	// slogger is the same logger Logger wraps, kept so an adapter built
	// outside this package (the client-host attention surface) writes to the
	// log file rather than to slog.Default(), which nothing here installs.
	slogger *slog.Logger
}

// Slog returns the backend's structured logger, for adapters built outside
// this package that take a *slog.Logger directly — the client-host attention
// surface is the one that does. Prefer the Logger interface everywhere else.
func (a *App) Slog() *slog.Logger { return a.slogger }

// contentCompactionFloor is the hysteresis fraction of the disk ceiling at
// which an in-progress compaction stops (design §5.4 names hysteresis as
// part of the ceiling). A mechanism parameter, not a user knob.
const contentCompactionFloor = 0.8

// logLevelEnvVar turns the backend's log level up without a rebuild. Read
// from the environment rather than from settings because the sessions worth
// debugging are the ones failing during startup, before any store is open.
// The name and its parsing live in internal/log, because the window process
// reads the same variable and one variable must have one answer.
const logLevelEnvVar = log.LevelEnvVar

// budgetFromSettings builds the store's two-number budget from the History
// settings (nocx-rtg0.11): the user's retention size and disk ceiling, in
// MiB, become the logical and physical byte budgets. A zero or inverted
// budget is refused, so an unavailable or invalid configuration keeps the
// store closed rather than shipping an unbounded database.
func budgetFromSettings(reg *settings.Registry) (content.Budget, error) {
	retentionMiB, err := reg.GetNumber(settings.HistoryRetentionMiB)
	if err != nil {
		return content.Budget{}, fmt.Errorf("history retention size: %w", err)
	}
	ceilingMiB, err := reg.GetNumber(settings.HistoryDiskCeilingMiB)
	if err != nil {
		return content.Budget{}, fmt.Errorf("history disk ceiling: %w", err)
	}
	b := content.Budget{
		RetentionBytes:   int64(retentionMiB) << 20,
		DiskCeilingBytes: int64(ceilingMiB) << 20,
		CompactionFloor:  contentCompactionFloor,
	}
	if err := b.Validate(); err != nil {
		return content.Budget{}, err
	}
	return b, nil
}

// policyFromSettings builds the live History policy from the settings. The
// composition root updates the same *content.Policy from the settings
// change notifier, so a toggle applies without a restart.
func policyFromSettings(reg *settings.Registry) *content.Policy {
	p := content.NewPolicy()
	if v, err := reg.GetBool(settings.HistoryEnabled); err == nil {
		p.SetEnabled(v)
	}
	if v, err := reg.GetNumber(settings.HistoryRetentionDays); err == nil {
		p.SetRetentionDays(int(v))
	}
	if v, err := reg.GetBool(settings.HistoryOutputEnabled); err == nil {
		p.SetOutputEnabled(v)
	}
	if v, err := reg.GetNumber(settings.HistoryOutputCapKB); err == nil {
		p.SetOutputCapBytes(int(v) << 10)
	}
	return p
}

// clearWindowOnCleanStart is the whole of "reopen tabs and panes on startup"
// being OFF (settings.RestoreOnStartup, nocx-l21ib.4): everything the last
// session left in the window is marked closed, once, before the transport can
// serve a single layout.read.
//
// IT IS THE BACKEND'S ACT AND NOT THE RENDERER'S, though the renderer is what
// decides not to draw the rows, and the choice is deliberate. A renderer
// sweeping through the existing write path would issue one close per leftover
// tab: N transactions where the act is one, so a backend that died halfway
// would leave half a session open and reopen exactly it on the next launch
// with restore back on — the defect this exists to end, one launch later. It
// would also mint a replacement tab on the last close (that is what a close
// does when the application is left with none) and then have to reconcile a
// row nobody asked for. Here the same act is one transaction, and it lands
// where the store's other startup reconciliations already live: closeOpenEntries
// and dropDeadSessions run on the same argument — a backend start IS an
// application start (D5), and this Open is the new one.
//
// The POLICY stays in the composition root and the MECHANISM in the store,
// which is why the setting is read here rather than in content.Config: the
// store has no business knowing what a person ticked in Settings.
//
// A failure is a WARN and nothing more. The window still opens, on the
// leftovers the sweep did not reach — worse than a clean start and much
// better than a backend that refuses to start over a preference.
func clearWindowOnCleanStart(ctx context.Context, reg *settings.Registry, db content.ContentDB, logger *slog.Logger) {
	restore, err := reg.GetBool(settings.RestoreOnStartup)
	if err != nil {
		logger.Warn("restore-on-startup setting unreadable; opening on what was left", "error", err)
		return
	}
	if restore {
		return
	}
	if err := db.Layout().ClearWindow(ctx); err != nil {
		logger.Warn("clean start could not close the last session's tabs; they may reopen later", "error", err)
	}
}

// SetDialogService attaches the native dialog capability (dialog.openFile and
// dialog.openDirectory — one service, because one native dialog is open at a
// time). It is wired by New, after the transport was built and before Start,
// so no renderer request can observe the unset state.
//
// THE CALLER MOVED AND THE CONTRACT DID NOT. It used to be main.go's
// WailsApp.startup, because the Wails context the picker needed existed only
// there and main.go was this process. main.go is another process now (design
// D3), so the implementation New wires is the client-backed one — it asks an
// attached client for the picker — and the seam is still what a host without
// one leaves unset: dialog.* then answers -32601, which is the dev-web
// harness and the headless suites.
func (a *App) SetDialogService(ds transport.DialogService) {
	a.Transport.SetDialogService(ds)
}

// SetUrlOpener attaches the native URL-open capability (shell.openUrl RPCs).
// Like SetDialogService it is wired by New, after the transport was built and
// before Start, so no renderer request can observe the unset state, and for
// the same reason it is now a client-backed implementation rather than a
// Wails-backed one.
func (a *App) SetUrlOpener(opener transport.UrlOpener) {
	a.Transport.SetUrlOpener(opener)
}

// SetAttentionHost binds the desktop attention surface behind the notify
// router's banner route (ADR-0047). Like SetDialogService it is wired by New,
// after the router was built and before Start, so no raise can observe the
// unset state, and it binds the client-backed surface: the coordinator has no
// desktop of its own to raise a banner on.
//
// It binds an implementation, never a destination. The route was decided when
// the routing table was built and is not reachable from here; a host that
// never calls this keeps UnavailableHost, and its raises are visible failed
// deliveries rather than silent drops.
func (a *App) SetAttentionHost(host notify.AttentionHost) {
	a.attentionHost.Set(host)
}

// FocusSession asks the renderer to bring the pane holding sessionID to the
// front (nocx-jiwq.1, plan D1). It is the composition root's half of a banner
// click: the desktop shell raises the window, and the tab is the part only the
// renderer can do.
//
// It carries a SESSION and nothing else. The renderer owns session -> tab
// (PaneManager.findBySession) and the backend cannot do it at all — a tab id
// here would be a second addressing identity no part of the backend can own
// (nocx-wyp3p). Nothing is returned because there is nothing a caller could do
// with a failure: with no renderer attached the push is dropped, and stalling
// the click callback to report that would be worse than dropping it.
func (a *App) FocusSession(sessionID string) {
	a.Transport.FocusSession(sessionID)
}

type Option func(*optionSet)

type optionSet struct {
	sudoAcceptance bool
	// logFilePath overrides where the backend log file lives. Test-only:
	// without it New() resolves the profile's data directory, and a test
	// must not write into the developer's real profile (nocx-ti8w).
	logFilePath *string
	// keystore is what the caller has decided about the OS keystore; see
	// keystoreStance.
	keystore keystoreStance
	// keystoreReason is why a test asked for the real store back. Required
	// with keystoreReal, and logged, so a keychain prompt during a run can
	// be traced to the test that asked for it.
	keystoreReason string
	// noLocalHelper suppresses the local helper install at Start. Test-only,
	// and for the same reason WithLogFilePath is: the install writes four
	// megabytes into ~/.nocx/helper, and storagetest.Isolate does not move
	// HOME, so a test that has not asked for it would be installing into the
	// developer's real home once per Start.
	noLocalHelper bool
	// helperArtifacts is where Start installs the local generation from when
	// a caller names it. Test-only: a test that opts the install back IN
	// supplies bytes of its own, so it never depends on `make helpers` having
	// run and never writes four megabytes to prove a two-line wiring. nil
	// means the embedded artifacts, which is production.
	helperArtifacts deploy.ArtifactSource
}

// WithRealSystemKeystore reaches the real OS keystore, and says why.
//
// The exception rather than the rule, in both the places that may use it. In
// a TEST it writes into the login keychain of whoever is running the suite —
// on macOS a modal dialog per backend start (nocx-o4hg). In a LAUNCHER it is
// the desktop declaration D10 describes: a composition root that knows it is
// starting a backend inside a login session says so here, and the build
// property (keystore.go) is what answers for everything that does not.
//
// It no longer describes what saying nothing means: an undeclared stance off
// `go test` takes buildKeystoreStance, which by default is "out of play",
// because a coordinator that lives for days on a headless host must not
// discover its keystore by writing to one.
//
// The reason is required and is logged at startup, so a keychain prompt seen
// during a run leads back to whatever asked for it.
func WithRealSystemKeystore(reason string) Option {
	return func(o *optionSet) {
		o.keystore = keystoreReal
		o.keystoreReason = reason
	}
}

// WithLogFilePath pins the backend log file path instead of the app-dir
// default. Test-only: an empty path disables file logging (stderr only);
// any other path must be under a disposable directory the test owns.
func WithLogFilePath(path string) Option {
	return func(o *optionSet) { o.logFilePath = &path }
}

// notifyDebounceWindow is how long one session and kind is held quiet AFTER a
// notification has gone out. The debounce is leading-edge (notify.Policy):
// the first event is delivered at once, and the window suppresses what follows
// it, closing with one summary naming how many were held. So this number is
// not a delay on anything — it is how much of a burst collapses into that one
// summary. Eight seconds is termic's number for the same job (design §6.2),
// long enough to absorb a build's chatter.
//
// It is no longer what the pipeline runs on — it is the DEFAULT of the
// setting below, and the floor the policy falls back to if that setting is
// ever unreadable. The two roles are the same number on purpose: a person who
// never opens Settings gets exactly the behaviour this constant described
// before it had a control beside it.
const notifyDebounceWindow = 8 * time.Second

// workerRetryPause is how long the wake waits before typing the same line at a
// coordinator again, and workerWakeAttempts is how many lines one unread batch
// gets before the person is told (design §5.4).
//
// Both are placeholders with the ends of their interval named, and deliberately
// not measured values: §10.8 says a number wrong in either direction breaks the
// pair — too short and a thinking coordinator is retyped over, too long and the
// person learns late — and that it probably differs by how much the coordinator
// is doing, which needs the fan-out nocx-dkawo.4 brings to measure at all. Two
// minutes is longer than an agent turn and three lines is more than a
// coordinator needs to notice one, so the whole budget is spent inside the
// interval in which a person still remembers starting the effort.
const (
	workerRetryPause   = 2 * time.Minute
	workerWakeAttempts = 3
)

// workerParticipantBound is how many non-terminal participants one worker may
// hold, and workerEnrolmentDeadline is how long a registration waits for the
// launcher's enrolment before it is terminalized.
//
// Both are named here for the reason the wake's numbers are: they are the
// product's numbers, and internal/worker names the interval rather than
// choosing its length. The bound is deliberately small for one-worker workerStore
// (D15) and is one of the nine open in §10.9; the enrolment deadline has to
// cover a shell drawing its first prompt and an agent binary starting, and
// nothing longer, because every second past that is a registration holding a
// record open for a launcher that is never going to arrive.
const (
	workerParticipantBound  = 8
	workerEnrolmentDeadline = 30 * time.Second
)

// The bounds of that setting, as durations, because a duration is what the
// thing IS — the seconds the registry stores are derived from these and never
// spelled a second time.
//
// A second is the floor because below it the debounce stops being one: the
// window exists so a loop cannot produce a notification per iteration, and at
// a tenth of a second it very nearly can. Five minutes is the ceiling because
// past it the leading edge is all anyone would ever see — a summary five
// minutes after the thing it summarises is about a build the person has
// already gone to look at. Neither bound is a safety limit; both are the
// range in which the control still does the job it is named for.
const (
	notifyDebounceWindowMin = 1 * time.Second
	notifyDebounceWindowMax = 5 * time.Minute
)

// notifyDebounceWindowSetting is that window, as the bounded number a person
// can move. It is declared at package init beside the routing matrix and in
// the same section, because the two are one subject: which notifications
// reach you, and how much of a burst collapses before they do.
//
// The stored unit is SECONDS rather than a Duration, because the registry's
// numbers are float64 and a control that says "8" with "seconds" beside it is
// the only spelling a person has to read. Every conversion back to a Duration
// happens in one place (the window source New builds), so there is no second
// answer to what the number means.
var notifyDebounceWindowSetting = settings.MustRegisterNumber(settings.NumberSpec{
	Key:         "notifications.debounceSeconds",
	Section:     notify.RouteSettingSection,
	Label:       "Collapse repeats for",
	Description: "After a notification goes out, further notifications of the same kind from the same tab are held back for this long and arrive as one summary naming how many there were. The first notification is never delayed — this is how much of a burst collapses behind it, not a wait before it. A change applies to the next burst: one already collapsing keeps the length it started with.",
	DataClass:   settings.PublicConfig,
	Default:     notifyDebounceWindow.Seconds(),
	Min:         notifyWindowBound(notifyDebounceWindowMin),
	Max:         notifyWindowBound(notifyDebounceWindowMax),
	Unit:        "seconds",
})

// notifyWindowBound is a NumberSpec bound expressed as the duration it means.
func notifyWindowBound(d time.Duration) *float64 {
	seconds := d.Seconds()
	return &seconds
}

// The feed's budgets. Rows alone are not a usable unit of account — a single
// occurrence may carry 8 KiB of title and body — so both bind, and eviction is
// always recorded in the dropped row rather than being silent.
//
// The collapse window is deliberately much shorter than any read lifetime. If
// it were not, two separate acts sharing a session, kind and level (two
// deploys an hour apart) would merge into one row simply because nobody had
// cleared the inbox.
const (
	notifyFeedMaxOccurrences   = 200
	notifyFeedMaxRetainedBytes = 1 << 20
	notifyFeedCollapseWindow   = 30 * time.Second
	// The tail a collapsed row retains so the panel can expand it (D2).
	// Twenty: enough that an expansion is worth opening, small enough that
	// a runaway session's row costs a bounded amount — the rest are
	// counted and the expansion says so.
	notifyFeedMaxRunRetained = 20
)

// notifyBannerTarget and notifyToastTarget are the resolved
// Destination.Target of the two local routes: a local sink's target is its own
// name (notify.Destination), the router carries it into every outcome, and a
// failed delivery repeats it to say which channel failed.
//
// The WORD is the catalogue's, not this file's (AD-8). It used to be spelled
// here because the table was written here; now the table is built from the
// catalogue, which also derives the settings key of every cell from the same
// id — so a second spelling in the composition root would be a second answer
// to "what is this channel called". These stay as the names the composition
// root and its tests reach for, bound to the one declaration.
const (
	notifyBannerTarget = notify.ChannelBanner
	notifyToastTarget  = notify.ChannelToast
)

// notifyRouteToggles is the routing matrix as settings: one Bool per offered
// (kind, channel) cell, declared from the catalogue.
//
// It is declared at package init, like every other setting, because that is
// what a settings declaration is — MustRegisterBool appends to a list read
// once and panics on a duplicate key, so declaring the matrix inside New would
// panic the second time a process built an App. What New does with it is READ
// it, which is a different thing and happens per composition root.
//
// Nothing here enumerates a kind or a channel: the loop is over the
// catalogue's offered pairs, so a cell the trust bound forbids has no toggle
// to turn on, and a kind added to the catalogue tomorrow gets its row of
// toggles with no edit in this file (D1, D3).
var notifyRouteToggles = registerNotifyRouteToggles()

func registerNotifyRouteToggles() map[string]*settings.Bool {
	settings.RegisterSectionGroup(notify.RouteSettingSection, "application")
	pairs := notify.DefaultCatalogue().Pairs()
	toggles := make(map[string]*settings.Bool, len(pairs))
	for _, pair := range pairs {
		toggles[pair.SettingKey()] = settings.MustRegisterBool(settings.BoolSpec{
			Key:         pair.SettingKey(),
			Section:     notify.RouteSettingSection,
			Label:       pair.SettingLabel(),
			Description: pair.SettingDescription(),
			DataClass:   settings.PublicConfig,
			Default:     pair.DefaultOn,
		})
	}
	return toggles
}

// The centre visibility settings are intentionally unread by Go: the renderer
// reads them for presentation, while the backend records every event regardless.
// A Go reader would violate that invariant by making recording depend on display.
func init() {
	for _, kind := range notify.DefaultCatalogue().PresentedKinds() {
		key := notify.CentreSettingKey(kind.ID)
		settings.MustRegisterBool(settings.BoolSpec{
			Key:         key,
			Section:     notify.RouteSettingSection,
			Label:       kind.Label + " → Notification centre",
			Description: "The event is recorded either way; this governs whether the panel shows it and whether the bell counts it; turning it back on brings back what the feed still holds.",
			DataClass:   settings.PublicConfig,
			Default:     true,
		})
	}
}

func New(opts ...Option) (*App, error) {
	var o optionSet
	for _, opt := range opts {
		opt(&o)
	}
	// Before anything is built: what is this backend's stance on the OS
	// keystore, and what follows from it? Declared, never discovered
	// (keystore.go, design D10) — the probe that would discover it is a
	// keychain write, and on a host with no keychain that write is a modal
	// nobody can dismiss. A test that has not said is refused here rather
	// than silently writing to the login keychain of whoever is running the
	// suite (nocx-o4hg).
	keystore, stanceErr := decideKeystore(testing.Testing(), &o)
	if stanceErr != nil {
		return nil, stanceErr
	}

	// Resolve the profile paths FIRST: the backend log file lives in the
	// data directory of the profile THIS build owns (appdir.go's dev/release
	// split is decided by the build tag), so the dev stand and the shipped
	// app never write one file and a dev run never touches the shipped
	// profile (nocx-ti8w).
	paths, err := storage.NewAppPaths()
	if err != nil {
		return nil, fmt.Errorf("storage paths: %w", err)
	}

	// THE PROCESS'S DIAGNOSTIC RECORD (nocx-3an1s.1.8). Created before
	// anything that can open a pane, so the first open is already recorded;
	// bounded and in memory only.
	diag := diagnostics.NewRecorder()

	logFilePath := filepath.Join(paths.DataDir(), "nocx.log")
	if o.logFilePath != nil {
		logFilePath = *o.logFilePath // test override; empty disables file logging
	}
	var logFile *log.File
	// The level is a knob, not a constant. It was slog.LevelInfo in both
	// handlers below, so every Debug line in this codebase was unreachable
	// without editing a source file and rebuilding — which is why debugging a
	// live session meant adding console.log to the renderer and a temporary
	// Warn to the backend, and why the cause of a whole class of e2e failures
	// stayed "unknown" across three triage rounds (nocx-cbtc, nocx-xplc).
	//
	// An env var rather than a setting: the thing you need to turn DOWN is a
	// dev build that is saying everything, and the thing you need to turn up
	// is the startup of a session that is already going wrong — and a setting
	// is read from a store this runs before. Unrecognised values fall back to
	// the build's default rather than failing: a mistyped level must never
	// stop the app starting, and the fallback says so in the log.
	// The DEFAULT is the build's, not this line's: a dev build says everything
	// and a shipped one says what a person's own disk should carry
	// (internal/log's build split, nocx-4l2a5.2). The variable below still
	// wins over both.
	// The rules themselves live in internal/log (ConfiguredLevel,
	// HandlerOptions, OpenFile): the window process logs too, and two copies of
	// "which level, which flags" is the pair that drifts (nocx-vh2hr.1.12).
	logLevel, badLevel := log.ConfiguredLevel(os.Getenv(logLevelEnvVar))
	handlerOpts := log.HandlerOptions(logLevel)
	slogger := slog.New(slog.NewTextHandler(os.Stderr, handlerOpts))
	if logFilePath != "" {
		if f, openErr := log.OpenFile(logFilePath); openErr != nil {
			slogger.Warn("backend log file unavailable; logging to stderr only",
				"path", logFilePath, "error", openErr)
			logFilePath = ""
		} else {
			// Keep stderr AND the file: the log must survive wherever the
			// launcher redirected stderr (the P0 that landed in a temp dir
			// nobody would look in), and still be visible on the console.
			logFile = f
			slogger = slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, f), handlerOpts))
		}
	}
	logger := log.NewSlogAdapter(slogger)
	// The log names itself, first: a running session can say where the
	// file is by reading its own first line.
	if logFilePath != "" {
		logger.Info("backend log file", "path", logFilePath)
	}
	// Said after the logger exists, so it lands in the file too — and said at
	// all, because a level that silently did not apply is worse than no knob.
	if badLevel != "" {
		logger.Warn("unrecognised log level; using the build's default",
			"default", logLevel.String(),
			"var", logLevelEnvVar, "value", badLevel, "known", "debug, info, warn, error")
	}
	if logLevel == slog.LevelDebug {
		logger.Info("log level", "level", "debug", "var", logLevelEnvVar)
	}

	// The logrus containment (design §4.1): logrus arrives compiled-in
	// through eino's dependency graph (compose → schema → gonja/exec), and
	// nothing from it reaches stderr around our one slog-backed interface.
	// The redirect is process-global and idempotent — see
	// logrus_containment.go, and the receipt test that pins it.
	installLogrusContainment(logger)

	// THE AGENT RECORD (nocx-t5e7d): the one description of an agent nocx runs
	// — its command, its arguments, its environment and the three resume
	// shapes — embedded in this binary and NEVER written out, beside whatever
	// documents a person has written under this profile's own `agents`
	// directory.
	//
	// It is built HERE, ahead of the shell integration, because the integration
	// is its first reader: the wrappers a host is published are generated from
	// this store's enabled names, so the set a shell offers and the set the
	// record describes have one owner. The startup restore below is its second
	// reader, and it asks a different question of the same store.
	agentRecords, agentRecordsErr := agentrecord.New(paths.ConfigDir())
	if agentRecordsErr != nil {
		return nil, fmt.Errorf("agent records: %w", agentRecordsErr)
	}

	// The agent wrappers a published bundle carries are the ENABLED agents of
	// the record as it stands at the moment of the publish, read through this
	// closure rather than captured once: a record a person edits reaches the
	// next host this process connects to, not the next start of the app.
	shint := shellintegration.New(logger, shellintegration.WithAgentNames(agentRecords.EnabledNames))
	remoteInstaller := &remoteInstallerAdapter{inner: shint}
	// The child-domain registries (nocx-u7uh.11): the grant builder needs
	// to know each lifecycle transport's kind (fd vs forwarded port) and
	// each lane's owning session before it can compose a child bootstrap.
	// They are fed by the two adapter factories below and by the same
	// registerLane closure that binds lanes to the transport's session
	// registry.
	childTransports := newTransportRegistry()
	childSessions := newSessionRegistry()
	// Lane -> the pane's own completion downlink (environment_entry.go,
	// nocx-2v80t.3.21): filled in as panes spawn, consulted by the
	// environment-entry emitter below for a lane whose child domain just
	// took it.
	envEntryRegistry := newEnvironmentEntryRegistry()
	// One process observer for the whole backend, built here and injected:
	// "is the shell we started still the process running there" is one
	// question with one owner (nocx-cgzc), the platform half is per-OS, and
	// a per-session observer would mean a kernel queue and a goroutine per
	// tab.
	procs := procwatch.New(logger)
	// THIS MACHINE'S PANES ARE THE HELPER'S (L1, ADR-0057). The opener is
	// built here and its generation arrives at Start, which is where the
	// install happens; everything else it needs is bound below as the seams
	// it reaches come into existence.
	// THE BOOK OF SPAWN-MINTED BEARERS lives on the opener because that is the
	// party that launches a pane and learns its session id (nocx-50w7p.16), and
	// it is built HERE so that the approval service below can be wired to the
	// same one: two books would bind bearers nobody presented.
	// SHARED WITH THE REVERSE HANDLERS BELOW (nocx-y6fh7 items 5, 6): the
	// coordinator's own verifyHostKey answer is what this opener reads back
	// after a spawn to give a helper-hosted session a fingerprint its wire
	// does not carry. Built here, once, so both sides hold the SAME map
	// rather than two that could drift.
	hostKeys := newHostKeyObserver()
	// A pane on THIS machine gets the record's own set too (nocx-t5e7d): the
	// opener hands it to the daemon in the spawn request, because the daemon is
	// a separate process built without the release tag and must not resolve a
	// profile itself. A closure rather than a list, so an edit reaches the next
	// pane; and wired from the SAME store the published bundle reads, so the
	// set a shell offers and the set the record describes have one owner.
	// THE DIALS IN FLIGHT, for the one question a signature may raise
	// (ADR-zb1e12cx). It is the same record the reverse handlers consult, so
	// "the coordinator started this attempt" and "a person may be asked" are
	// one fact rather than two that have to be kept in step.
	sshAttempts := &attemptRegistry{}
	localOpener := &localHelperOpener{
		log: slogger, procs: procs, spawnTokens: &spawnTokens{}, hostKeys: hostKeys,
		agentNames: agentRecords.EnabledNames, attempts: sshAttempts,
	}
	// THE REGISTRY HAS NO LOCAL PTY FACTORY, and that is the point of
	// nocx-ie23r.3 rather than an omission. There is exactly one constructor
	// of a local PTY in this repository and it lives in the daemon
	// (internal/helper/session), so nothing in this process forks a shell any
	// more; a local open reaches the helper, and if it cannot, it refuses.
	// Reg.Open says so by name when something asks it for a local session
	// anyway, in the same words it has always used for a missing ssh factory.
	sess := session.New(logger, nil)

	// SSH config resolver: shared by both the SSH client and the profile
	// resolver so the authorization comparison matches canonical hostnames.
	// AD-4: nocx asks OpenSSH via ssh -G; the injected resolver is the sole
	// path through which ~/.ssh/config is read.
	home, _ := os.UserHomeDir()
	// THE ROUTE'S DIRECTORY IS KNOWN NOW AND THE INSTALL IS NOT, which is why
	// they are two setters rather than one (nocx-ie23r.5). Reconciliation runs
	// at New — before Start has installed anything — and a carried-over local
	// session is judged by asking this machine's daemon the question a binding
	// names the generation for, on a probe connection that reaches an endpoint
	// it may not start. That needs the directory and nothing else.
	localOpener.routeDir(home)
	sshConfigPath := filepath.Join(home, ".ssh", "config")
	sshCfgResolver := ssh.NewSSHConfigResolver(logger, sshConfigPath, "")

	// The typed-`ssh` delivery (ADR-0049, design §4.3): the one owner of
	// "does nocx interpose on a line the user typed, and on which socket".
	// Assembled here because every part of it is a product decision — which
	// oracle answers for the user's configuration, where our control sockets
	// live, how a multiplex master is proven, and who publishes over it —
	// and the composition root is where product decisions belong.
	typedSSH := &typedRunner{
		log:      logger,
		wrapper:  ssh.NewTypedWrapper(logger, sshCfgResolver, ssh.DefaultControlRoot()),
		dial:     DialTypedMux,
		publish:  remoteInstaller,
		sessions: sessionWindows{reg: sess},
		probes:   defaultMasterProbes,
	}

	// This is the SSH resolver and trust client, not a connection: it holds no
	// gossh.Client, opens no channel and dials nothing, because
	// cmd/nocx-server is built without nocx_local_ssh and that is the build in
	// which the dial half does not exist (internal/ssh/ssh_real.go). What it
	// does is what the coordinator owes: resolve a destination through
	// ~/.ssh/config, bind and authorize the credential, decide a host key from
	// this process's known_hosts, and answer the two seams a caller with no
	// connection asks (CheckHostKey, SignWithStoredKey).
	//
	// THE SESSION REGISTRY HAS NO DIAL AND NO WAY TO BE GIVEN ONE. It used to
	// be handed an ssh factory here, over this same client, and that wiring
	// was the last thing in this process that could dial a far host. The
	// factory, the registry's remote arm and the dial they reached were all
	// deleted (nocx-50w7p.5, nocx-oalo1.3.2), so an ssh open at the registry
	// is a refusal that names this machine's helper — and there is no field a
	// future wiring could fill to change that.
	sshClient, err := ssh.NewReal(logger, ssh.WithConfigResolver(sshCfgResolver))
	if err != nil {
		return nil, fmt.Errorf("ssh client: %w", err)
	}
	// The tunnel transport (nocx-50w7p.8): every forward, every remote
	// listener and every routed API request rides a channel on THIS MACHINE'S
	// HELPER. The ssh client above is still what RESOLVES and AUTHORIZES a
	// destination — that is the coordinator's job and stays here — but it no
	// longer dials for these tenants. It is built here, beside the client it
	// resolves through, because the three wiring sites below are spread across
	// this function and one value feeds all of them.
	tunnelChans := helperTunnelConnector(localOpener, sshClient, slogger)

	// Vault (ADR-0011 as amended): owns provider routing, key material and
	// the seal lifecycle. Two providers are compiled on every platform:
	// system (OS keychain) and file (encrypted document).
	docStore := storage.NewDocumentStore(paths.ConfigDir())
	agentApprovals := agentapproval.NewStore(logger, docStore, "agent-approvals.json")
	profileStore := profile.NewJSONStoreWithDocStore(docStore, "profiles.json")
	// THE DURABLE RESTART RECORD (ADR-0079, nocx-xn63t.5.1): one atomic JSON
	// document beside the rest of this profile's state, holding the minimal
	// link from a worker pane to the agent, launch directory and resume
	// identity a restart needs. It is a separate store from the live worker
	// record on purpose — that one is MemoryStore and D5 said so — and it is
	// read at exactly one moment, the startup restore below.
	workerRestarts := workers.NewFileRestartStore(docStore, "worker-restarts.json")
	// The snippet library is the same document family: one versioned
	// document under the profile directory, sharing the docStore. The id
	// source is injected rather than called inline so tests can force
	// collisions and this composition root is the one place that decides
	// what a rand failure means; the fallback keeps Create returning a
	// non-empty id instead of panicking inside a handler (design §5.1).
	snippetStore := snippet.NewJSONStore(docStore, snippet.DocumentName)
	snippetSvc := snippet.NewService(snippetStore, func() string {
		var raw [16]byte
		if _, rerr := rand.Read(raw[:]); rerr != nil {
			return fmt.Sprintf("snip-%d", time.Now().UnixNano())
		}
		return hex.EncodeToString(raw[:])
	})

	// The API-testing collection (design §6, §7). Both are constructed here
	// and handed to the transport, which is what makes internal/apicoll and
	// internal/apisend reachable from main() at all — before this they were
	// reachable from their own tests and nowhere else (AGENTS.md check 5).
	//
	// The collection service holds no state that outlives the process: the
	// app remembers the LIST of opened folders, never their contents, so
	// handles are minted fresh each run and every read goes to disk. It is
	// given the app paths because a collection created with no place named
	// goes to a default folder under the app directory (§6.1) — the location
	// is derived inside apicoll, so no caller names a path in order to get
	// one, and the build tag decides which app directory that is.
	//
	// The sender is given the ROUTE TABLE, which is what makes an
	// environment's "how to get there" reach the dialer (§6.5, §7.1): a
	// direct environment sends from this machine, and one naming a
	// connection sends through a lease on that profile's pooled SSH
	// connection. A connection that cannot be leased FAILS the send — it is
	// never quietly downgraded to a local dial, which would put a production
	// request on this machine's own interface, around the bastion the
	// environment named.
	//
	// The binding document itself is built further down, once the vault
	// exists: it is the one thing in this feature that holds an identifier
	// for stored credential material (design §8.1), so it cannot be
	// constructed before the store that holds the values.
	apiCollections := apicoll.NewCollections(paths)
	// The route lease rides this machine's helper (nocx-50w7p.8): a send
	// through a connection opens a direct-tcpip channel on the helper, which
	// dials the profile's destination. The lease is still pool-keyed and
	// authorized like a tab — resolution and the credential's authorization
	// against the endpoint happen here (ssh.RealClient.ResolveTarget) before
	// the helper is asked for anything.
	apiRoutes := &apiRouteLeaser{tunnels: tunnelChans}
	// The import's URL entrance gets the SAME route table the sender has,
	// so "through prod-bastion" means one thing in this product: a fetch
	// and a send that name one connection lease the same pooled SSH
	// connection, and a connection that cannot be leased refuses both. A
	// second table here would be a second answer to "how do I get there",
	// agreeing until the day one of them was edited.
	apiRouteTable := apisend.NewRoutes(apiRoutes)
	apiSender := apisend.New(
		apisend.WithLogger(logger),
		apisend.WithRoutes(apiRouteTable),
	)
	apiFetcher := apifetch.New(apiRouteTable, logger)

	// The UI-state document (ADR-0048): the same document family again, and
	// deliberately NOT the settings registry — a drag is not a decision. It
	// never fails to open, because an absent document is an ordinary state
	// and an unreadable one costs the user their window size, not their
	// launch.
	uiStateStore := uistate.New(docStore, slogger)

	// The installed fact (nocx-mlm7 P7, design §5.4): backend-owned,
	// persisted across restarts, keyed by the resolved destination
	// identity, written only from a passport the renderer accepted and
	// invalidated when a connection that expected installed-script
	// produces no passport. The delivery planner reads it to choose the
	// compact installed line; without it every host bootstraps.
	installedFacts := ssh.NewInstalledFactStore(logger, docStore, "installed-facts.json")
	// The helper consent (ADR-0034, ADR-0068; the 2026-08-10 consent
	// design): the per-machine helper-tier answer, keyed by the remote
	// host's public-key fingerprint, and the observed helper installs the
	// footprint surface lists. Both are backend-owned and persisted; the
	// consent decision at connect and at git.open, and the footprint
	// listing, read them, so without these lines the consent path is
	// reachable from its own tests and nowhere else (AGENTS.md check 5).
	helperConsent := consent.NewStore(logger, docStore, "helper-consent.json")
	helperInstalls := consent.NewInstallStore(logger, docStore, "helper-installs.json")
	// The HOST record (ADR-727g63tr decision 1): the integration method each
	// machine keeps, by host-key fingerprint — beside consent and a separate
	// fact from it. The connect-time ask writes it, the open path and git.open
	// read it, and without this line the mode is the profile's again on every
	// run while the tests still prove the store works.
	hostModes := hostmode.NewStore(logger, docStore, "host-modes.json")
	localOpener.modes = hostModes
	// The helper-backed git factory and the registry that owns its live
	// helper channels (remote-helper design D8, D25): one registry serves
	// both the factory's per-session helpers and the uninstall surface's
	// close-before-remove, so a machine's channels are closed by the same
	// bookkeeping that started them.
	// The ssh transport this coordinator uses for each lease (nocx-50w7p.3).
	// overHelper opens channels on THIS MACHINE'S HELPER, which is the owner's
	// invariant made real for one consumer: the install lease no longer dials
	// from this process. The git lane and the platform probe still do, and
	// installLeaseRoutes names that split in one place rather than hiding it.
	overHelper := &sshOverHelper{local: localOpener, resolve: sshClient, log: slogger}
	// The named probes ride the same connection to this machine's helper, and
	// the same resolver: what each consumer asks for is a LEASE on a
	// destination, and the helper is what dials it (nocx-50w7p.9).
	probes := &helperProbes{local: localOpener, resolve: sshClient}
	// The script-mode bundle publish, over the same two halves (nocx-50w7p.15):
	// the home is a named probe on a lease, the bundle rides an sftp channel,
	// and both name the destination the pane's own open named so the helper's
	// pool hands them ONE authenticated connection. It is assigned onto the
	// carrier HERE rather than at its construction, because the helper halves
	// did not exist then — and before either option list below captures the
	// carrier, which is what makes the assignment visible to both.
	remoteInstaller.bundle = &helperBundlePublisher{
		probes: probes, channels: overHelper, publish: shint, log: slogger,
	}
	// ONE value for "who serves which lease", read twice: the git factory takes
	// it and so does the file panel's factory below. Two literals would be two
	// answers to one question, and the second would be the one that drifts.
	sshLeases := installLeaseRoutes{viaLocal: overHelper, probes: probes}
	// THE FAR HELPER'S AXIS (ADR-727g63tr decision 2). One registry for the
	// process, deciding per connection in the background; it publishes nothing
	// yet (stage C carries the axis on pane.connection), and it owns the far
	// helper client Git and Files will share. Its connection source is the
	// local helper's `connections` table, read once per helper client by the
	// opener below, plus the two places a connection is learned about first: a
	// pane's bind (which names the destination before anything dials) and the
	// helper's connection-state events.
	farConns := newFarHelperConnections()
	localOpener.farConnections = farConns
	// THE BACKGROUND ROW (ADR-tyekqwf3): one table, handed to both parties.
	// farhelper publishes the attempt it alone owns; the transport keeps the
	// live rows and replays them to a socket that registers, so a reconnect
	// during an install shows the row again without waiting for progress.
	operationRows := transport.NewOperationRows()
	panelSudoRelay := &remoteSudoRelay{}
	farDial := &farHelperDial{over: overHelper, log: slogger, reverse: panelSudoRelay.handlers()}
	farHelpers := farhelper.New(farhelper.Config{
		Connections: farConns,
		Modes:       hostModes,
		Consents:    helperConsent,
		Probe:       &farHelperProbe{local: localOpener, source: helperartifacts.DefaultSource},
		Install:     &farHelperInstall{local: localOpener, over: overHelper, source: helperartifacts.DefaultSource, installs: helperInstalls},
		Dial:        farDial,
		Spawn:       farDial,
		InstallRows: farHelperInstallRows{rows: operationRows},
		Log:         log.NewSlogAdapter(slogger),
	})
	helperFactory := helperGitFactory(farHelpers, func() *panedriver.Driver { return localOpener.paneConnections() })
	helperReg := newHostedShellRegistry(sshLeases, helperartifacts.DefaultSource, helperConsent, slogger)
	helperReg.far = farHelpers
	helperReg.tools = overHelper
	helperReg.modes = hostModes
	helperReg.registry = sess
	// The axis is a backend fact a surface will draw in stage C; until then it
	// is at least visible in the log, which is the same rule every soft degrade
	// here follows: a state nobody can read is a state nobody can debug.
	farAxisLog := log.WithLogger(context.Background(), log.NewSlogAdapter(slogger))
	farHelpers.Watch(func(connectionID string, status farhelper.Status) {
		log.From(farAxisLog).Debug("far helper axis changed",
			"connection", connectionID,
			"state", status.State,
			"reason", status.Reason,
			"action", status.Action)
	})
	localOpener.registry = sess
	// The one seam the transport asks for every destination. hostedOpeners is
	// a dispatch and nothing else: this machine's opener answers for a local
	// pane, the helper registry for a remote one, and neither learns the
	// other's question (see helper_local.go).
	hosted := &hostedOpeners{local: localOpener, remote: helperReg}
	// ContentDB (ADR-0018, amended 2026-08-01): the one SQLite database for
	// unbounded private content, encrypted at rest by the adiantum VFS
	// (ncruces/go-sqlite3 — no cgo). The real store is constructed below,
	// after the vault exists, via the content key lifecycle (nocx-rtg0.9);
	// the stub is the null implementation per AD-8 and the fallback when
	// the key cannot be read (the terminal starts without durable history
	// and history.query answers source=session, which the overlay labels
	// honestly).
	var contentDB content.ContentDB = content.NewStub(logger)

	// The provider comes from the stance and from nowhere else: building one
	// here would be the second opinion keystore.go exists to make
	// impossible.
	sysProv := keystore.provider
	fileProv := file.New(docStore, "vault-file.json")
	reg, err := vault.NewRegistry(sysProv, fileProv)
	if err != nil {
		return nil, fmt.Errorf("vault registry: %w", err)
	}

	ctx := context.Background()
	// Probe the system provider once at startup and log the outcome. A
	// machine with no Secret Service says so in the log rather than
	// failing mysteriously later. Only a caller that may reach the real
	// store probes: a probe is a real keystore call, so it must not run on
	// a host the caller has declared to have no keystore, and must not run
	// at all from a test that has not asked for it (nocx-o4hg).
	probeStatus := vault.Status{}
	systemReady := false
	if keystore.probe {
		slogger.Info("the OS keystore is in play",
			"stance", keystore.stance.String(),
			"declaredBy", keystore.source,
			"reason", keystore.reason)
		probeStatus = sysProv.Probe(ctx)
		systemReady = probeStatus.Ready
	} else {
		// Nothing is asked. The provider answers "excluded" without touching
		// the keyring, which is what makes "no modal on a headless host" a
		// property of construction rather than of error handling.
		slogger.Info("the OS keystore is out of play; the file provider is the vault's store",
			"stance", keystore.stance.String(),
			"declaredBy", keystore.source)
		probeStatus = sysProv.Status(ctx)
	}
	slogger.Info("vault system-provider availability probe",
		"ready", systemReady, "reason", probeStatus.Reason)

	v, err := vault.New(docStore, reg, slogger, vault.WithImportCommitCheck(profileStore.ConfirmImport))
	if err != nil {
		return nil, fmt.Errorf("vault init: %w", err)
	}
	// One stanced material resolver serves both endpoint connections and the
	// egress gate. Its unsealer is the vault itself; the requester is attached
	// to the vault below once the transport exists.
	credResolver := credential.NewResolver(v, v)

	// THE ANSWERS THIS COORDINATOR GIVES ITS HELPER (nocx-50w7p.2). A helper
	// that dials has to ask for the material it may present, a signature it
	// cannot make, a verdict on a host key it has no file to consult, and —
	// since nocx-50w7p.11 — the answer only a PERSON has. Every one of those
	// answers already lives in this process (the vault, the ssh client's
	// known_hosts, the renderer), and they are bound here, where the vault and
	// the client exist. The prompt seam is filled in below, once the transport
	// that raises the question is built: this root builds the transport late,
	// so the holder is what lets one registry be complete either way.
	helperPrompts := &helperPrompt{log: slogger, attempts: sshAttempts}
	localReverse := helperReverseHandlers(sshClient, credResolver, helperPrompts, hostKeys, slogger)
	panelSudoRelay.registerHandlers(localReverse)
	localOpener.setReverseHandlers(localReverse)
	// The destination half of the same client (nocx-50w7p.5): an ssh pane is
	// hosted by THIS machine's helper, so the opener must resolve the address and
	// the credential's authorization before the daemon is asked to dial — the
	// two decisions that stay in the party reading ~/.ssh/config. It is the same
	// *ssh.RealClient the reverse handlers above sign through, bound at the same
	// point for the same reason: both halves need the vault and the profile
	// store, which exist by now and did not at New.
	localOpener.setSSHTargets(sshClient)

	// API requests resolve only opaque secrow handles through the capability
	// seam. The terminal's ResolveLine remains name-based; this adapter is
	// deliberately restricted to collection-file references.
	apiSecretRefs := capability.NewSecretRefs(v, apiSecretMaterial{credResolver}, profileStore, profileStore)

	settingsRegistry := settings.New(docStore, v)
	// THE PANE'S CONNECTION MAP (design §5.6, §5.3): built once the settings
	// it consults exist, because ssh.reconnect is read per decision — a person
	// who changes it must change what happens to the NEXT dropped pane. The
	// publisher and the action are bound later, when the transport exists, the
	// same late-binding the opener's other transport halves get; until then
	// nothing is attached to hear an observation and nothing reconnects by
	// itself.
	paneConns := panedriver.New(string(sess.InstanceID()), log.NewSlogAdapter(slogger))
	localOpener.reconnectPolicy = func() string {
		value, readErr := settingsRegistry.GetSelect(settings.SSHReconnect)
		if readErr != nil {
			return "never"
		}
		return value
	}
	localOpener.paneConns = paneConns
	// THE AXIS ON EVERY PANE OF THE CONNECTION (ADR-727g63tr decision 2). The
	// far helper registry decides per connection; the driver carries that
	// reading to each pane riding it, in the same observation the transport
	// state travels in. A change reaches every pane, which is what makes two
	// tabs on one host unable to disagree.
	paneConns.SetHelperSource(paneHelperAxis{reg: farHelpers})

	// The content key opens BOTH encrypted stores — the history database
	// and the notes one. One key, one lifecycle, two files: they differ in
	// their UPGRADE rule, not in their secrecy. History rebuilds its file
	// when the schema moves (a log can be re-made by living); notes migrate
	// theirs and never discard, because text somebody wrote cannot
	// (.internal/specs/2026-08-16-notes-design.md §4.2).
	var contentKey []byte
	// The key's own failure text, kept rather than only logged: it is the
	// second line of the notice the History settings raise when durable
	// history is not running (nocx-rtg0.15). A reason without a detail is a
	// dead end for whoever has to act on it.
	var contentKeyErr string
	if key, keyErr := contentkey.LoadOrCreate(ctx, contentkey.Config{
		Registry:    reg,
		KeyID:       vault.ContentKeyID,
		SystemReady: systemReady,
		DBPath:      filepath.Join(paths.DataDir(), "content.db"),
		// The salt lives in the CONFIG directory — never in the data
		// directory beside content.db: a copy of the data directory must
		// carry nothing that opens it (nocx-rtg0.14).
		SaltPath: filepath.Join(paths.ConfigDir(), "contentkey.salt"),
		Logger:   logger,
	}); keyErr != nil {
		slogger.Warn("encrypted local stores unavailable; starting without them", "reason", keyErr)
		contentKeyErr = keyErr.Error()
	} else {
		contentKey = key
	}

	// The notes library. A store that cannot be opened leaves noteSvc nil,
	// the notes.* methods answer -32601, and the panel says the library is
	// unavailable — never an empty list, which would tell somebody their
	// notes are gone (spec §8).
	var noteSvc *note.Service
	// The notes database is closed on the way out, after the transport has
	// stopped: an open file handle outliving the process is how a database
	// gets left in a state its next open has to recover from.
	var noteCloser interface{ Close() error }
	// The backup's view of the same store. nil when notes are unavailable,
	// and the backup then carries no notes section — which restore reads as
	// "this backup says nothing about notes" rather than "you had none".
	var noteBackup backup.NoteStore
	if contentKey != nil {
		if noteStore, noteErr := note.Open(ctx, note.Config{
			Path: filepath.Join(paths.DataDir(), "notes.db"),
			Key:  contentKey,
		}); noteErr != nil {
			slogger.Warn("notes unavailable; starting without them", "reason", noteErr)
		} else {
			noteSvc = note.NewService(noteStore, func() string {
				var raw [16]byte
				if _, rerr := rand.Read(raw[:]); rerr != nil {
					return fmt.Sprintf("note-%d", time.Now().UnixNano())
				}
				return hex.EncodeToString(raw[:])
			}, time.Now)
			noteCloser = noteStore
			noteBackup = &noteBackupAdapter{store: noteStore}
		}
	}

	backupService := backup.NewService(profileStore, settingsRegistry, docStore, snippetStore, noteBackup)
	// Recovery runs BEFORE anything serves, and under its declared budget
	// (ADR-8eej3e66 §5, stage 7): a rollback that cannot finish inside it must
	// stop the start rather than hand a half-applied generation to the first
	// caller. Failing to start is the strongest form of "the store is not
	// available until a restart repairs it".
	if recoverErr := backupService.RecoverWithin(ctx, 0); recoverErr != nil {
		return nil, fmt.Errorf("backup recovery: %w", recoverErr)
	}

	// The ContentDB key, once at startup (nocx-rtg0.9 as amended by
	// nocx-rtg0.14): the OS keystore's derived slot when one exists, else
	// DERIVED at startup from a per-machine salt — the vault and its seal
	// are irrelevant to it, and no passphrase is ever requested for history.
	// The key is held here for the life of the process, so a vault
	// auto-seal can never make history unreadable. The History settings
	// (keep on/off, age, the two-number budget, output) wire into the store
	// the same way: read here, live-updated below. On every failure path
	// the app starts WITHOUT durable history (the stub) and says so: a
	// terminal that refuses to start because its history database could not
	// open a key is worse than one that starts and admits the gap.
	//
	// "Says so" is a product statement, not a log line, and until
	// nocx-rtg0.15 it was only ever the latter: every path below warned and
	// the Settings screen went on offering a keep-history toggle, a
	// retention age and a two-number budget that governed nothing.
	// historyStatus is what makes the sentence true. It is deliberately the
	// SAME surface a runtime write failure will raise through
	// (nocx-rtg0.10) — raise/clear, not one-shot, and not named after
	// startup — so the product has one way to say "durable history is not
	// running, here is why" and never grows a second (ws_history_status.go
	// carries the argument in full).
	historyStatus := transport.NewHistoryStatus()
	historyPolicy := policyFromSettings(settingsRegistry)
	budget, budgetErr := budgetFromSettings(settingsRegistry)
	if budgetErr != nil {
		slogger.Warn("durable command history unavailable; starting without it", "reason", budgetErr)
		historyStatus.Raise(transport.HistoryDegradeInvalidBudget, budgetErr.Error())
	} else if contentKey == nil {
		// The key already said why, once, above.
		slogger.Warn("durable command history unavailable; starting without it", "reason", "no content key")
		historyStatus.Raise(transport.HistoryDegradeNoKey, contentKeyErr)
	} else if db, openErr := content.Open(ctx, content.Config{
		Path:   filepath.Join(paths.DataDir(), "content.db"),
		Key:    contentKey,
		Budget: budget,
		Policy: historyPolicy,
		Logger: logger,
	}); openErr != nil {
		slogger.Warn("durable command history unavailable; starting without it", "reason", openErr)
		historyStatus.Raise(transport.HistoryDegradeOpenFailed, openErr.Error())
	} else {
		contentDB = db
		// The closing event, named. Nothing has raised on this path today —
		// Clear is a no-op on a status that starts available — but the
		// interval is stated at both ends here rather than left to be
		// inferred, and this is the line a retry (or nocx-rtg0.10's queue
		// draining) closes its episode on.
		historyStatus.Clear()
		clearWindowOnCleanStart(ctx, settingsRegistry, db, slogger)
		// Restart reconciliation (nocx-k6p18.5) USED TO RUN HERE, and this
		// comment is what is left of it because the reason it moved is worth
		// keeping. `Open` no longer judges the sessions it inherits — a session
		// can outlive the coordinator that opened it now, so deleting its row,
		// its recording and its open block at startup would destroy work that
		// is still going on — and the verdicts landed at this line instead.
		//
		// The pass now runs where the resolver and the transport exist, further
		// down (nocx-k6p18.30). It was correct here while a verdict needed only
		// the store and whatever helpers this process already held; on a cold
		// start it held none, so every carried-over session was
		// `unknown/noInventory` and the store's age bound did all the work.
		// Taking a session BACK needs the connection resolver and the
		// transport's replay ring, and neither exists at this line: the
		// resolver needs the transport (it asks for a connection password) and
		// the transport needs the session store. That is the same ordering
		// argument this file already makes about `Open` — judge nothing until
		// the thing that can ask has been built.
	}

	// Live History policy: a Settings toggle applies without a restart. The
	// transport's own notifier broadcasts settings.changed to the renderer;
	// this second listener keeps the store's policy in sync.
	settingsRegistry.AddNotifier(func(_ int, keys []string) {
		for _, k := range keys {
			switch k {
			case settings.HistoryEnabled.Key(), settings.HistoryRetentionDays.Key(),
				settings.HistoryOutputEnabled.Key(), settings.HistoryOutputCapKB.Key():
				if v, getErr := settingsRegistry.GetBool(settings.HistoryEnabled); getErr == nil {
					historyPolicy.SetEnabled(v)
				}
				if v, getErr := settingsRegistry.GetNumber(settings.HistoryRetentionDays); getErr == nil {
					historyPolicy.SetRetentionDays(int(v))
				}
				if v, getErr := settingsRegistry.GetBool(settings.HistoryOutputEnabled); getErr == nil {
					historyPolicy.SetOutputEnabled(v)
				}
				if v, getErr := settingsRegistry.GetNumber(settings.HistoryOutputCapKB); getErr == nil {
					historyPolicy.SetOutputCapBytes(int(v) << 10)
				}
				// AFTER the policy, and in this order deliberately: what
				// history.status says about a detached session's output is
				// read live off the policy, so announcing first would carry
				// the value the person just replaced. Two of these switches
				// decide whether a session with no window keeps running at
				// all, and a person flipping one is owed the consequence on
				// the screen in front of them rather than in a log
				// (ws_history_status.go, Restate).
				historyStatus.Restate()
			}
		}
	})
	// Profile usage tracker for the sessions.status RPC (nocx-uxs5.4).
	usageStore := session.NewDocumentUsageStore(docStore)
	sess = sess.WithProfileUsageTracker(usageStore)
	// Remote port samples use the same helper registry as Git and Files.
	discoverySched := discovery.NewScheduler(farHelpers, logger, func(l log.Logger) discovery.LocalProvider {
		return nativeports.NewProvider(l)
	})
	// The remote shell launcher, built here so its bootstrap-outcome sink
	// can be wired once the server exists (below, beside the other
	// integration-axis seams). Without that sink the whole closed outcome
	// set — the far host having no hasher, a digest that did not match, no
	// generation installed — reaches the user as "cannot say why".
	remoteLauncher := &remoteLauncherAdapter{inner: shellintegration.NewRemoteLauncher(), logger: logger}

	// Probe result store: operational evidence for connections.test.
	// Process-lifetime only (not persisted across restarts).
	probeResultStore := transport.NewProbeResultStore()
	// Profile service: single validated write path for profiles and groups.
	// Used by the import handlers and version transitions.
	profileSvc := profile.NewProfileService(profileStore)

	// Git factory (spec §5.1): probe capability, resolve the environment,
	// run rev-parse — the local implementation, and the only route that
	// makes internal/git reachable from main() at all. Retained on the App
	// so shutdown can stop the background environment resolution
	// (nocx-6pz0).
	gitFactory := gitlocal.NewFactory()

	// THE DURABLE RECORD OF NOCX-MADE CHECKOUTS (nocx-xn63t.1.4): the join
	// of the git seam's list, the record's annotations and the session walk,
	// answering what this repository has standing that no live worker holds.
	// Built here because every input it holds exists by this line except one
	// — the worker record below, which is attached to it the moment it
	// exists, before anything can ask a question.
	//
	// rows is wired ONLY for a store that actually opened. A store that
	// failed to open is the stub, and a stub must never stand in for a
	// reading record: it answers no rows and no error, so the survey would
	// read as complete with nothing in it — exactly the "marked incomplete,
	// not only in a log" failure the answer owes its reader. Nil rows is
	// what makes the survey say incomplete instead.
	var checkoutRows content.WorkerCheckoutRepository
	// THE SWEEP'S OWN STATUS (nocx-xn63t.1.6): the stub store is the one
	// state in which the sweep can never run — no record, nothing judged,
	// nothing removed — and a Settings screen that went on offering the
	// period would be the silent degrade AGENTS.md condemns. Raised HERE,
	// before the transport starts, the way the history status raises beside
	// it; there is no clear, because a store never un-opens.
	sweepStatus := transport.NewCheckoutSweepStatus()
	if _, stubbed := contentDB.(*content.Stub); !stubbed {
		checkoutRows = contentDB.WorkerCheckouts()
	} else {
		sweepStatus.RaiseUnavailable(transport.CheckoutSweepDegradeNoRecord,
			"the content store is unavailable, so the checkout record cannot be read")
	}
	checkouts := &workerCheckouts{
		repos:        gitFactory,
		worktreeRoot: filepath.Join(paths.DataDir(), "worktrees"),
		rows:         checkoutRows,
		sessions:     sess,
		layout:       contentDB.Layout(),
		// A record write failing at runtime raises the SAME surface the
		// stub raise above arms: the degrade is no longer only a
		// composition-time fact (nocx-xn63t.1 review, blocker 4).
		sweepStatus: sweepStatus,
	}

	// The ONE global agent policy (ADR-0020 §7 as amended 2026-08-16,
	// accepted): the matrix every run's grant is minted from. Persisted as a
	// JSON document beside the settings; the run mint and the
	// policy.get/set RPCs read the same store live, so a
	// Settings save applies without a restart. An unset or unreadable
	// store IS a policy — the zero matrix, which asks — never an error.
	policyStore := assistant.NewGlobalPolicyStore(docStore, "agent-policy.json")
	floor := content.NewFloor(paths.ConfigDir(), paths.DataDir())

	// The file-manager revealer (nocx-ngf3u): per-OS behind the interface
	// the transport already declares (FilesRevealer). macOS: `open -R`;
	// Linux: xdg-open on the containing directory; other platforms: nil
	// (files.reveal answers -32601, the menu item does not render). This
	// is the same shape contentkey uses for the per-OS identity question.
	filesRevealer, filesRevealerErr := reveal.New()
	if filesRevealerErr != nil {
		slogger.Warn("file-manager reveal unavailable", "reason", filesRevealerErr)
	}

	// THE PANEL'S PAGE IS NOT THIS PROCESS'S TO SERVE FROM ITS OWN ORIGIN
	// (ALX-3108). The frame is a separate loopback origin, so the isolation the
	// spike measured (spike/iframe-isolation/RESULTS.md) is the product's and
	// not a property of the parent page. It is opened here, with the process,
	// and closed in Shutdown — never per connection.
	panelPolicy := assistant.NewGlobalPolicyStore(docStore, "server-panel-policy.json")
	var panelApprovalPort panelApproval
	var panelSudo panelSudoIssuer
	var panelRegistry agenttools.Registry
	var panelToast func(context.Context, uint64, notify.Event) error
	panelSource, panelErr := serverpanel.New(panelConfig(farHelpers, localOpener, func(target serverpanel.Request) panelExecEffects {
		effects := newPanelEffects(contentDB.Ledger(), panelApprovalPort, panelRegistry, func() content.EffectPolicy {
			return panelPolicy.Policy().WithFloor(floor)
		}, target)
		effects.toast = panelToast
		effects.sudoIssuer, effects.sudoRelay = panelSudo, panelSudoRelay
		return effects
	}))
	if panelErr != nil {
		// No request context exists here: the source opens with the process.
		// The panel's own answer carries the consequence (serverpanel.bootstrap
		// answers a wiring error), so this line is the record and not the report.
		log.From(context.Background()).Warn("server panel unavailable", "reason", panelErr.Error())
	}
	// Closed on every path out of New that does NOT hand it to the App: an
	// early error return would otherwise leave a listener on a port nothing
	// owns. The flag is set the moment the App takes ownership.
	panelHandedOver := false
	if panelSource != nil {
		defer func() {
			if !panelHandedOver {
				_ = panelSource.Close()
			}
		}()
	}

	tpOpts := []transport.WSServerOption{
		transport.WithProfileRepository(profileStore),
		transport.WithBackupService(backupService),
		transport.WithBackupFileSaver(backup.SaveToFile),
		transport.WithGroupRepository(profileStore),
		transport.WithCredentialStore(v),
		// The saved sudo password a remote card may offer for confirmation
		// (ADR-07f6fdxw). Its catalogue is read before the card is shown and
		// its material only after the person answers, so no Vault admission
		// is held while somebody decides (ADR-0032).
		transport.WithSudoPasswordStore(v),
		// The vault raises its own unlock, and it is SAID here rather than
		// discovered from the store's method set: a resolver built without an
		// unsealer simply never prompts, and that is too quiet a difference to
		// leave to a type assertion (nocx-o3606). The same stanced resolver
		// serves endpoint material and egress screening, so both operations
		// share the vault's unlock semantics.
		transport.WithVaultUnsealer(v),
		transport.WithVaultLifecycle(v),
		// D9, and the whole of its plumbing: the transport counts attached
		// clients, the vault decides what a count of zero means. Without
		// this line quitting the window leaves the root key in a
		// coordinator that outlives it by days — an exposure that did not
		// exist while quitting the window WAS stopping the backend.
		transport.WithClientPresence(v),
		transport.WithAgentKnownMaterial(transport.NewVaultKnownMaterial(v, credResolver, v)),
		transport.WithVaultReset(vaultreset.New(v, profileStore, slogger)),
		transport.WithAgentPolicy(policyStore),
		transport.WithServerPanelPolicy(panelPolicy),
		// Which of that policy's seven rows govern anything at all: the
		// effect classes at least one DECLARED tool carries. Read HERE, off
		// the tool declaration table, for the same reason WithBuildInfo
		// reads internal/version here — it is compile-time state, and the
		// composition root is where state becomes a dependency. The
		// settings surface needs it so five controls that govern nothing do
		// not look like the two that do.
		transport.WithLiveEffects(agenttools.LiveEffects()),
		transport.WithSettingsRegistry(settingsRegistry),
		transport.WithContentDB(contentDB),
		// The pane-open half of the checkout stamp (nocx-xn63t.1.4): every
		// pane nocx opens standing inside a recorded checkout moves its
		// last-used forward, through the one note both open callers share.
		transport.WithPaneOpenedNote(checkouts.notePaneOpened),
		// The durable sink for what a session prints while nothing is
		// attached (nocx-22k1c.1). It is the replay ring's consumer in that
		// interval, so a session whose window is closed keeps running past
		// the ring's 256 KiB instead of throttling on acks that will never
		// come. With the store stubbed — no content key — the stub records
		// nothing and says so, and history.status carries the consequence.
		transport.WithSessionOutputRecorder(contentDB.SessionOutput()),
		transport.WithHistoryStatus(historyStatus),
		// checkouts.status (nocx-xn63t.1.6): whether the checkout sweep can
		// run, raised above on the one path that decides it.
		transport.WithCheckoutSweepStatus(sweepStatus),
		transport.WithProber(&proberAdapter{helper: overHelper, client: sshClient}),
		transport.WithProfileService(profileSvc),
		transport.WithSnippets(snippetSvc),
		transport.WithNotes(noteSvc),
		transport.WithUIState(uiStateStore),
		transport.WithAPI(apiCollections, apiSender, apiSecretRefs),
		transport.WithAPIImportFetcher(apiFetcher),
		// What this binary is, for app.about (nocx-8bbp). Read here rather
		// than inside the transport: internal/version's vars are link-time
		// state, and the composition root is where state becomes a
		// dependency.
		transport.WithBuildInfo(version.Info()),
		transport.WithHostKeyTruster(&proberAdapter{client: sshClient}),
		// connections.setIntegrationMethod's helper arm (ADR-0069): the same
		// consent store the connect-time decision (openHoldingLease) and the
		// git-lane selection both read, so a grant this writes is the answer
		// either reads back.
		transport.WithHelperConsentWriter(helperConsent),
		// The other half of the connect-time ask (ADR-727g63tr decision 1): the
		// answer it writes is the HOST's mode, and this is the record every open
		// of that host reads it back from.
		transport.WithHostModeStore(hostModes),
		// The editor's read of that record (nocx-oalo1.11.2): a record is keyed
		// by a fingerprint, so showing a saved connection's method means asking
		// known_hosts which key its destination is stored under — resolved as a
		// dial resolves it, through the same client that decides a host key.
		transport.WithHostKeyIndex(&proberAdapter{client: sshClient}),
		// The remote shell launcher (nocx-xs1d), adapted across the two
		// identically-named declarations and wired into every ConnectConfig
		// the transport builds. Before this line the launcher was reachable
		// from its own tests and nowhere else (AGENTS.md check 5).
		transport.WithRemoteLauncher(remoteLauncher),
		// The SFTP publisher on the DIRECT-HOST path. A saved profile gets
		// one from the connection resolver; a typed host had none, which
		// did not matter while the remote command installed the bundle
		// itself. The carrier carries no payload, so this is now the only
		// thing that puts a launch carrier on the far host, and without it
		// a direct-host session can never integrate (design §4.1).
		transport.WithRemoteInstaller(remoteInstaller),
		// The installed fact (nocx-mlm7 P7, design §5.4): the persisted
		// memory of which resolved destinations carry a committed
		// integration. The footprint status surface reads it; the
		// observation RPC that used to write it was severed (ADR-0024 §1).
		transport.WithInstalledFactStore(installedFacts),
		// The helper footprint row (remote-helper design D8): the observed
		// helper installs behind shell.footprint.status. Wired here so the
		// listing and the consent path share the composition root.
		transport.WithHelperConsentStore(helperConsent),
		transport.WithHelperInstallStore(helperInstalls),
		// The uninstall capability (nocx-mlm7 P10, design §9, moved by
		// nocx-50w7p.5): the carrier rides THIS MACHINE'S HELPER — a probe lease
		// for the far account's home, then an sftp channel off the same pooled
		// connection the publish already uses — so the removal no longer dials
		// from this process and no raw client leaves it. The method signature is
		// the same as the one *ssh.RealClient used to satisfy, which is why the
		// transport and its handler needed no edit at all; what changed is the
		// party behind it. A build with no helper wired refuses by name at the
		// act rather than quietly removing nothing.
		transport.WithRemoteUninstaller(remoteInstaller),
		// The tunnel connector (nocx-8gix, moved by nocx-50w7p.8): a forward
		// acquires a lease on this machine's helper, which opens a
		// direct-tcpip channel per connection and a remote listener for -R.
		// The destination is resolved and authorized HERE, by the party that
		// reads ~/.ssh/config and holds the credential binding, and the
		// helper dials exactly what it is told. Before this line the whole
		// forward model was reachable from its own tests and nowhere else
		// (AGENTS.md check 5).
		transport.WithTunnelConnector(tunnelChans),
		transport.WithDiscoveryScheduler(discoverySched),
		// The in-band bootstrap builder (nocx-ynsx): *shellintegration.Impl
		// satisfies transport.InBandBootstrapper without an adapter — the
		// signatures are identical. Before this line the in-band plan was
		// reachable from its own tests and nowhere else (AGENTS.md check 5).
		transport.WithInBandBootstrapper(shint),
		// The completion adapter (nocx-w7h.15): the handler routes by
		// session kind. Local completion reads the backend filesystem;
		// remote completion uses the live session's exact SSH options, so
		// a jump route reuses the same pooled connection instead of
		// silently dialing the target directly.
		transport.WithCompleters(
			completion.NewLocal(),
			&routedSSHCompleter{probes: probes},
		),
		// Command discovery's shared half (carrier design §8, nocx-m8jwn.6).
		// One backend-owned, in-memory cache serves every tab: the PATH
		// enumeration is identical for every session to one target, so it
		// is computed once per cache key and invalidated on the mtime of
		// each PATH directory rather than re-run per session. Without this
		// line the whole package is reachable from its own tests and
		// nowhere else (AGENTS.md check 5).
		transport.WithCommandNames(&commandNamesRouter{
			svc:    commandnames.New(time.Now, logger),
			probes: probes,
		}),

		transport.WithProbeResultStore(probeResultStore),
		transport.WithSSHConfigResolver(sshCfgResolver, sshConfigPath),

		// Remote Files follows the far-helper axis of the pane's connection.
		transport.WithFilesystemRegistry(filesystem.New()),
		transport.WithFilesystemProviderFactory(filesystemProviderFactory(farHelpers, func(paneID, sessionID string) (string, bool) {
			return localOpener.paneConnections().SessionConnectionID(paneID, sessionID)
		})),
		// fs.complete reads the backend's own filesystem and has no binding
		// to ask, so its failure domain comes from the same local provider's
		// mount-table answer a local binding's handle gives. Without this the
		// completion workers would share one domain and a hung mount would
		// refuse completion on a healthy one (ADR-8eej3e66 §6).
		transport.WithLocalFilesystemDomainNamer(local.New()),
		// Git (spec §5.1). The registry is the only route to a bound
		// repository; the factory is the local one, and it is what makes
		// internal/git reachable from main() at all — until this line
		// existed the whole package was unreachable, which is the state
		// AGENTS.md check 5 exists to catch.
		transport.WithGitRegistry(registry.New()),
		// The factory resolves the shell environment in the background
		// from construction (nocx-6pz0) and is stopped at shutdown.
		transport.WithGitRepoFactory(gitFactory),
		// The helper-backed factory selection (ADR-0068): SSH sessions get
		// a repository served over the helper when the machine's consent —
		// decided at the connection, or at connect — resolves to helper,
		// and the refusal stands otherwise; this surface never raises the
		// ask itself. The helper client, the git factory over it and the
		// consent path are reachable from
		// main() only through this line (AGENTS.md check 5). The second
		// return is the registry that OWNS the live helper channels; the
		// uninstall surface needs it to close them before removing an
		// install directory (D25), so the same registry is wired there.
		transport.WithGitHelperFactory(helperFactory),
		transport.WithHelperSessionOpener(hosted),
		// The inventory asks the TWO parties that hold sessions: this machine's
		// opener (its ssh panes included, nocx-s8mfn) and the far registry. It
		// is the same pair, in the same order, that paneScreen.owner routes by.
		transport.WithHostSessionInventory(&helperSessionInventories{registry: helperReg, local: localOpener}),
		// The D25 channel closer (remote-helper design D25): the registry
		// closes every live helper channel on a machine before
		// shell.footprint.helperUninstall removes its install directory —
		// no helper may be running out of a directory being deleted.
		transport.WithHelperChannelCloser(farHelperCloser{far: farHelpers, reg: helperReg, installs: helperInstalls, probe: overHelper.probeUninstallGeneration}),
		// The helper-removal capability (remote-helper design D25). It is the
		// PRUNER and not the raw SSH client: a removal over SFTP alone cannot
		// tell a generation a daemon executes from one nobody is using, and
		// taking the kernel hold needs the probe lease the pruner already
		// owns. Everything else about the capability is unchanged — the
		// write-capable install lease, the remote home, deploy.Uninstall.
		transport.WithRemoteHelperUninstaller(helperPruner{far: farHelpers, reg: helperReg, over: overHelper, probes: probes, installs: helperInstalls}),
		transport.WithRemoteHelperPruner(helperPruner{far: farHelpers, reg: helperReg, over: overHelper, probes: probes, installs: helperInstalls}),
		// The file-manager reveal (nocx-ngf3u): the OS-specific revealer
		// behind the interface that already exists (FilesRevealer, one
		// method). This is the same per-OS problem internal/contentkey
		// already solved — one behaviour, chosen at the composition root.
		// On macOS the reveal is `open -R`; on Linux xdg-open opens the
		// containing directory; on other platforms New returns nil and
		// files.reveal answers -32601 (the menu item does not render).
		// Before this line the revealer was nil in the shipped app and
		// "Show in Finder" raised a danger toast on every use.
		transport.WithFilesRevealer(filesRevealer),
		// The same background-row table farhelper publishes into (above), so
		// the party that starts the work and the party that reconciles a new
		// socket share one answer rather than two.
		transport.WithOperationRows(operationRows),
	}
	// The lifecycle publication boundary (ADR-0024 decision 7, bead
	// nocx-u7uh.5): one kernel, one publisher, and the transport as its
	// emitter. The kernel authenticates; only schema-checked facts cross
	// the control plane. The publisher wraps the kernel so every mutation
	// an adapter drives is projected into a published fact, and it is what
	// the shell-spawn path creates lifecycle adapters against (read from
	// the transport via WithLifecyclePublisher). Before this line the whole
	// lifecycle stack was reachable from its own tests and nowhere else
	// (AGENTS.md check 5); the adapter creation itself lands with the
	// shell-spawn wiring in internal/transport/ws_shell.go.
	lifecycleKernel := lifecycle.New(lifecycle.Options{})
	// The backend's VT grid for ENROLLED panes (nocx-szb40.2, the AD-6
	// amendment "A live grid for an enrolled pane"). Constructed empty and
	// process-lifetime: nothing is observed until an agent_enrol names a pane,
	// which is what keeps enrolment an act rather than an inference. It is
	// built HERE, ahead of the publisher, because both ends need it — the
	// publisher opens and closes intervals through it, and the transport feeds
	// it from the session read path.
	// The pane store: the set of panes nocx is watching, and the read of their
	// screens from the helpers that own them (ADR-0066). It holds NO emulator
	// — cmd/nocx-server is built CGO_ENABLED=0 and the one emulator is beside
	// each PTY — so the frame every consumer below acts on is a question asked
	// of the process that holds the terminal.
	screenSource := newPaneScreen(slogger, sess, localOpener, helperReg)
	paneViews := paneview.NewStore(logger, screenSource)
	// The worker's rendezvous, built before the enroller because it is what the
	// enroller notifies (nocx-dkawo.7). An enrolment is the ONE moment nocx
	// knows an agent started rather than inferring it, so a registration
	// waits on this and on nothing else — not on a dispatch returning, which
	// is not delivery.
	workerEnrol := newWorkerEnrolments(logger, sess)
	agentApprovalService := newAgentApprovalService(sess, agentApprovals, string(workspace.Default))
	// ONE LAUNCH, ONE BEARER: the interval a pane's agent opens binds the bearer
	// its launch already carried, so what the far shell staged and what the
	// endpoint accepts are the same value (nocx-50w7p.16).
	agentApprovalService.SetSpawnTokens(localOpener.spawnTokens)
	// The other consumer of a session's end (nocx-e2bws): the registry that
	// opened a far pane's tool socket ends it on the same event that retires the
	// pane's bearer, so one interval has one closing edge.
	agentApprovalService.farToolSockets = helperReg
	// One driver per agent (AD-8), validated once, here. NewRegistry fails
	// only on a wiring mistake — a driver that cannot name its agent, or two
	// for one agent — and a wiring mistake belongs to process start rather
	// than to the first frame off a pane.
	// Its own error name rather than the function's `err`: reusing that one
	// here extends its live range past a dozen `if err := …` blocks above,
	// and govet's shadow check then reports every one of them.
	paneDrivers, driversErr := agentdriver.NewRegistry(agentdriver.Claude())
	if driversErr != nil {
		return nil, fmt.Errorf("pane drivers: %w", driversErr)
	}
	// Where a person's OWN rule for an agent lives (nocx-y6w66): one document
	// per agent this build ships a rule for, under the profile directory THIS
	// build owns — so a dev stand keeps its own and the installed app keeps
	// its own. Attached to the SAME registry the watcher, the calibration and
	// the typist already share, which is what makes an edit take effect on the
	// next frame of the pane a person is looking at rather than at the next
	// start. The shipped rules go in as the seed and are never written out:
	// that is what lets a later release improve an install nobody edited.
	ruleStore, rulesErr := agentrule.New(paths.ConfigDir(), paneDrivers.ShippedRules())
	if rulesErr != nil {
		return nil, fmt.Errorf("agent rules: %w", rulesErr)
	}
	paneDrivers.SetRuleSource(ruleStore)
	// What turns a grid into something a person or a worker can act on
	// (nocx-szb40.3): it classifies a watched pane and reports only the
	// CHANGES. Built here because both ends need it — the enroller opens an
	// observation beside the grid's interval, and the transport touches it
	// from the session read path and is where its reports go.
	//
	// The stall threshold is stated rather than left to the zero value,
	// because it is the seam the per-agent setting arrives through
	// (nocx-y6w66): production's clock is the watcher's own default and the
	// number is the package's until that setting has one.
	paneWatch := paneobserve.New(logger, paneViews, paneDrivers, paneobserve.Config{
		StallAfter: paneobserve.DefaultStallAfter,
	})
	// The guided calibration (nocx-etejh): nocx asks a person to drive their
	// agent into a named state and labels the frame with the state it asked
	// for. It reads the grid through the same Observer the watcher does, so
	// the frame a label lands on is the frame the product classifies, and it
	// writes its sets under the profile directory THIS build owns — a dev
	// stand keeps its own, like every other document here.
	calibrationStore, calibrationErr := agentcalib.NewFileStore(paths.ConfigDir())
	if calibrationErr != nil {
		return nil, fmt.Errorf("agent calibration store: %w", calibrationErr)
	}
	// The registry goes in beside the store because a labelled set is only
	// half of a verdict (nocx-jse6x): the calibration replays a set against
	// the agent's own rule and answers whether that rule has earned the right
	// to be typed against. The SAME registry the watcher classifies through,
	// so the rule a person is shown a verdict about is the rule that reads
	// their pane.
	paneCalibration := agentcalib.New(logger, paneViews, calibrationStore, paneDrivers, paneReplay{local: localOpener})
	launchTickets := newAgentLaunchTickets()
	agentLaunchService := newAgentLaunchService(agentRecords, childTransports, launchTickets)
	paneEnrol, paneEnrolErr := newPaneEnroller(
		logger, childSessions, paneViews, paneWatch, agentApprovalService,
	)
	if paneEnrolErr != nil {
		return nil, fmt.Errorf("pane enroller: %w", paneEnrolErr)
	}
	paneEnrol.launchTickets = launchTickets
	paneEnrol.transports = childTransports
	paneEnrol = workerEnrol.hookInto(paneEnrol)
	agentLaunchService.workerLane = paneEnrol.isWorkerLaunch
	var lifecyclePub *lifecyclepub.Publisher
	lifecyclePub = lifecyclepub.New(lifecycleKernel,
		// The gate that decides every handshake gets a voice (nocx-n14oo.8).
		lifecyclepub.WithLogger(logger),
		// The child-domain bootstrap builder (nocx-u7uh.11): the single
		// owner of "how do we reach a host" (ADR-0022) behind the
		// domain_grant outbound. The kernel stays the sole minter; this
		// closure mints through the publisher and composes the opaque
		// launch text the parent executes.
		lifecyclepub.WithGrantBuilder(newChildGrantBuilder(logger,
			func() *lifecyclepub.Publisher { return lifecyclePub }, childTransports, childSessions, envEntryRegistry, typedSSH,
			// The endpoint a nested child on THIS machine is told, which is
			// this backend's own (nocx-1n56d). Read through the opener rather
			// than captured, because cmd/nocx-server publishes its tool socket
			// after New returns and names it through SetLocalToolSocketPath —
			// the same value every local pane here carries to its shell, so a
			// nested child cannot be pointed at a socket that is not its
			// parent's.
			localOpener.toolEndpoint,
			// And the binary that child's agent execs as its MCP adapter,
			// from the same holder and never from this process's environment
			// (nocx-e2bws).
			localOpener.installedHelperBinary,
			// And the agents that child's shell wraps (nocx-t5e7d), from the
			// record: a nested local shell is a local pane, so it offers what
			// every other local pane on this machine offers.
			agentRecords.EnabledNames)),
		// The enrolment act (nocx-szb40.5): the agent wrapper in the shell
		// bundle asks over this same authenticated channel, and this is what
		// an unwired enroller refuses: the fail-closed half of D4, and the
		// opposite of the grant builder above it.
		lifecyclepub.WithAgentEnroller(paneEnrol),
		lifecyclepub.WithAgentLaunchResolver(agentLaunchService))
	// The pty factory drives the channel against the PUBLISHER, not the raw
	// kernel: every mutation an adapter causes must reach the renderer as a
	// published fact, and the publisher is the only thing that projects them.
	localOpener.kernel = lifecyclePub
	// Helper-hosted sessions use this same publisher; their byte carrier is
	// remote, but lifecycle facts still follow the coordinator's session route.
	helperReg.lifecycle = lifecyclePub
	helperReg.environmentEntries = envEntryRegistry
	// Every hosted pane's lifecycle cursor is kept with its binding, on both
	// routes (lifecycle_cursor.go, ADR-0077). The stub store records nothing,
	// so it is not handed out as a place to keep one.
	if _, stubbed := contentDB.(*content.Stub); !stubbed {
		helperReg.lifecycleCursors = contentDB.Ledger()
		helperReg.bindings = contentDB.Ledger()
		// The far route's binding writer is the same ledger as its cursor
		// store, and it must be the same ledger for the same reason the local
		// route's binder is: a spawned far helper's session row is what the
		// cursor's prompt_ready frame applies to, so the row has to exist
		// before the lifecycle leg starts (design §5.2, nocx-oalo1.8.8). With
		// this nil the far spawn's BindSpawnedSession was never called in a
		// shipped build at all — the field existed, the wiring did not, and
		// every serving far helper's open fell back to plain SSH three seconds
		// after it had already proven its domain.
		localOpener.lifecycleCursors = contentDB.Ledger()
		// THE OPEN ORDER'S BINDING WRITES, on the same store and only here
		// (design §5.2, nocx-oalo1.8.3): the hidden candidate's row must exist
		// before its lifecycle leg starts, and a quiet swap moves the pane
		// between rows in one transaction. The stub records nothing, so it is
		// not handed out as a place to bind either.
		localOpener.binder = contentDB.Ledger()
	}
	// Raised the moment the coordinator begins stopping (Shutdown): a
	// lifecycle frame arriving after it is left for the next coordinator,
	// not applied against sessions the shutdown is closing (ADR-0077).
	lifecycleStopping := &atomic.Bool{}
	helperReg.lifecycleStopping = lifecycleStopping
	localOpener.lifecycleStopping = lifecycleStopping
	// The remote lifecycle transport (ADR-0024 decision 2 "Over SSH",
	// bead nocx-u7uh.4; moved onto this machine's helper by nocx-50w7p.8):
	// the composition root implements the ssh layer's RemoteLifecycle seam
	// with the lifecycle kernel and the tunnel lease — the listener on the
	// far side is a `forward` on this helper, and the shell's connection
	// back arrives as a forwarded channel over it. Refusal (the remote sshd
	// will not forward) leaves the session conventional. Before this line
	// the remote adapter was reachable from its own tests and nowhere else
	// (AGENTS.md check 5).
	remoteLifecycle := &remoteLifecycleProvider{tunnels: tunnelChans, kernel: lifecyclePub, logger: logger, transports: childTransports}
	// The answers a person gave about which agents may use nocx's tools, so a
	// settings surface can read them back and unmake one. Appended here
	// rather than in the literal above because the service is built with the
	// session registry, which does not exist that early (nocx-6jbad).
	tpOpts = append(tpOpts, transport.WithAgentAccess(agentApprovalService))
	tpOpts = append(tpOpts, transport.WithAgentRecords(agentRecords))
	// Which agents the assistant can run are on this machine, found on the
	// person's login shell's PATH (nocx-a62cl.12.1). Built here, cached by the
	// detector until Settings asks for a refresh.
	tpOpts = append(tpOpts, transport.WithAgentDetection(agentdetect.New(agentdetect.LoginShell{})))
	assistantTools := &assistantToolBinding{}
	assistantAgent := pi.NewWithBase(paths.DataDir(), nil, harness.Base{Tools: assistantTools.newSession})
	claudeAgent := claude.NewWithBase(paths.DataDir(), nil, harness.Base{Tools: assistantTools.newSession})
	codexAgent := codex.NewWithBase(paths.DataDir(), nil, harness.Base{Tools: assistantTools.newSession})
	ompAgent := omp.NewWithBase(paths.DataDir(), nil, harness.Base{Tools: assistantTools.newSession})
	tpOpts = append(tpOpts, transport.WithAgentCatalogue(harness.NewCatalogue(map[string]harness.Harness{"pi": assistantAgent, "claude": claudeAgent, "codex": codexAgent, "omp": ompAgent})))
	tpOpts = append(tpOpts, transport.WithAgentHarnesses("pi", map[string]harness.Harness{"pi": assistantAgent, "claude": claudeAgent, "codex": codexAgent, "omp": ompAgent}))
	tpOpts = append(tpOpts, transport.WithRemoteLifecycle(remoteLifecycle))
	tpOpts = append(tpOpts, transport.WithLifecyclePublisher(lifecyclePub))

	// The wait bound for a call whose context carries no declared turn — an
	// internal call, never a renderer's: a control call waits its catalogue
	// entry's turn (ADR-8eej3e66 §3), so this is a fallback rather than the
	// product value.
	tpOpts = append(tpOpts, transport.WithDomainConflictWaitTimeout(transport.DefaultDomainConflictWaitTimeout))
	// The run lease (ADR-0020 decision 2) every agent run is supervised
	// under, named here the way the lane capacity is. What this line still
	// decides is the output budget and the escalation grace. The two TIME
	// bounds — the wall clock and the quiet bound — are the PERSON's now
	// (Settings → Answers, nocx-6dzxq): the transport reads them from the
	// settings registry when a run starts, so what arrives here is the
	// fallback for a backend with no registry, not the product value.
	tpOpts = append(tpOpts, transport.WithRunLease(transport.DefaultRunLeaseConfig()))
	// The notification router (ADR-0047): the only holder of "where" a raised
	// notification goes. Before this line the whole notify package was
	// reachable from its own tests and nowhere else (AGENTS.md check 5).
	//
	// The banner row is the table's first, and it is decided here, once. A
	// program that asks for a notification (notify.raise, trust
	// programRequest) reaches the OS banner and nothing else — no network
	// sink, no subscription route, and no way for the request to name a
	// destination of its own. The holder behind it binds late (see
	// notify.HostHolder): the Wails runtime needs a context that exists only
	// in main.go's startup, so the implementation arrives after this line
	// while the route does not.
	//
	// Hosts that never bind one — cmd/devharness, the dev-web harness, an e2e
	// run — keep UnavailableHost, and a raise there is a visible failed
	// delivery rather than a silent drop.
	attentionHost := &notify.HostHolder{}
	// The toast is the second attention surface and it is a SINK, not a
	// special case in the renderer (plan D2): the router resolves it here,
	// once, and the sink hands the event to a port the transport satisfies.
	// A toast that the renderer chose for itself would put "where" somewhere
	// other than the router, which is the one thing ADR-0047 §2.3 forbids.
	//
	// Its holder binds late for the same ordering reason the host's does, and
	// the late half is nearer than it looks: the implementation is the
	// WebSocket server, which is constructed BELOW this line because it is
	// built with the pipeline already wired into it. The route is decided
	// here; the surface arrives a few lines later.
	notifyToast := &notify.ToastHolder{}
	// The table is no longer written here. It is BUILT, from the catalogue and
	// the toggles the person ticked, and swapped into the live router whenever
	// one of them moves (D1, D4). What this composition root still decides —
	// and the only thing it may decide — is which SINK sits behind each
	// catalogue channel: the route is the router's, the surface is ours.
	//
	// Each row still names its destination, which is what makes a failed
	// delivery able to say WHICH channel failed. The word comes from the
	// catalogue's channel id now, so the toggle key, the routed target and the
	// failure row all spell the surface once (AD-8).
	//
	// With nothing ticked the built table is exactly the four rows this file
	// used to carry by hand — program.notify and session.ended, each to the
	// banner and the toast — so nobody's notifications change the day the
	// matrix lands (D2, notify.DefaultCatalogue).
	notifyRoutes, routesErr := notify.NewRoutingSource(notify.RoutingConfig{
		Catalogue: notify.DefaultCatalogue(),
		Sinks: map[string]notify.Sink{
			notifyBannerTarget: notify.HostSink{Host: attentionHost},
			notifyToastTarget:  notify.ToastSink{Presenter: notifyToast},
		},
		Enabled: func(kindID, channelID string) bool {
			toggle, declared := notifyRouteToggles[notify.RouteSettingKey(kindID, channelID)]
			if !declared {
				// A cell with no declaration is a cell nobody can turn on.
				// Default-deny is the answer to every question this lookup
				// cannot answer, including this one.
				return false
			}
			on, readErr := settingsRegistry.GetBool(toggle)
			if readErr != nil {
				logger.Warn("notification routing cell unreadable; treating it as off",
					"key", toggle.Key(), "error", readErr)
				return false
			}
			return on
		},
		Limits: notify.Limits{
			MaxInFlight:     4,
			MaxQueued:       32,
			MaxRetained:     1 << 20,
			DeliveryTimeout: 10 * time.Second,
		},
		// A refused table has to be visible in the PRODUCT and not only in a
		// log (AGENTS.md): the previous routing stays live, so from the
		// Settings screen the change looks accepted while nothing about
		// delivery moved — the silent degrade the UI contradicts.
		//
		// It goes to the toast DIRECTLY, not through the router, for the same
		// reason a failed delivery's feed row is admitted directly (D3,
		// notify.Feed.RecordDeliveryFailure): a complaint about the routing
		// table cannot travel through the routing table that was just refused.
		// The toast is the right surface rather than the feed because this is
		// a fact about an action the person took a moment ago in this window,
		// and because the feed's kind is a closed enum on the wire
		// (contracts/notify.feed.read.schema.json) that has no honest value
		// for it — smuggling one past the schema is what rule 5 forbids.
		OnRefused: func(err error) {
			logger.Warn("notification routing table refused; the previous routing stays live", "error", err)
			toastCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = notifyToast.Toast(toastCtx, notify.Event{
				Title: "Notification routing unchanged",
				Body:  "That change was refused, so the previous routing is still in effect: " + err.Error(),
				Level: notify.LevelWarning,
			})
		},
	})
	if routesErr != nil {
		return nil, fmt.Errorf("notify routing: %w", routesErr)
	}
	notifyRouter := notifyRoutes.Router()
	// Live routing: a Settings toggle applies without a restart, through the
	// registry's own notifier — the same seam the History policy uses, and for
	// the same reason (there is one change mechanism and this subscribes to
	// it rather than growing a second).
	//
	// One rebuild per notification, not per key: a batch that moved three
	// cells produces one table, and the table is a whole-value swap anyway.
	settingsRegistry.AddNotifier(func(_ int, keys []string) {
		for _, k := range keys {
			if _, ours := notifyRouteToggles[k]; ours {
				_ = notifyRoutes.Rebuild()
				return
			}
		}
	})

	// The feed: the centre's memory, built BEFORE the policy because the
	// policy's result handler records into it (see below).
	notifyFeed, feedErr := notify.NewFeed(notify.FeedLimits{
		MaxOccurrences:   notifyFeedMaxOccurrences,
		MaxRetainedBytes: notifyFeedMaxRetainedBytes,
		CollapseWindow:   notifyFeedCollapseWindow,
		MaxRunRetained:   notifyFeedMaxRunRetained,
	}, notify.RealClock{})
	if feedErr != nil {
		return nil, fmt.Errorf("notify feed: %w", feedErr)
	}

	// The attention policy sits IN FRONT of the router, so notify.raise
	// reaches the pipeline through it rather than around it. Without this a
	// loop that writes OSC 9 a hundred times produces a hundred banners; the
	// policy collapses a burst per (session, kind) into one notification
	// naming the count, which is the whole point of the debounce window.
	//
	// Focus binds late and its unbound answer is "nothing is focused", so
	// suppression never suppresses until something reports what the user is
	// looking at (nocx-jiwq.2). That is the safe direction: the cost is a
	// notification the user did not strictly need, where the other direction
	// silently swallows one they did. Debounce and coalescing need no focus
	// and work in full from the first raise.
	notifyFocus := &notify.FocusHolder{}
	// The window is the user's, and it is PULLED rather than pushed: the
	// policy asks this closure for the length of every window it opens, so
	// the registry stays the one owner of the number and no notifier has to
	// keep a copy of it in step (AD-8). That is why there is no
	// AddNotifier for this setting beside the routing one above — the
	// routing table is a built artefact that must be rebuilt when its
	// inputs move; a window length is just a number, read when it is needed.
	//
	// Which window a change governs is stated at the seam that decides it
	// (notify.WithWindowSource): a window's length is fixed from the moment
	// it opens until the moment it closes, so a change governs every window
	// opened after it and no window already open.
	//
	// An unreadable setting answers 0, which the policy reads as "fall back
	// to the window I was constructed with" rather than "no debounce" — a
	// zero window would deliver one notification per event, which is the
	// flood the policy exists to prevent. So the degrade is to the default,
	// and it says so in the log rather than only in behaviour.
	notifyWindow := notify.WindowSource(func() time.Duration {
		seconds, readErr := settingsRegistry.GetNumber(notifyDebounceWindowSetting)
		if readErr != nil {
			logger.Warn("debounce window unreadable; falling back to the default",
				"key", notifyDebounceWindowSetting.Key(),
				"default", notifyDebounceWindow, "error", readErr)
			return 0
		}
		return time.Duration(seconds * float64(time.Second))
	})
	notifyPolicy, policyErr := notify.NewPolicy(
		context.Background(), notifyRouter, notifyDebounceWindow, notifyFocus, notify.RealClock{},
		notify.WithWindowSource(notifyWindow),
		// The failure surface (nocx-r6pxp). notify.raise answers {} at
		// ACCEPTANCE: under the policy the delivery can happen a debounce
		// window later, with no caller left to fail to, so a failure past
		// that point reached this logger.Warn and nothing else — the soft
		// degrade visible only in a log that AGENTS.md condemns.
		//
		// It becomes a row in the feed, which is the thing whose whole
		// purpose is remembering what happened while you were not looking.
		// The row is admitted DIRECTLY through the feed and never raised
		// back through the router that just failed: a complaint carried by
		// the broken sink would fail the same way and produce another, and
		// one broken sink would become an unbounded feed of complaints
		// about being broken (RecordDeliveryFailure says the same at the
		// seam that enforces it). The log stays: a headless host with no
		// panel still has to be diagnosable.
		notify.WithResultHandler(func(out notify.Outcome) {
			// ErrUnavailable is the ONE failure that gets no row, and the
			// line is between a channel that lost the message and a channel
			// that does not exist on this host. UnavailableHost reports it
			// for every raise on a build with no desktop attention surface
			// (cmd/devharness, the dev-web harness, an e2e run), so a row
			// per notification would say "this build has no banner" once per
			// notification, forever, beside a notification that IS in the
			// feed — nothing was lost, and nothing the user does can change
			// it. That is noise, and it is the same argument the debounce
			// makes when it refuses to put "1 notification" behind every
			// notification.
			//
			// Every other host failure earns its row, and the ones that
			// matter most are exactly the ones this keeps: the wails host
			// returns ErrNotRequested and ErrDenied for a permission the
			// user CAN act on (notify/wailsadapter/host.go), and a denied
			// banner that says so in the centre is the whole point. The
			// router still records unavailability in its outcome and the
			// log still names it, so it stays visible where it is a fact
			// about the host rather than about a notification.
			record := func(channel string, err error) {
				if errors.Is(err, notify.ErrUnavailable) {
					return
				}
				notifyFeed.RecordDeliveryFailure(out.Event, channel, err)
			}
			if out.Err != nil {
				logger.Warn("notification refused", "error", out.Err)
				record(notify.ChannelPipeline, out.Err)
				return
			}
			for _, r := range out.Results {
				if r.Err != nil {
					logger.Warn("notification delivery failed", "target", r.Route.Destination.Target, "error", r.Err)
					record(r.Route.Destination.Target, r.Err)
				}
			}
		}),
	)
	if policyErr != nil {
		return nil, fmt.Errorf("notify policy: %w", policyErr)
	}
	// Ingress is the pipeline's one entry point: it stamps what nocx owns,
	// records the occurrence in the feed, and only THEN submits for
	// delivery. The policy is reached THROUGH it and never around it, which
	// is the whole inversion — before this, a suppressed notification was
	// destroyed, so the events most worth seeing were exactly the ones
	// nothing remembered.
	notifyIngress, ingressErr := notify.NewIngress(notifyFeed, notifyPolicy, notify.RealClock{})
	if ingressErr != nil {
		return nil, fmt.Errorf("notify ingress: %w", ingressErr)
	}
	tpOpts = append(
		tpOpts,
		transport.WithNotifyRaiser(notifyIngress),
		transport.WithNotifyFeed(notifyFeed),
	)

	// The assistant engine (nocx-edio): eino behind the guarded HTTP
	// client, wired at the composition root like every other client —
	// before this line the whole package was reachable from its own tests
	// and nowhere else (AGENTS.md check 5). The probe store is
	// process-lifetime: agent.status's "last probe result" fact, whose
	// meaning expires with the endpoint that produced it.
	// The floor is fixed here from the same roots that own nocx's policy,
	// vault, ledger, and shell-integration documents; no policy layer can
	// widen it.
	assistantClient, agentToolRegistry, err := assistant.NewClientAndRegistry(logger, floor)
	if err != nil {
		return nil, err
	}
	panelRegistry = agentToolRegistry
	tpOpts = append(
		tpOpts,
		transport.WithAssistantClient(assistantClient),
		transport.WithAgentToolRegistry(agentToolRegistry),
		transport.WithAgentFetcher(apiFetcher),
	)
	// The same store the publisher enrols into, on its other end: the
	// transport is what feeds it, from the session's own read path.
	// And the rules those panes are read through, for the emitting view
	// (nocx-02uci): the SAME registry the watcher classifies with, so the
	// reading a person is shown is the reading the product acted on. A
	// second registry here would be a second answer to one question.
	// And the one thing in nocx that writes INTO an enrolled pane
	// (nocx-dkawo.1). It is built from the same three the rest of this
	// paragraph is built from — the grid it reads a frame off, the registry
	// whose rule classifies it, and the calibration that says whether that
	// rule has earned the right to be typed against — plus the session
	// registry, which is where a pane's input queue is. A second grid or a
	// second registry here would be a second answer to the question a
	// keystroke is decided on.
	// Named rather than inlined, because the worker's wake reaches THIS one
	// (nocx-dkawo.3). A second typist would be a second answer to "may nocx
	// write into this pane", decided against a second grid.
	paneTyping := newPaneTypist(logger, paneViews, paneDrivers, paneCalibration, paneWatch, sess)
	tpOpts = append(tpOpts, transport.WithPaneScreens(paneViews),
		transport.WithPaneIntentSource(screenSource),
		// The baseline a newly installed window is owed (nocx-zg3k3.2.15):
		// asked of the helper that holds the pane through the same lookup
		// every screen read takes, and delivered by that pane's own drain.
		transport.WithScreenResender(screenSource),
		transport.WithScreenCaptureSource(screenSource),
		// The live history a scroll-up reads (nocx-zg3k3.10.3): asked of the
		// helper that holds the pane through the same owner lookup every
		// screen read takes, and delivered on the screen carrier the frame
		// itself rides.
		transport.WithHistoryPager(newHistoryPageSource(screenSource)),
		transport.WithPaneObserver(paneWatch), transport.WithAgentRules(paneDrivers),
		// How often the watcher above is swept (nocx-luqz9.2). Stated rather
		// than left to the zero value: a second is both the coalescing this
		// sweep was always doing and, since worker observations run off the
		// same sweep, the cadence a settled state is noticed at (design §4.4).
		// A value the composition root does not state would be a ticker built
		// with zero, which panics.
		transport.WithPaneObserverSweep(transport.DefaultPaneObserverSweep),
		transport.WithAgentRuleStore(ruleStore),
		transport.WithAgentCalibration(paneCalibration),
		transport.WithAgentTypist(paneTyping),
		// The third end of a session's enrolment (nocx-9mn6z): the watch and
		// the frame are closed by the two above, and the ANSWER that admitted
		// the pane's agent's tool connection is closed by this one. The
		// approval service owns that answer, so it is what is wired — the
		// enroller closes the same interval by lane on the shell's own
		// withdrawal, and both call Forget.
		transport.WithPaneAdmissions(agentApprovalService))
	// The policy owner's in-flight notice (design §5.1.1: transport declares the
	// seam it calls, the root adapts). It is how a person's press tells the
	// automatic retry not to start beside it.
	tpOpts = append(tpOpts, transport.WithPaneConnectionPolicy(paneConnectionOwner{Driver: paneConns, opener: localOpener}))
	tpOpts = append(tpOpts, transport.WithDiagnostics(diag, appDiagnosticsProvider{
		opener: localOpener, logPath: logFilePath,
	}))
	// The window asks for a nonce'd URL, and the composition root is the one
	// owner of the origin it comes from. WIRED ONLY WHEN IT OPENED: a typed nil
	// *serverpanel.Source inside the interface is not nil, and the method's own
	// nil check would miss it — one line here is the difference between a
	// refusal and a nil dereference.
	if panelSource != nil {
		tpOpts = append(tpOpts, transport.WithServerPanelSource(panelSource))
		// The install is part of the same source: it installs the component the
		// source's launcher will then find, so a second owner of "where does a
		// component come from" cannot appear here (AD-8).
		tpOpts = append(tpOpts, transport.WithServerPanelInstall(panelSource))
	}
	tp := transport.NewWSServer(logger, sess, tpOpts...)
	panelApprovalPort = tp.ApproveEffect
	panelSudo = tp.OpenPanelSudo
	panelToast = tp.ToastToRenderer
	tp.SetRemoteSudoHost(helperReg)
	// A DROPPED SSH CONNECTION COMES BACK INTO THE SAME SHELL, when a far
	// helper still holds it (design §5.4, C16). The transport asks before it
	// ends or spawns anything; this is the answer, and it is bound late
	// because it adopts THROUGH the transport it is bound to.
	//
	// The cursor reader is the same ledger both hosted routes already keep
	// their cursors in, so a re-attached leg resumes where the dead one
	// stopped instead of replaying a window this coordinator already applied.
	paneReattach := &paneShellReattacher{
		registry: helperReg,
		opener:   localOpener,
		// The pass is the restart path's own step, wired with the local route
		// so a shell THIS machine's helper holds can be asked about and taken
		// back too. Its route resolver is bound below, once it exists.
		pass: &readoptPass{
			registry: helperReg, adopter: tp, local: localOpener,
			publishScreen: tp.PublishScreenFrame, publishEffect: tp.PublishSessionEffect, blockRows: tp,
		},
		bindings: contentDB.Ledger(),
		timeout:  readoptAttemptTimeout,
	}
	tp.SetPaneShellReattacher(paneReattach)
	// The screen plane's transport half, bound here because the opener was
	// built before the transport existed — the same late-binding every other
	// opener seam below gets (nocx-zg3k3.2.2's publish).
	localOpener.publishScreen = tp.PublishScreenFrame
	// THE QUIET SWAP'S TRANSPORT HALF (design §5.2, nocx-oalo1.8.8): bound here
	// for the same reason every other opener seam is — the opener is built
	// before the transport exists, and the swap runs after the open has
	// answered.
	localOpener.adoptSwappedShell = tp.AdoptSwappedShell
	helperReg.publishScreen = tp.PublishScreenFrame
	localOpener.publishEffect = tp.PublishSessionEffect
	localOpener.blockRows = tp
	// THE LAST MILE OF pane.connection (design §5.6): the driver decides what a
	// pane is told, and the transport addresses that pane's own renderer and
	// refuses an epoch it has already moved past.
	paneConns.SetPublisher(func(snapshot panedriver.Snapshot) {
		observation := paneConnectionWire(snapshot)
		observation.RemoteBridge = paneReattach.carrierFor(session.ID(observation.SessionID)) != nil
		tp.PublishPaneConnection(observation)
	})
	// THE OTHER DIRECTION, and the reason the policy has one owner: under
	// `auto` the driver decides a pane should come back and asks the transport
	// to do it, through the SAME path a person's press takes. The context is
	// the server's, not the request's: an automatic reconnect must outlive the
	// frame that caused it.
	paneConns.SetAction(func(ctx context.Context, paneID string, binding uint64) error {
		return tp.ReconnectPane(ctx, paneID, binding)
	})
	helperReg.publishEffect = tp.PublishSessionEffect
	helperReg.blockRows = tp
	// The two row buffers are the person's settings (nocx-2v80t.3.36): the
	// helper's rides each spawn, the coordinator's is the transport's for
	// every session it attaches next; both follow a change for the NEXT
	// session only.
	lifetime := newSessionLifetimeSetting(settingsRegistry)
	localOpener.lifetime = lifetime
	helperReg.lifetime = lifetime
	localOpener.rowBuffers = &rowBuffers{}
	watchRowBuffers(settingsRegistry, localOpener.rowBuffers, tp)
	// The person's scrollback budget (nocx-zg3k3.10.1): what a pane opened
	// now is born with, and every change fans out to the sessions already
	// running — this machine's helper's panes and the far registry's.
	localOpener.scrollback = newScrollbackSetting(settingsRegistry)
	watchScrollback(settingsRegistry, localOpener.scrollback, &scrollbackFanout{
		local:  localOpener.scrollbackTargets,
		remote: helperReg.scrollbackTargets,
	})
	localOpener.environmentEntries = envEntryRegistry
	// The prompt seam a helper's keyboard-interactive challenge needs is the
	// transport's own connection-password ask — the same one the coordinator's
	// dial path uses, so a helper's question and a dial's question raise one
	// dialog with one set of outcomes (prompt cancelled, no renderer
	// attached, the sealed vault). The transport is built here and the
	// registry was bound above with the vault and the ssh client, which is
	// what the holder exists for.
	helperPrompts.set(tp)
	agentApprovalService.SetRequester(tp)
	toolSurface := newToolSurfaceMonitor(toolSurfaceDeadline, func(fact toolSurfaceFact) {
		status := "unavailable"
		if fact.Available {
			status = "available"
		}
		tp.BroadcastToolSurface(fact.SessionID, status, fact.Reason)
	})
	// The feed's change hint, bound now that the server exists: every
	// mutation tells the attached renderers the revision moved. It carries
	// the revision only, so it rides the refreshable outbound queue and a
	// dropped one costs one refetch rather than a row nobody learns about.
	notifyFeed.OnChange(tp.BroadcastFeedChanged)
	// The toast route's implementation, bound now that the server exists. The
	// route itself was decided above and is not reachable from here — this
	// binds an implementation, never a destination. The window before this
	// line is empty: nothing can raise before the transport is listening.
	notifyToast.Set(tp)
	// The transport is the publisher's emitter: facts route to the lane's
	// session's current subscriber. Bound post-construction because the
	// server is built above; the window before this line is empty (no
	// session can have spawned a shell yet). Decorated with the
	// environment-entry observation (nocx-2v80t.3.21): every other Emitter
	// method still reaches tp unchanged, so this changes nothing else that
	// already depends on tp being the registered emitter.
	lifecyclePub.SetEmitter(newEnvironmentEntryEmitter(tp, envEntryRegistry))

	// Where a pane's classification goes, bound post-construction for the
	// same reason as the emitter above. Without this line the backend would
	// go on classifying every enrolled pane and telling nobody — which is
	// precisely the silent degrade AGENTS.md names, so the watcher refuses
	// to sweep at all until it has a destination.
	// Bound after the message queue exists below, so observation changes can
	// wake queued deliveries as well as reach the renderer.

	// The liveness projection's watcher (nocx-iarf9), bound here for the same
	// reason as the emitter above. The registry decides WHEN a session's
	// belief changed — the keepalive prober's findings arrive there — and the
	// transport decides who is told; without this line the ssh prober's
	// knowledge that a host stopped answering would stop at the record, and
	// the tab would go on looking alive until the connection finally died.

	// The vault's prompt carrier, bound post-construction for the same
	// reason as the emitter above: the server is built here. The vault
	// owns "I am sealed and one unlock is already pending" (nocx-o9jdu) and
	// the transport owns "deliver one prompt to whichever renderer is
	// there" — this line is the only place the two meet.
	// Every production credential resolver now reaches EnsureUnsealed through
	// the vault's structural capability (nocx-k41yv): asks, probes, command
	// secret expansion and SSH authentication all share this coalescing state.
	v.SetUnlockRequester(tp)

	// One resolver, one consumer family: connections.test probes and
	// ordinary connects resolve identically. Created after tp so the
	// connection-password ask (the second direction, nocx-v64o) can be
	// wired into every ConnectConfig the resolver builds.
	//
	// The SFTP carrier (nocx-mlm7 P8) is wired here and nowhere else: the
	// composition-root remoteInstallerAdapter owns the SSH/SFTP transport,
	// while shellintegration.Impl owns the publisher through its FS seam.
	// WithRemoteInstaller stamps this adapter on every ConnectConfig the
	// resolver builds for a SAVED profile. A saved connection in script mode
	// therefore publishes the integration bundle over SFTP through P1's
	// publisher before the session starts (design §4), while direct-host opens
	// (no profile, no resolver) never publish. Before this line the carrier
	// was reachable from its own tests and nowhere else (AGENTS.md check 5).

	// The lane-registration callback binds a minted lifecycle lane to the
	// session that owns it, so published facts route to the right
	// subscriber. One owner for the decision (AD-8): the local pty factory
	// and the remote provider share this closure, and it can only exist
	// once the server (which holds the lane→session registry) is built.
	registerLane := func(lane lifecycle.LaneID, sid string) {
		if sid != "" {
			tp.RegisterLifecycleLane(lane, session.ID(sid))
			childSessions.register(lane, sid)
		}
	}
	remoteLifecycle.registerLane = registerLane
	// THE FAR-HELPER ROUTE REGISTERS THE SAME TWO FACTS, through its own
	// registry rather than a closure parameter (nocx-8gg8y). Its lifecycle
	// adapters are built here, in this process, and nothing told the
	// composition root they existed: a launch typed on an ssh pane reached the
	// agent resolver as an unknown transport, and the resolver's refusal — which
	// named none of its causes — was what a person read in the pane. The
	// transports registry answers "is this pane this machine's", and the lane
	// map answers "which session speaks for this shell"; a far pane had neither.
	helperReg.transports = childTransports
	helperReg.registerLane = registerLane
	// A HELPER-HOSTED PANE REGISTERS THE SAME TWO FACTS, by two seams rather
	// than one closure, because the transport already owns half of it: the
	// hosted open path binds the lane to its session through laneRegistrar,
	// and what is left is the child-domain half — which transport a nested
	// sudo/su rides, and which session a lane speaks for when the worker
	// record and the pane enroller ask (nocx-u7uh.11). THE KIND IS THE
	// OPENER'S TO SAY, not this closure's assumption (nocx-8gg8y): this
	// opener serves a shell forked here AND a shell on the far side of the
	// connection it dialled, and only the second's domains are somebody
	// else's. Registering both as local is what let an ssh pane's typed agent
	// be answered by this machine's agent records.
	localOpener.noteChildDomainParent = func(t lifecycle.TransportID, lane lifecycle.LaneID, sid string, local bool) {
		childTransports.register(t, transportKind{local: local})
		childSessions.register(lane, sid)
	}
	// The bootstrap's terminal outcome (carrier design §5.5, §6.1), routed
	// by the same lane the lifecycle facts use. It is a THIRD seam onto the
	// integration axis and it has to be: the bootstrap concludes before any
	// domain exists, so neither a published fact nor a transport loss cause
	// can carry it, and until this line every one of its outcomes was a log
	// entry the user cannot read.
	// §6.2's loss events on the remote path, into the same sink the local
	// adapter's already use. The cause crosses as its string so the transport
	// does not depend on the adapter package.
	remoteLifecycle.reportLoss = func(lane lifecycle.LaneID, cause lifecycleremote.LossCause) {
		tp.NoteIntegrationLoss(lane, string(cause))
	}
	remoteLauncher.reportBootstrapOutcome = func(lane string, reason ssh.RefusalReason) {
		if lane == "" {
			return
		}
		tp.NoteBootstrapOutcome(lifecycle.LaneID(lane), reason)
	}
	// And the same axis for the TYPED path, through the same two seams: the
	// launch side says a second shell is starting in this session, and the
	// bootstrap says how the far side answered. Before this line the typed
	// path reached its terminal outcome and logged it, so the thirty-one
	// refusal names the epic opened the vocabulary to were a structured
	// reason on one path and nothing at all on the other.
	bindTypedIntegrationAxis(typedSSH, tp)
	// The session integration axis (nocx-dvql). Two seams, one owner: the
	// pty factory says what it started and how far it got, and the adapter
	// says which path ended the channel. The transport joins them with the
	// kernel's own "a domain went live" and publishes
	// session.integrationChanged. The cause crosses as its string so the
	// transport does not depend on the adapter package — the adapter's
	// constants remain the single spelling.
	localOpener.lifecycleLoss = func(lane lifecycle.LaneID, loss lifecyclechannel.Loss) {
		// The integration axis reads the CAUSE; the diag record keeps the
		// closer as well, because `cause=closed` alone cannot say who closed
		// it (nocx-3an1s.1.8).
		tp.NoteIntegrationLoss(lane, string(loss.Cause))
		diag.NoteLifecycleLoss(string(lane), string(loss.Cause), loss.ClosedBy)
	}
	localOpener.reserveLifecycleLane = tp.BeginLifecycleLane
	localOpener.abandonLifecycleLane = tp.AbandonLifecycleLane
	// The same seam for a HELPER-hosted session's channel, opened or taken
	// back (nocx-k6p18.31). One sink and not two: the axis does not care
	// which transport carried the lane, and the loss cause spelling has one
	// owner either way.
	helperReg.lifecycleLoss = localOpener.lifecycleLoss
	// The third seam onto the same axis (nocx-cgzc): the observer says the
	// shell was replaced before it ever answered, and the transport decides
	// whether that still applies. The factory does not decide it, because
	// only the transport knows whether the session has integrated since.
	localOpener.reportShellReplaced = func(sid, observed string) {
		tp.NoteShellReplaced(session.ID(sid), observed)
	}
	// The connection/SSH material seam uses the same resolver as the egress
	// gate. The auth ladder resolves on the dial — PHASE TWO of the open,
	// which deliberately holds no domain gate — so waiting there cannot block
	// the unseal that answers it.
	resolver := connection.NewResolver(
		profileStore, profileStore, credResolver,
		connection.WithConfigResolver(sshCfgResolver),
		connection.WithPasswordAsker(tp.RequestConnectionPassword),
		connection.WithSecretCreator(v),
		connection.WithRemoteInstaller(remoteInstaller),
	)
	tp.SetProfileResolver(resolver)
	tp.SetSSHOpenPreparer(prepareSSHOpen(resolver))
	// The helper's own password ask (nocx-y6fh7 item 4, round 3) correlates
	// to a profile through the SAME resolver: set here, once the resolver
	// exists, for the reason helperPrompt.set already gives — the resolver
	// is built after helperReverseHandlers is wired.
	helperPrompts.setProfiles(resolver)
	// The same resolver the transport uses, handed to the API route table.
	// It is set here rather than at construction for the reason the
	// transport's own holder gives: the resolver needs the transport (the
	// connection-password ask) and the transport needs the sender, so one of
	// the three has to be wired after the other two exist. There is one
	// resolver, not two — the API route asks the same question a tab asks
	// and gets the same answer, credentials and jump route included.
	apiRoutes.setResolver(resolver)

	// RESTART RECONCILIATION AND RE-ADOPTION, in one pass (nocx-k6p18.5,
	// nocx-k6p18.30). This is the first line at which all three collaborators
	// exist: the store carried the bindings over at Open, the resolver can turn
	// a stored connection into a route, and the transport can give a re-adopted
	// session the ring its recording continues into.
	//
	// IT RUNS ON THIS GOROUTINE, before Start opens the listener. The whole
	// point is that a client asking `sessions.live` finds the session it left
	// running; a pass racing the first client would answer an empty list to the
	// window that is already open, which is the symptom this bead was filed
	// for, reintroduced as a race. What makes a synchronous pass safe is that
	// each attempt is bounded (readoptAttemptTimeout) — a host that neither
	// answers nor refuses costs that much and does not cost a start.
	//
	// `helperReg.inventories()` is empty here and is passed anyway: it is the
	// set of helpers this process already holds, which on a cold start is none,
	// and writing it out is what keeps the two sources of an inventory — held
	// and re-adopted — visibly the same argument.
	// THE WORKER RECORD (nocx-dkawo.2). Built here because every seam it needs
	// exists only now: the pane and the session from the layout chain and the
	// one session opener, the enrolment from the rendezvous above, and the
	// process exit from the registry.
	//
	// The record itself is IN MEMORY and is minted here, empty. It holds
	// participants of this backend's own making, and under D5 every one of
	// them dies with this process, so the record's lifetime and its
	// participants' lifetime are the same interval by construction — see
	// internal/workers/memory.go. Nothing is carried across a start, and there
	// is nothing to sweep at one.
	//
	// The supervisor's destination is bound AFTER the registrar, because the
	// two need each other: a registrar cannot be constructed without a
	// supervisor to attach, and a supervisor has nowhere to report until the
	// registrar exists. Two-phase wiring at the composition root, which is
	// the ordinary shape for a cycle between two things the root owns — the
	// same shape as the emitter and the liveness observer above.
	workerSup := &workerSupervisor{sessions: sess, log: logger}
	// THE RECORD'S OWN STORE, held here rather than minted inline because it is
	// also the wake's mailbox (nocx-luqz9.3): the count the wake types is read
	// from the box the coordinator will fetch from, so there is one store, one
	// order and one cursor rather than a second view of the same rows.
	workerStore := workers.NewMemoryStore()
	// THE WAKE (nocx-luqz9.3, design §5): the line typed at an idle coordinator
	// whose mailbox has something new, its bounded retries, and the human when
	// the batch outlives them. It reaches the pane through the SAME typist
	// agent.type reaches, and the human through the notification pipeline built
	// above — the composition root is where both exist.
	//
	// THE NUMBERS ARE STATED HERE because the composition root is where the
	// product's real values live, and BOTH ARE INJECTED so a test states an
	// interval instead of waiting one out. They are placeholders with both ends
	// named and not measurements: §10.8 of the orchestration design puts that in
	// nocx-dkawo.4, where fan-out makes the escalated fraction measurable.
	workerWake := workers.NewWake(
		&workerWaker{typist: paneTyping, log: logger},
		&workerEscalation{raise: notifyIngress},
		// The record's own store is the mailbox, so the count the wake types is
		// read from the box the coordinator will fetch from — one store, one
		// order, one cursor, rather than a second view of the same rows.
		workerStore,
		workers.WithRetryPause(workerRetryPause),
		workers.WithAttemptLimit(workerWakeAttempts),
	)
	// WHICH TAB EACH PARTICIPANT'S PANE WAS MINTED IN (nocx-xn63t.4.6). One
	// value, two ends: the spawner writes the pairing where both halves of it
	// exist, and the closer reads it back when a coordinator's workers.close
	// takes the participant's tab out of the window. A participant's session
	// is removed from the registry the moment it exits, so this is the only
	// thing left that can name a finished worker's tab — see workerTabs' own
	// doc in workers.go for why nothing else in the process holds it.
	workerSeats := newWorkerTabs()
	// THE SEAM A COORDINATOR'S workers.close REACHES, built as a named value
	// rather than inline for one reason: this function is the only place its
	// seams are WIRED, so a value the root can also hold is a value a wiring
	// test can drive instead of rebuilding — the arrangement the checkouts
	// service is held in beside it. Unwired the registrar refuses, which is
	// the right answer: reporting a worker ended that is still running is the
	// one thing a close must never do.
	workerClose := &workerCloser{
		// The same pairing the spawner was given, and here it is the whole of
		// the bead (nocx-xn63t.6.38): a coordinator's workers.close ends its
		// worker's session on purpose, so it must record the ask before the
		// registry close or the transport files a session-ended warning over
		// it.
		sessions: askedEnd{sessions: sess, asked: tp},
		// The same layout chain the spawner mints the tab through, and the
		// same seats record — one owner of "which tab is this participant's",
		// read from the close's rather than the spawn's end.
		layout: contentDB.Layout(),
		tabs:   workerSeats,
		// tp a third time (nocx-xn63t.4.6): the notification that a
		// participant's tab has LEFT the window rides the same broadcast its
		// appearance did, so every connected window's strip follows without a
		// reload. IT IS THE FIELD THIS LITERAL WAS MISSING until 2026-10-18,
		// with the comment above it already written: the close took the tab
		// out of the store and left every window drawing it, because a nil
		// announcer is the absence case the closer skips in silence — and
		// every test that watched the notification handed the seam in by
		// hand, so nothing in the repository could see the gap.
		announce: tp,
		// The checkout record 1.4 keeps: a close moves its last-used stamp.
		checkouts: checkouts,
		// The ONE local factory the composition root already owns — the same
		// instance the spawner created any checkout with — so the close can
		// answer what the checkout it leaves holds (nocx-xn63t.1.3). A read
		// that fails is said in the result, never a failure and never a clean.
		repos: gitFactory,
		log:   logger,
	}
	workerRecord := workers.NewRegistrar(
		workerStore,
		&workerSpawner{
			layout: contentDB.Layout(), opener: tp,
			// askedEnd, not the bare registry (nocx-xn63t.6.38): the session
			// this spawner opens is one this package may later KILL to undo a
			// failed spawn, and every end this package performs has to tell
			// the transport it was asked for — see askedEnd's own doc in
			// workers.go. The seams that only ever Get a session are given
			// the registry itself.
			sessions: askedEnd{sessions: sess, asked: tp},
			// tp is also the shell-integration axis's one owner (AD-8): the
			// same server instance that registers a session's axis at open
			// is what a spawn asks whether it ever answered (nocx-ui8q6.4).
			integration: tp,
			enrolments:  workerEnrol,
			// readiness is what deliverTask uses to know a participant's pane
			// became typable at spawn (nocx-66gd0): paneWatch is the SAME
			// watcher the enrolment act opens an observation on. The task
			// itself is no longer typed from here (design §9, Task 11) — it
			// is enqueued through descendantPaneMessages once this
			// participant is live (workerRecord.SetTaskQueue below), which is
			// the SAME PaneKeys/PaneMessages step path session.keys and
			// session.message already spend targets through — never a second
			// door onto a pane's input queue.
			readiness: paneWatch,
			// The default is the fallback when a coordinator has no resolvable
			// pane workspace. A resolved coordinator workspace is read from the
			// layout by workerSpawner, keeping the placement on its own strip.
			workspace: string(workspace.Default),
			// tp again (nocx-ui8q6.3): the same server instance that mints
			// the tab's session is what tells a connected renderer the tab
			// exists, over the same connection registry integration and
			// opener already reach through.
			announce: tp,
			tabs:     workerSeats,
			// The ONE local factory the composition root already owns
			// (gitFactory, above — the same instance transport's git.open
			// resolves with), and the application data directory's
			// worktrees/ as the root nocx-made checkouts live under
			// (nocx-xn63t.1.2): the build-tagged profile, so a dev stand and
			// a shipped build never share a checkout.
			repos:        gitFactory,
			worktreeRoot: filepath.Join(paths.DataDir(), "worktrees"),
			checkouts:    checkouts,
			// The watcher's own enrolment cache is the one owner of "which
			// agent runs in this pane" (panetyping.go's own doc), and it is
			// asked lazily so a spawn that reads it before the enrolment
			// arrived records nothing rather than the wrong agent
			// (ADR-0079).
			agents: paneAgents{watch: paneWatch},
			log:    logger,
		},
		workerEnrol,
		workerSup,
		workers.WithLogger(logger),
		workers.WithWake(workerWake),
		workers.WithCloser(workerClose),
		workers.WithBound(workerParticipantBound),
		workers.WithEnrolmentDeadline(workerEnrolmentDeadline),
		// THE RESTART RECORD'S WRITER (ADR-0079). Without it nothing survives
		// a restart, which is exactly what D5 said and exactly what this bead
		// amends; with it, every participant that goes live leaves the tuple a
		// startup restore reads and every closed or compensated one takes its
		// record with it.
		workers.WithRestartRecords(workerRestarts),
		// How long a worker's pane must hold a state before it is a fact its
		// coordinator is told about (nocx-luqz9.2, design §4.4). Stated rather
		// than left to the zero value for the reason the sweep interval below
		// is: it is a product value with two ends, and the bead that gives it a
		// settings owner edits this line.
		workers.WithSettleWindow(workers.DefaultSettleWindow),
	)
	// The record is the one answer the checkouts service could not hold
	// above: which checkouts live workers hold. Attached here, before the
	// app can serve a question, and the adapter below is what the assistant
	// surface is handed — the registrar it already knew, plus the one
	// answer the registrar cannot give.
	checkouts.held = workerRecord
	assistantWorkerRecord := &workerRecordWithCheckouts{Registrar: workerRecord, checkouts: checkouts}

	// THE RESTART RECORD'S ONE READ (ADR-0079). It runs here, after the layout
	// chain and the worker record both exist. The pass prunes closed panes and
	// resolves each open worker against the agent record, but holds the result
	// for Start: local helper installation happens there, and a pane opened
	// before it would be refused as unavailable.
	workerRestorations := restoreWorkerRecords(ctx, logger, workerRestarts, contentDB.Layout(), agentProbe{store: agentRecords})
	// The same ADR-0079 records also rebuild workers.close's addressable participant and tab pairing.
	// No parallel durable index: startup reads the one restart record once, and close operates on
	// the interrupted participant plus the layout row it names.
	restoreWorkerCloseRecords(ctx, logger, workerRestorations, workerStore, workerSeats)

	// THE SWEEP (nocx-xn63t.1.6): the same service, asked on a schedule
	// instead of by a coordinator, under the same removal refusals. The
	// period is read fresh on every pass — the registry stays the one owner
	// of the number (the debounce window's rule), so a person's change in
	// Settings governs the next sweep with no restart. An unreadable
	// setting degrades to the DECLARED default and never to zero: zero
	// means never, and a read failure must not quietly disable the cleanup
	// the owner asked for by default.
	checkoutSweeper := &checkoutSweeper{
		checkouts: checkouts,
		sessions:  sess,
		period:    checkoutIdlePeriod(settingsRegistry),
	}

	// What nocx SEES, joined to what it records (nocx-luqz9.2, ADR-0070
	// decision 2). Built here because this is the only place both halves exist:
	// the watcher knows what a pane was classified as, the record knows what a
	// worker is, and workerEnrol turns a session into a participant for both a
	// report and a close already.
	//
	// THE STATE MAPPING IS IN THIS PACKAGE and not in either of the two ends.
	// internal/agentdriver's states are about screens and know nothing about
	// workers; internal/workers' states are this product's own words
	// (CONTEXT.md's Idle, Blocked, Exited) and that package reads no screens.
	// Which driver state means which of those two is a fact about the pair, and
	// its owner is the layer that holds the pair.
	workerObs := &WorkerObservation{
		enrolments: workerEnrol,
		observe: func(ctx context.Context, id workers.ParticipantID, l workers.Liveness, s workers.ObservedState) error {
			return workerRecord.Observe(ctx, id, l, s)
		},
		// The same reading, read for a COORDINATOR (nocx-luqz9.3): a
		// coordinator is not judged, it is typed into. The record decides
		// whether this session holds workers at all — a session that holds none
		// is somebody's own agent, which the record drops — so nothing here
		// decides it a second time.
		coordinate: func(sessionID string, s workers.ObservedState) {
			workerRecord.ObserveCoordinator(context.Background(), sessionID, s)
		},
		liveness: workerEnrol.livenessOf,
		log:      logger,
	}
	// And the SECOND reader of the same sweep (nocx-luqz9.2): every reading of
	// every watched pane, change or not, which is what a settled state is
	// measured against. The wire keeps its change-only rule; feeding this reader
	// from the emitter would hand it a pane's state once and never again. A pane
	// that belongs to no worker resolves to no participant inside the bridge —
	// the ordinary case, since a person's own enrolled agent is not one.
	//
	// Bound here rather than beside SetEmitter above because the bridge is built
	// by this block, and the ordering is safe for the same reason the emitter's
	// is: the sweep only runs once the server is Started, which happens after
	// app.New returns.
	paneWatch.OnReading(workerObs.ObserveSession)
	toolDispatcher, toolDispatcherErr := assistant.NewToolDispatcher(
		agentToolRegistry, assistantWorkerRecord, content.EnvironmentIDFor(content.EnvLocal, ""),
		assistant.SessionReadSources{Sessions: tp, ScreenCapture: tp},
	)
	if toolDispatcherErr != nil {
		return nil, fmt.Errorf("worker dispatcher: %w", toolDispatcherErr)
	}
	toolDispatcher, toolDispatcherErr = assistant.NewAttemptRecordingDispatcher(
		agentToolRegistry, toolDispatcher, contentDB.Ledger(),
	)
	if toolDispatcherErr != nil {
		return nil, fmt.Errorf("worker dispatcher ledger: %w", toolDispatcherErr)
	}
	// The record is handed in so the authorizer can tell the two callers
	// apart: a session it holds a live participant for is a WORKER calling
	toolAuthorizer, toolAuthorizerErr := newToolAuthorizer(
		peerpin.SystemPinner{}, sess, paneViews, workerRecord, string(workspace.Default),
		agentApprovalService,
	)
	if toolAuthorizerErr != nil {
		return nil, fmt.Errorf("tool authorizer: %w", toolAuthorizerErr)
	}
	// Descendant-pane authority and its helper-backed read path (design §7,
	// §6.1, Task 8). The hub resolves reach through workerRecord and finds
	// each session's helper through screenSource — the SAME lookup a
	// screen read already uses (panescreen.go's owner), never a second
	// derivation of "which helper holds this pane's terminal" — and bounds
	// an unacknowledged access-epoch bump by the real monotonic clock.
	// descendantPaneReader mints targets over that same hub's helper lookup
	// and classifies with paneDrivers, the SAME agent rule registry the
	// watcher and the calibration already share (paneWatch is also this
	// reader's answer for "what agent does this pane run").
	accessHub := newPaneAccessHub(workerRecord, screenSource)
	// A caller of session.read/keys/message names a descendant by
	// workers.spawn's own "id" (workers.ParticipantID,
	// contracts/tools/workers.spawn.schema.json's result) — the only id it
	// is ever given — while Resolve and every helper call beneath it are
	// keyed by that pane's REAL backend session
	// (paneAccessParticipants' own doc, pane_access.go). workerEnrol is the
	// one place this backend already tracks that translation globally, for
	// every participant regardless of nesting depth.
	accessHub.BindParticipants(workerEnrol)
	toolAuthorizer.BindTurnGrants(assistantTools)
	toolAuthorizer.BindPaneAccess(accessHub)
	descendantPaneReader := newPaneReader(accessHub, paneWatch, paneDrivers)
	toolAuthorizer.BindSessionReads(descendantPaneReader)
	// session.keys' write path (design §6.4, §6.5, Task 9), over the SAME
	// hub and reader session.read already built above — never a second
	// helper lookup, authority chain or clock.
	descendantPaneKeys := newPaneKeys(descendantPaneReader, accessHub)
	toolAuthorizer.BindSessionKeys(descendantPaneKeys)
	// session.message's queue-and-deliver path (design §8, Task 10), over
	// the SAME PaneKeys/PaneReader session.keys and session.read already
	// built above — never a second write mechanism. descendantPaneReader
	// needs a back-reference to it for PaneRead.Pending/DeliveryLost
	// (session_targets.go's own paneMessagesSource doc explains the
	// two-phase wiring this SetMessages call is for).
	descendantPaneMessages := newPaneMessages(descendantPaneKeys, descendantPaneReader, accessHub, paneDrivers, time.Now())
	descendantPaneReader.SetMessages(descendantPaneMessages)
	paneWatch.SetEmitter(func(o paneobserve.Observation) {
		descendantPaneMessages.PaneChanged(o.PaneID)
		tp.EmitPaneObservation(o)
	})
	toolAuthorizer.BindSessionMessages(descendantPaneMessages)
	// The briefing, re-homed (design §9 Task 11 for the task, §6 for the
	// rules; nocx-luqz9.5, one message since nocx-xn63t.4.16): a spawn that
	// meets a question no longer marks a debt for a later answer call to pay —
	// it enqueues ONE "when=free" message through this SAME queue, namespace
	// "nocx", id "briefing", whose text carries the rules and then the task
	// (workers.Briefing.Text). Any answer that frees the prompt (a
	// coordinator's session.keys, or a person pressing Enter) lets the queue
	// deliver it, and the worker is told where it stands and what to do by one
	// paste and one Enter — never the rules alone as a turn of their own.
	// Two-phase, for the cycle workerRecord.SetTaskQueue's own doc names:
	// descendantPaneMessages needs accessHub, and accessHub needs
	// workerRecord's own address to resolve a chain through.
	workerRecord.SetTaskQueue(descendantPaneMessages)
	// The kernel's own side of the same binding (design §7.3): a
	// coordinator run's session.read naming a worker IT spawned reaches
	// this for its own runID, bound fresh per run as KernelAuthority —
	// never a value fixed here at start-up, because a run's own authority
	// interval is its own run.
	tp.SetPaneAccessBinder(func(runID, sessionID string) (any, any, any, any, session.Identity) {
		var identity session.Identity
		if s, err := sess.Get(session.ID(sessionID)); err == nil {
			identity = s.Identity()
		}
		access := accessHub.Bind(sessionID, identity, KernelAuthority{RunID: runID})
		return access, descendantPaneReader, descendantPaneKeys, descendantPaneMessages, identity
	})
	workerSup.exited = func(ctx context.Context, id workers.ParticipantID, l workers.Liveness, e workers.Exit) {
		if _, err := workerRecord.Exited(ctx, id, l, e); err != nil {
			// AN EXIT AGAINST A RECORD THAT IS ALREADY TERMINAL IS THE CLOSE'S
			// OWN CONSEQUENCE, not an anomaly: ending a session is what
			// produces the exit, the supervisor reports it on its own
			// goroutine, and the coordinator's close has already written the
			// state that says why (Store.Closed). Warning about it would put a
			// line in the log of every ordinary close.
			if errors.Is(err, workers.ErrTerminal) {
				log.From(ctx).Debug("worker: a participant's exit was refused as already accounted for",
					"participant", string(id), "error", err)
				return
			}
			// log.From(ctx) and not this closure's captured logger, for the
			// reason the ratchet exists: the supervisor carries the context of
			// whatever observed the exit, so the line lands in the trace of the
			// call it belongs to rather than beside it.
			log.From(ctx).Warn("worker: a participant's exit was not recorded",
				"participant", string(id), "error", err)
		}
	}
	// The coordinator's own two calls reach the record through the transport
	// (nocx-dkawo.8). Bound post-construction for the same reason the emitter
	// is: the server is built above, and the record needs it.
	tp.SetWorkerRecord(assistantWorkerRecord)
	// THIS MACHINE IS ONE OF THE GENERATIONS ASKED (nocx-ie23r.2), and it is
	// also where a session that is still there is TAKEN BACK (nocx-ie23r.5).
	// The route is the local opener itself, which already owns every fact of
	// this machine: the endpoint directory Start's install and the ask both
	// need, the generations it may dial, and the ONE connection to this
	// machine's daemon that every pane — and every frame read — rides.
	//
	// THE CALL ITSELF RUNS FROM START, NOT HERE (nocx-73aln). It used to run
	// at this line, on the reasoning that only the GENERATION a verdict is
	// judged by comes off each binding rather than off this process's own
	// install — true for judging, but nocx-50w7p.10 later made a REMOTE
	// session's re-adoption also OPEN A LANE through this machine's own local
	// helper, and opening a lane needs that helper's connection, which needs
	// its generation to be the one Start's installLocalHelper puts on disk.
	// Running reconciliation here asked a carrier that could not yet answer
	// for anything remote, and it failed silently: `unknown`, never a crash,
	// so nothing but a fresh coordinator missing a still-running session ever
	// showed it. New stays a wiring method — installing here is the "brain
	// method" nocx-ie23r.5 already refused for this same opener — so the
	// inputs are captured now and the call moves to Start, after
	// installLocalHelper and still before Transport.Start begins listening,
	// which keeps the "the pass finishes before a client can ask" invariant
	// this pass has always needed.
	sessionReconciler := contentDB.Reconcile()
	sessionRoutes := hostRouteResolver(resolver)
	paneReattach.pass.routes = sessionRoutes

	app := &App{
		sudoAcceptance:          o.sudoAcceptance,
		lifecycleStopping:       lifecycleStopping,
		Logger:                  logger,
		Session:                 sess,
		Transport:               tp,
		ToolDispatcher:          toolDispatcher,
		ToolAuthorizer:          toolAuthorizer,
		assistantTools:          assistantTools,
		assistantAgent:          assistantAgent,
		claudeAgent:             claudeAgent,
		codexAgent:              codexAgent,
		ompAgent:                ompAgent,
		assistantRoles:          profileStore,
		ToolSurfaceObserver:     toolSurface,
		agentEnroller:           paneEnrol,
		workerRestorations:      workerRestorations,
		workerRestoreEnrolments: workerEnrol,
		toolSurfaceCloser:       toolSurface,
		UploadSources:           tp.UploadSources(),
		ShellIntegration:        shint,
		Credentials:             v,
		vaultCloser:             v,
		vaultState:              v,
		noteCloser:              noteCloser,
		panelSource:             panelSource,
		contentCloser:           contentDB,
		discoverySched:          discoverySched,
		gitFactory:              gitFactory,
		workerCheckouts:         checkouts,
		workerClose:             workerClose,
		checkoutSweeper:         checkoutSweeper,
		helperRegistry:          helperReg,
		farHelpers:              farHelpers,
		helperArtifacts:         localHelperArtifacts(o),
		localHelper:             localOpener,
		sessionReconciler:       sessionReconciler,
		helperUpdateJournal:     storage.NewDocumentStore(paths.DataDir()),
		sessionRoutes:           sessionRoutes,
		paneViews:               paneViews,
		logFilePath:             logFilePath,
		logFile:                 logFile,
		procs:                   procs,
		attentionHost:           attentionHost,
		notifyToast:             notifyToast,
		notifyFeed:              notifyFeed,
		notifyIngress:           notifyIngress,
		notifyWindow:            notifyWindow,
		UIState:                 uiStateStore,
		slogger:                 slogger,
	}

	// ── the client host (nocx-uo1k6, design D3) ────────────────────────
	//
	// The native-host capabilities — a file picker, a browser open, a
	// desktop banner, a window raise — used to be injected here from
	// main.go, because main.go WAS this process and held the Wails
	// runtime. It is not this process any more: the coordinator has no
	// window, only zero or more attached clients. So the same three seams
	// are wired with implementations that ASK a client (internal/app/
	// clienthost) and answer honestly when none is attached.
	//
	// Wired before Start, exactly as the setters have always required, so
	// no renderer request and no raise can observe the unset state. The
	// setters kept their names and their contract; only the caller moved,
	// from a shell that could inject to the composition root that can.
	app.SetDialogService(clienthost.NewDialogs(tp))
	app.SetUrlOpener(clienthost.NewURLs(tp))
	attention := clienthost.NewAttention(tp, app.Slog(), app.FocusSession)
	app.SetAttentionHost(attention)
	// The other half of a banner. The click lands in the client, which is
	// where the OS delivers it; what it MEANS — raise a window, focus the
	// pane holding that session — is decided here, on the far side of the
	// wire from the shell that reported it (AD-3).
	tp.SetAttentionActivation(attention)

	// From here the App owns the listener; its Shutdown closes it.
	panelHandedOver = true

	logger.Info("application initialized")
	return app, nil
}

// ── the file-tree provider factory (fm-w8) ────────────────────────────────

// Local Files bounds from the file manager design (§9).
const (
	fsLocalEntryCap    = 10_000
	fsLocalSizeCap     = 8 << 20 // 8 MiB
	fsLocalListTimeout = 10 * time.Second
)

// filesPaneRegistry checks that a binding's pane still rides the captured
// connection. The pane's current ID is never used to route an RPC.
type filesPaneRegistry struct {
	helperfs.Registry
	stillBound func(string) bool
}

func (r filesPaneRegistry) Axis(id string) (farhelper.Status, bool) {
	if !r.stillBound(id) {
		return farhelper.Status{State: farhelper.StateUnavailable, Reason: farhelper.ReasonConnection, Action: farhelper.ActionNone}, true
	}
	return r.Registry.Axis(id)
}

func (r filesPaneRegistry) Acquire(ctx context.Context, id string) (*farhelper.Lease, error) {
	if !r.stillBound(id) {
		return nil, &farhelper.Unavailable{Reason: farhelper.ReasonConnection, Action: farhelper.ActionNone}
	}
	lease, err := r.Registry.Acquire(ctx, id)
	if !r.stillBound(id) {
		return nil, &farhelper.Unavailable{Reason: farhelper.ReasonConnection, Action: farhelper.ActionNone}
	}
	return lease, err
}

func filesystemProviderFactory(helpers helperfs.Registry, sessionConnection func(paneID, sessionID string) (string, bool)) transport.FilesystemProviderFactory {
	return func(sess session.Session, rootPath string) (filesystem.Provider, error) {
		if sess.Kind() != session.KindRemote {
			localOpts := []local.Option{
				local.WithEntryCap(fsLocalEntryCap),
				local.WithSizeCap(fsLocalSizeCap),
				local.WithListTimeout(fsLocalListTimeout),
			}
			if rootPath != "" {
				localOpts = append(localOpts, local.WithRoot(rootPath))
			}
			// Declared as writableProvider for the same reason the remote
			// half is: the day local.Provider loses Sink must be a compile
			// error here rather than a local tab quietly refusing every
			// upload while every other files.* call still works.
			var p writableProvider = local.New(localOpts...)
			return p, nil
		}
		paneID, sessionID := sess.PaneID(), string(sess.ID())
		if helpers != nil {
			if id, bound := sessionConnection(paneID, sessionID); bound {
				registry := filesPaneRegistry{Registry: helpers, stillBound: func(id string) bool {
					current, bound := sessionConnection(paneID, sessionID)
					return bound && current == id
				}}
				// The binding can expose the axis before any helper is serving.
				hf := helperfs.New(registry, id, rootPath)
				return &endpointAttestedProvider{
					writableProvider: hf,
					endpointID:       endpointIDFor(sess),
					axis:             hf.HelperAxis,
					versioned:        hf.Versioned(),
				}, nil
			}
		}
		return nil, &filesystem.ErrUnavailable{Reason: string(farhelper.ReasonConnection), Action: string(farhelper.ActionNone)}
	}
}

// writableProvider is what the factory builds for EITHER kind of session: a
// filesystem this backend can read and write. The two halves are named
// together because they are not separable in the product — a tab whose files
// this backend can list is a tab a file can be uploaded to (upload design
// R1) — and because naming them together is what makes the day either
// provider loses Sink a compile error here rather than a tab quietly
// refusing every upload.
//
// One interface, not one per side. D7 first gave the local provider no write
// half at all, reasoning from the desktop build where a drop on a local tab
// yields an absolute path to insert. A browser drop yields bytes and no path,
// and the machine those bytes must land on is the backend's own — the machine
// that tab's shell is on, which is what R1 asks. So both sides are writable
// and one name says so; a second identical interface would be two owners of
// one idea.
type writableProvider interface {
	filesystem.Provider
	filesystem.Uploader
	filesystem.Downloader
}

// endpointAttestedProvider wraps a remote provider with the endpoint
// attestation (spec §5.1, D4/D6). The transport reads it through the
// optional filesystemEndpointAttester seam; a local provider never carries
// it, which is what makes files.reveal a local-only capability.
//
// It embeds writableProvider rather than filesystem.Provider, and the
// difference is load-bearing: embedding an interface promotes exactly that
// interface's methods, so a wrapper embedding filesystem.Provider has no
// Sink at all however writable the value inside it is. files.open asserts
// filesystem.Uploader on what the factory returned — this wrapper — so the
// narrower embedding would drop the write capability there, with every
// other files.* call still working and the only symptom being uploads
// refusing on a remote tab.
type endpointAttestedProvider struct {
	writableProvider
	endpointID string
	// axis and versioned are the two optional seams the wrapped provider
	// contributed, carried beside the attestation for the reason the write
	// and read-stream seams are named on the embedded interface: a wrapper
	// only ever exposes what it declares, and files.open asserts these on the
	// value the factory returned. The fields let the wrapper report the
	// absence of either capability with a false or nil result.
	axis      func() (filesystem.HelperAxis, bool)
	versioned filesystem.VersionedFiles
}

func (p *endpointAttestedProvider) EndpointID() string { return p.endpointID }

// HelperAxis forwards the wrapped provider's live axis and reports whether
// the provider supplies one.
func (p *endpointAttestedProvider) HelperAxis() (filesystem.HelperAxis, bool) {
	if p.axis == nil {
		return filesystem.HelperAxis{}, false
	}
	return p.axis()
}

// Versioned forwards the wrapped provider's conditional write, or nil when it
// contributed none. A nil here is the same refusal a missing interface is: the
// binding then answers *ErrVersionedUnsupported rather than pretending a write
// was checked against a version.
func (p *endpointAttestedProvider) Versioned() filesystem.VersionedFiles { return p.versioned }

// ── endpointId v1 (spec §5.1) ─────────────────────────────────────────────

// endpointIDFor assembles the v1 endpoint attestation for a session:
// "v1:" + base64url(SHA-256(canonical encoding of the attestation)), the
// attestation being the ordered hop record — bastions first, target last —
// each hop with its address, port and effective principal. The version
// prefix is load-bearing: a v2 (verified host identity) must fail to match
// rather than accidentally match.
//
// The record is built from the session's OWN frozen state — Host() and the
// connect options captured at open — never from the profile store or
// ~/.ssh/config at call time: a profile edited, or a config file changed,
// between the drop and the reconnect must not move the id, or Reload (D6)
// would refuse a viewer for the same endpoint. That frozen-ness is also the
// honest limit of v1, and it is written down rather than hidden: the values
// internal/ssh actually dialed — the effective user when the config names
// none, the effective port when it leaves the port unset, and the final
// per-hop resolution through ~/.ssh/config — are computed inside
// resolveConfig and discarded once the pool key is built; none are exposed.
// So the id carries the configured values: an empty user or port 0 mean
// "unset — the effective value was decided by resolution", and the address
// is the host string the session was opened with (already ssh -G-resolved
// by the transport for direct-host opens, ADR-0015). Host-key fingerprints
// are deliberately absent (§5.1 records exactly what that loses).
func endpointIDFor(sess session.Session) string {
	cfg := &ssh.ConnectConfig{}
	for _, o := range sess.SSHOptions() {
		o(cfg)
	}
	hops := make([]endpointHop, 0, 2)
	appendRouteHops(cfg, &hops)
	hops = append(hops, endpointHop{Address: sess.Host(), Port: cfg.Port, User: cfg.User})
	sum := sha256.Sum256([]byte(endpointAttestation{Hops: hops}.canonical()))
	return "v1:" + base64.RawURLEncoding.EncodeToString(sum[:])
}

// endpointHop is one hop of the route the connection follows: the configured
// address, port and user the dial would use for that hop. Port 0 and an
// empty user mean the value was left unset — the effective value is decided
// by resolution inside internal/ssh, which does not expose it.
type endpointHop struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
	User    string `json:"user"`
}

// endpointAttestation is the pinned wire shape of the attestation record.
type endpointAttestation struct {
	Hops []endpointHop `json:"hops"`
}

// canonical serialises the attestation for hashing. encoding/json emits
// struct fields in declaration order, so these bytes ARE the pinned
// canonical serialisation (spec §5.1); a field added later changes every id
// derived from it, which is exactly what the version prefix is for. A fixed
// struct of plain fields cannot fail to marshal.
func (a endpointAttestation) canonical() string {
	b, _ := json.Marshal(a)
	return string(b)
}

// appendRouteHops walks the jump chain in connection order — the first
// bastion first, the target last — the same route the ssh package's dial
// follows (routeComponent walks the same chain for the pool key). Each hop
// carries the configured user and port: the recursive JumpConfig when the
// resolver populated it, the flat Jump* fields otherwise (ssh.ConnectConfig
// documents both as populated for compatibility).
func appendRouteHops(cfg *ssh.ConnectConfig, hops *[]endpointHop) {
	if cfg == nil || cfg.JumpHost == "" {
		return
	}
	hopCfg := cfg.JumpConfig
	if hopCfg == nil {
		hopCfg = &ssh.ConnectConfig{User: cfg.JumpUser, Port: cfg.JumpPort}
	}
	*hops = append(*hops, endpointHop{Address: cfg.JumpHost, Port: hopCfg.Port, User: hopCfg.User})
	appendRouteHops(hopCfg, hops)
}

func (a *App) Start(ctx context.Context) error {
	// THE COMPOSITION ROOT PUTS ITS LOGGER IN THE CONTEXT (nocx-n14oo.9): from
	// here on, anything this call passes ctx to answers log.From(ctx) with
	// a.Logger — module, request id, trace and span attached automatically,
	// with no call site threading them by hand. SetRoot is the net under
	// that: a path that reaches log.From with a context nobody wired (a
	// background goroutine, a context.Background() a few calls down) still
	// gets a.Logger rather than the package's bare default.
	ctx = log.WithLogger(ctx, a.Logger)
	log.SetRoot(a.Logger)
	a.Logger.Info("starting application services")

	home, err := os.UserHomeDir()
	if err != nil {
		a.Logger.Warn("shellintegration: could not determine home dir", "error", err)
	} else {
		if ierr := a.ShellIntegration.EnsureInstalled(home); ierr != nil {
			a.Logger.Warn("shellintegration: install failed", "error", ierr)
		}
		a.installLocalHelper(ctx, home)
		if a.sudoAcceptance {
			if err := a.startSudoAcceptance(); err != nil {
				log.From(ctx).Warn("local sudo password entry is unavailable", "error", err)
			}
		}
		cleanup := &helperUpdateCleanup{home: home, rec: a.sessionReconciler, store: a.helperUpdateJournal}
		cleanup.update(ctx, "", "")
		a.Transport.SetHelperUpdateRecovery(cleanup.update)
	}

	// nocx-73aln: reconciliation runs from here now, once installLocalHelper
	// above has had its chance to put this machine's own generation on disk
	// (see the App.sessionReconciler/sessionRoutes fields for why it moved).
	// Unconditional, exactly as it always was at New: a home directory this
	// process could not resolve leaves the LOCAL route broken —
	// installLocalHelper already warned above — never a reason to skip
	// judging every OTHER carried-over session too, and the pass still
	// finishes before Transport.Start below lets a client ask.
	//
	// THIS PASS MUST NEVER SUSPEND ON A PERSON (nocx-xn63t.6.10, round 2). A
	// re-adoption whose credential lives in a sealed vault reaches
	// Vault.EnsureUnsealed, which CAN wait for a client to attach and answer
	// an unlock prompt — but no client can attach until THIS call returns,
	// since Transport.Start is the next line. Round 1 of this bead primed
	// the vault's presence tracking before this line (WSServer.PrimePresence,
	// since removed) so EnsureUnsealed would suspend instead of refusing at
	// once; the CI failure it fixed went green, but nothing had measured
	// what a suspend here actually costs. reconcileSessions runs every
	// pending session's Readopt call SEQUENTIALLY, each bounded by
	// readoptAttemptTimeout, so N password-authenticated sessions pending
	// across a restart would each cost that bound in full before Start
	// could finish — TestReconcileSessions_IfPresenceIsPrimedTooEarly...
	// (session_readopt_vault_test.go) pins the shape so priming presence
	// here is never reintroduced. Left unprimed, as it is now,
	// EnsureUnsealed answers from the "nobody will ever report presence to
	// this vault" branch instead — exactly the branch a headless package's
	// own vault is always in — and refuses at once
	// (TestReconcileSessions_PreListenPassRefusesPromptlyEvenWithN...).
	reconcileSessions(ctx, a.sessionReconciler, a.helperRegistry.inventories(),
		&readoptPass{
			registry: a.helperRegistry, routes: a.sessionRoutes, adopter: a.Transport,
			local: a.localHelper, publishScreen: a.Transport.PublishScreenFrame, publishEffect: a.Transport.PublishSessionEffect, blockRows: a.Transport,
		},
		content.DefaultUnreconciledRetention, a.slogger)

	// A restored worker needs the same helper-backed session opener as a
	// fresh pane. Resolve its durable identity in New, but launch only after
	// Start has installed this machine's helper and reconciled carried-over
	// sessions, before the transport can accept a renderer.
	relaunchWorkerRecords(ctx, a.workerRestorations, a.Transport, a.Transport, a.workerRestoreEnrolments)
	a.workerRestorations = nil

	if err := a.Transport.Start(ctx); err != nil {
		return err
	}
	if a.assistantRoles != nil {
		selected, err := a.assistantRoles.LoadAnsweringAgent()
		if err != nil {
			a.Logger.Warn("could not read the answering agent choice", "error", err)
		} else {
			if selected == "" {
				selected = "pi"
			}
			assignments, err := a.assistantRoles.LoadRoleAssignments()
			if err != nil {
				a.Logger.Warn("could not read the answering agent's model choice", "error", err)
			} else {
				model := profile.AssignedModel(profile.RoleAnswering, selected, assignments)
				switch selected {
				case "pi":
					if a.assistantAgent != nil {
						a.assistantAgent.Warm(model)
					}
				case "claude":
					if a.claudeAgent != nil {
						a.claudeAgent.Warm(model)
					}
				case "codex":
					if a.codexAgent != nil {
						a.codexAgent.Warm(model)
					}
				case "omp":
					if a.ompAgent != nil {
						a.ompAgent.Warm(model)
					}
				}
			}
		}
	}

	// THE RETRY: a session left pending with CauseVaultSealed — "the one
	// cause on this list that a person clears in one gesture"
	// (content/reconcile.go) — gets exactly that gesture a chance to answer.
	// The id set is captured HERE, once, right after this pass returns —
	// see retryReconciler's own comment for why it must be fixed rather
	// than re-filtered by cause on every later poll. Every OTHER cause (an
	// unreachable host, a timeout) is unchanged by a client attaching, so it
	// is left for the pass above. See retryVaultSealedSessions for why the
	// retry itself is a poll and not one suspended attempt.
	retryCtx, retryCancel := context.WithCancel(ctx)
	wake := make(chan struct{}, 1)
	ids := vaultSealedSessionIDs(ctx, a.sessionReconciler, a.slogger)
	a.vaultRetryMu.Lock()
	a.vaultRetryCtx = retryCtx
	a.vaultRetryCancel = retryCancel
	a.vaultRetryWake = wake
	a.vaultSealedIDs = make(map[string]struct{}, len(ids))
	for id := range ids {
		a.vaultSealedIDs[id] = struct{}{}
	}
	a.vaultRetryMu.Unlock()
	if a.vaultState != nil {
		a.vaultState.SetOnUnsealed(func() { a.triggerVaultSealedReconcile("") })
	}
	if a.helperRegistry != nil {
		a.helperRegistry.onHostConnected = func(host, _ string) { a.triggerVaultSealedReconcile(host) }
	}
	if len(ids) > 0 {
		a.startVaultSealedRetry(ids, vaultSealedRetryBudget)
	}

	// THE CHECKOUT SWEEP's first pass and cadence (nocx-xn63t.1.6), after
	// Transport.Start: the sweep removes through the one removal path — the
	// same refusals a coordinator's explicit ask meets — so nothing it can
	// honestly remove is lost by waiting a few lines, and the first pass is
	// still the backend's own start, before a coordinator has had to ask
	// for anything.
	if a.checkoutSweeper != nil {
		a.stopCheckoutSweep = a.checkoutSweeper.start(a.Logger)
	}

	return nil
}

// vaultSealedRetryAttempt bounds ONE poll of retryVaultSealedSessions. Short
// on purpose — see that function's own comment for why a suspend is the
// wrong shape for this loop and a short, repeated ask is the right one.
const vaultSealedRetryAttempt = time.Second

// vaultSealedRetryBudget is how long the poll keeps trying before it leaves a
// session `unknown` for good this run. Generous on purpose: unlike
// readoptAttemptTimeout (bounding a HOST that may simply be off),
// this bounds a PERSON reaching for their passphrase, which the coordinator
// cannot hurry.
const vaultSealedRetryBudget = 2 * time.Minute

// vaultSealedPassBudget caps one end-to-end vault-sealed reconciliation pass
// (staging + reconcileSessions) so a burst of unreachable hosts cannot run
// unbounded past the pass deadline (nocx-6ouza).
const vaultSealedPassBudget = 2 * readoptAttemptTimeout

// retryVaultSealedSessions is App.Start's second pass, run once Transport.Start
// has returned so a client CAN attach and answer — the first pass
// (reconcileSessions above) must never suspend on that, because nothing can
// attach until it returns (nocx-xn63t.6.10, round 2's whole finding).
//
// IT POLLS RATHER THAN SUSPENDING ONCE, and that is not a stylistic choice:
// Vault.EnsureUnsealed's suspend is answered by `vault.unlockResolved`, the
// RPC a renderer sends after the person's passphrase has ALREADY unsealed the
// vault — it is the resolution of a SPECIFIC outstanding ask, not a general
// "the vault changed" event. A caller that unseals the vault another way —
// `vault.unseal` on its own, which is what a script (and this bead's own
// e2e/ssh-helper-happy-path.spec.ts) does, or a person unlocking from
// Settings while unrelated to any raised prompt — wakes nobody who is
// suspended inside a DIFFERENT EnsureUnsealed call, because Unseal itself
// resolves no pending ask (internal/vault/vault.go's Unseal, read end to
// end: it sets rootKey and calls wakeAutoSeal, and touches nothing in
// unlock.go). Measured directly: a single long-suspended retry attempt
// timed out at its own bound with "context deadline exceeded" 15s after the
// container's own log showed `vault unsealed`, never having noticed.
//
// A short, REPEATED attempt sidesteps the whole handshake: each one is a
// fresh EnsureUnsealed call, and a fresh call checks State first
// (StateUnsealed: return nil, before ever touching a requester or a
// suspension) — so the poll needs nothing to resolve anything, only for one
// attempt to start after the vault is actually unsealed. Bounded so a vault
// that is never unsealed this run costs vaultSealedRetryBudget once, in the
// background, and not a goroutine leaked for the rest of the process.
//
// ids IS FIXED FOR THE WHOLE POLL (retryReconciler's own comment has the
// reason: an attempt's own timeout can itself read back as a different,
// non-retried cause). What DOES shrink here is which of ids the loop still
// bothers asking about: an id an inventory now owns has been taken back —
// reconcileSessions will keep confirming it cheaply through that inventory
// for as long as it stays in retryReconciler's set, so removing it once
// owned is what lets the loop stop before vaultSealedRetryBudget elapses
// rather than spending the whole budget after everything already succeeded.

type stagePassOutcome struct {
	staged    map[string]struct{}
	permanent map[string]error
	nonVault  map[string]error
}

// stagePendingReadoptHelpersForPass stages remote helpers for pending sessions
// that are not already covered by a live inventory. Each remote session gets
// its own per-session deadline bounded by a fair share of the remaining pass
// budget, so one slow or unreachable host cannot starve subsequent sessions
// (nocx-6ouza). When onStaged is provided, each staged session is reconciled
// immediately before the next lane opens so at most one unconsumed staged SSH
// channel is held at a time (nocx-xzi2t).
func stagePendingReadoptHelpersForPass(
	ctx context.Context,
	pass *readoptPass,
	pending []content.PendingSession,
	inventories []sessionInventory,
	attemptBound time.Duration,
	logger *slog.Logger,
	onStaged func(content.PendingSession),
) (stagePassOutcome, bool) {
	outcome := stagePassOutcome{
		staged:    make(map[string]struct{}, len(pending)),
		permanent: make(map[string]error),
		nonVault:  make(map[string]error),
	}
	if err := ctx.Err(); err != nil {
		return outcome, false
	}
	remoteRemaining := 0
	for _, p := range pending {
		if !isLocalBinding(p) && !hasMatchingInventory(inventories, p) {
			remoteRemaining++
		}
	}
	for _, p := range pending {
		if err := ctx.Err(); err != nil {
			return outcome, false
		}
		if isLocalBinding(p) || hasMatchingInventory(inventories, p) {
			continue
		}
		perSession := attemptBound
		if deadline, ok := ctx.Deadline(); ok && remoteRemaining > 1 {
			if share := time.Until(deadline) / time.Duration(remoteRemaining); share > 0 && share < perSession {
				perSession = share
			}
		}
		stageCtx, cancelStage := pass.newStageAttemptCtx(ctx, perSession)
		err := pass.stageReadopt(stageCtx, p)
		stageErr := stageCtx.Err()
		cancelStage()
		remoteRemaining--
		if err != nil {
			switch {
			case isIncompatibleHelperError(err):
				log.From(ctx).Warn("pending readopt helper generation is incompatible; stopping retries",
					"session_id", p.SessionID, "generation", p.Generation, "host", p.Host, "error", err)
				outcome.permanent[p.SessionID] = err
			case stageErr == nil && !errors.Is(err, errIncompleteRemoteReadoptBinding) && causeFor(err) != content.CauseVaultSealed:
				log.From(ctx).Debug("could not stage helper for pending readopt", "session_id", p.SessionID, "error", err)
				outcome.nonVault[p.SessionID] = err
			default:
				log.From(ctx).Debug("could not stage helper for pending readopt", "session_id", p.SessionID, "error", err)
			}
			continue
		}
		outcome.staged[p.SessionID] = struct{}{}
		if onStaged != nil {
			func() {
				if pass != nil && pass.registry != nil {
					// Guarantee any staged channel that this attempt did not
					// claim is closed before the next iteration opens another
					// lane (nocx-xzi2t).
					defer pass.registry.discardReadoptHelper(session.ID(p.SessionID))
				}
				onStaged(p)
			}()
		}
	}
	return outcome, ctx.Err() == nil
}

// retryVaultSealedPass is one production poll attempt: observe current
// pending bindings, stage and reconcile each compatible remote helper one at a
// time, and report any sessions that settled on a permanent incompatible-helper
// error so the caller prunes them from vaultSealedIDs immediately. Staged
// channels are discarded on every exit unless Readopt adopted them into the
// normal host registry.
func retryVaultSealedPass(
	ctx context.Context,
	rec content.SessionReconciler,
	ids map[string]struct{},
	registry *helperRegistry,
	pass *readoptPass,
	retention time.Duration,
	logger *slog.Logger,
) (map[string]struct{}, bool) {
	defer registry.discardAllReadoptHelpers()
	if ctx.Err() != nil {
		return nil, false
	}
	passCtx, cancelPass := context.WithTimeout(ctx, vaultSealedPassBudget)
	defer cancelPass()

	filtered := retryReconciler{rec, ids}
	pending, err := filtered.Pending(passCtx)
	if err != nil {
		log.From(passCtx).Warn("could not list sessions for readopt helper staging", "error", err)
		return nil, ctx.Err() == nil
	}
	if len(pending) == 0 {
		return nil, ctx.Err() == nil
	}
	attemptBound := vaultSealedRetryAttempt
	if pass != nil && pass.timeout > 0 {
		attemptBound = pass.timeout
	}
	permanentPruned := make(map[string]struct{})
	if pass != nil {
		prevOnPermanent := pass.onPermanent
		pass.onPermanent = func(sessionID string) {
			permanentPruned[sessionID] = struct{}{}
			if prevOnPermanent != nil {
				prevOnPermanent(sessionID)
			}
		}
		defer func() { pass.onPermanent = prevOnPermanent }()
	}
	inventories := registry.inventories()
	invs := newReconciliationInventories(inventories)
	reconciledAny := false
	reconcileOne := func(p content.PendingSession) {
		if passCtx.Err() != nil {
			return
		}
		reconciledAny = true
		reconcilePendingSession(passCtx, rec, p, invs, pass, logger)
	}
	stageOutcome, _ := stagePendingReadoptHelpersForPass(passCtx, pass, pending, inventories, attemptBound, logger, reconcileOne)

	applyCtx := passCtx
	if applyCtx.Err() != nil && ctx.Err() == nil {
		applyCtx = ctx
	}
	for _, p := range pending {
		if stageErr, ok := stageOutcome.permanent[p.SessionID]; ok {
			j := content.SessionJudgement{
				SessionID: p.SessionID,
				Verdict:   content.VerdictUnknown,
				Cause:     content.CauseNoInventory,
				Detail:    stageErr.Error(),
			}
			if applyErr := rec.Apply(applyCtx, j); applyErr != nil {
				log.From(applyCtx).Warn("an incompatible carried-over session could not be updated",
					"session", p.SessionID, "error", applyErr)
				continue
			}
			permanentPruned[p.SessionID] = struct{}{}
			if p.PaneID != "" && p.Cause != content.CauseNoInventory {
				pass.NotifyLedgerReconciled(applyCtx, p.PaneID)
			}
			continue
		}
		if stageErr, ok := stageOutcome.nonVault[p.SessionID]; ok {
			cause := causeFor(stageErr)
			j := content.SessionJudgement{
				SessionID: p.SessionID,
				Verdict:   content.VerdictUnknown,
				Cause:     cause,
				Detail:    stageErr.Error(),
			}
			if applyErr := rec.Apply(applyCtx, j); applyErr != nil {
				log.From(applyCtx).Warn("a carried-over session could not be updated",
					"session", p.SessionID, "error", applyErr)
				continue
			}
			if p.PaneID != "" && p.Cause != cause {
				pass.NotifyLedgerReconciled(applyCtx, p.PaneID)
			}
		}
	}
	if passCtx.Err() != nil {
		// Distinguish parent app cancellation from this pass expiring its
		// end-to-end budget (nocx-6ouza): only a cancelled parent context ends
		// the retry loop.
		return permanentPruned, ctx.Err() == nil
	}
	for _, p := range pending {
		if passCtx.Err() != nil {
			return permanentPruned, ctx.Err() == nil
		}
		if isLocalBinding(p) || hasMatchingInventory(inventories, p) {
			reconciledAny = true
			reconcilePendingSession(passCtx, rec, p, invs, pass, logger)
		}
	}
	if reconciledAny {
		sweepStaleRecordings(passCtx, rec, retention, logger)
	}
	return permanentPruned, ctx.Err() == nil
}

func (a *App) vaultSealedAttemptTimeout() time.Duration {
	if a.vaultState != nil && a.vaultState.State() == vault.StateUnsealed {
		return readoptAttemptTimeout
	}
	return vaultSealedRetryAttempt
}

// pruneResolvedVaultSealedIDs removes checked IDs from a.vaultSealedIDs only
// when the store confirms they are no longer unresolved (absent/dropped from
// Pending or confirmed live with SessionExists=true), plus any IDs explicitly
// confirmed permanently incompatible in this pass (nocx-6ouza, nocx-xzi2t). It
// never prunes by inventory.Owns, which describes id-space ownership rather than
// a confirmed verdict for a specific session.
func (a *App) pruneResolvedVaultSealedIDs(ctx context.Context, checked, permanent map[string]struct{}) {
	if len(permanent) > 0 {
		a.vaultRetryMu.Lock()
		for id := range permanent {
			delete(a.vaultSealedIDs, id)
			delete(a.vaultRetryQueued, id)
		}
		a.vaultRetryMu.Unlock()
	}
	if len(checked) == 0 || a.sessionReconciler == nil {
		return
	}
	pending, err := a.sessionReconciler.Pending(ctx)
	if err != nil {
		return
	}
	unresolved := make(map[string]struct{}, len(pending))
	for _, p := range pending {
		if !p.SessionExists {
			unresolved[p.SessionID] = struct{}{}
		}
	}
	a.vaultRetryMu.Lock()
	for id := range checked {
		if _, stillUnresolved := unresolved[id]; !stillUnresolved {
			delete(a.vaultSealedIDs, id)
		}
	}
	a.vaultRetryMu.Unlock()
}

func (a *App) newVaultRetryPass(timeout time.Duration) *readoptPass {
	pass := &readoptPass{
		registry: a.helperRegistry, routes: a.sessionRoutes, adopter: a.vaultRetryAdopter,
		timeout: timeout, stageAttemptCtx: a.vaultRetryStageAttemptCtx,
	}
	if a.localHelper != nil {
		pass.local = a.localHelper
	}
	if a.Transport != nil {
		if pass.adopter == nil {
			pass.adopter = a.Transport
		}
		pass.publishScreen = a.Transport.PublishScreenFrame
		pass.publishEffect = a.Transport.PublishSessionEffect
		pass.blockRows = a.Transport
	}
	return pass
}

// startVaultSealedRetry arms the startup polling budget and launches the single
// vault-sealed reconciliation worker if it is not already running.
func (a *App) startVaultSealedRetry(ids map[string]struct{}, budget time.Duration) {
	if len(ids) == 0 {
		return
	}
	a.vaultRetryMu.Lock()
	ctx := a.vaultRetryCtx
	if ctx == nil || ctx.Err() != nil {
		a.vaultRetryMu.Unlock()
		return
	}
	if a.vaultSealedIDs == nil {
		a.vaultSealedIDs = make(map[string]struct{}, len(ids))
	}
	for id := range ids {
		a.vaultSealedIDs[id] = struct{}{}
	}
	a.vaultRetryStartupActive = true
	a.vaultRetryStartupDeadline = time.Now().Add(budget)
	startWorker := !a.vaultRetryRunning
	if startWorker {
		a.vaultRetryRunning = true
	}
	a.vaultRetryMu.Unlock()
	if startWorker {
		go a.runVaultSealedReconcileWorker(ctx)
	}
}

// triggerVaultSealedReconcile enqueues a bounded reconciliation pass for
// matching pending CauseVaultSealed sessions once the vault unseals or a live
// helper connection to a host is established (nocx-6ouza). All passes — both
// the startup poll and event-triggered passes — run through one serialized
// worker so registry.pendingReadopts has a single owner.
func (a *App) triggerVaultSealedReconcile(host string) {
	a.vaultRetryMu.Lock()
	ctx := a.vaultRetryCtx
	if ctx == nil || ctx.Err() != nil || a.sessionReconciler == nil || a.helperRegistry == nil {
		a.vaultRetryMu.Unlock()
		return
	}
	tracked := make(map[string]struct{}, len(a.vaultSealedIDs))
	for id := range a.vaultSealedIDs {
		tracked[id] = struct{}{}
	}
	a.vaultRetryMu.Unlock()

	pending, err := a.sessionReconciler.Pending(ctx)
	if err != nil {
		return
	}
	targetIDs := make(map[string]struct{})
	for _, p := range pending {
		if host != "" && p.Host != host {
			continue
		}
		_, wasTracked := tracked[p.SessionID]
		if p.Cause == content.CauseVaultSealed || wasTracked {
			targetIDs[p.SessionID] = struct{}{}
		}
	}
	if len(targetIDs) == 0 {
		return
	}

	a.vaultRetryMu.Lock()
	if a.vaultRetryCtx == nil || a.vaultRetryCtx.Err() != nil {
		a.vaultRetryMu.Unlock()
		return
	}
	if a.vaultSealedIDs == nil {
		a.vaultSealedIDs = make(map[string]struct{}, len(targetIDs))
	}
	if a.vaultRetryQueued == nil {
		a.vaultRetryQueued = make(map[string]struct{}, len(targetIDs))
	}
	for id := range targetIDs {
		a.vaultSealedIDs[id] = struct{}{}
		a.vaultRetryQueued[id] = struct{}{}
	}
	wake := a.vaultRetryWake
	startWorker := !a.vaultRetryRunning
	if startWorker {
		a.vaultRetryRunning = true
	}
	a.vaultRetryMu.Unlock()

	if wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	if startWorker {
		go a.runVaultSealedReconcileWorker(ctx)
	}
}

// runVaultSealedReconcileWorker is the single serialized owner of all
// vault-sealed reconciliation passes (startup polling and event-triggered
// passes) and of helperRegistry.pendingReadopts.
func (a *App) runVaultSealedReconcileWorker(ctx context.Context) {
	exitedCleanly := false
	defer func() {
		if exitedCleanly {
			return
		}
		a.vaultRetryMu.Lock()
		a.vaultRetryRunning = false
		a.vaultRetryMu.Unlock()
	}()

	for {
		a.vaultRetryMu.Lock()
		if ctx.Err() != nil {
			a.vaultRetryRunning = false
			exitedCleanly = true
			a.vaultRetryMu.Unlock()
			return
		}

		var targets map[string]struct{}
		var isEventPass bool
		var passDeadline time.Time
		now := time.Now()

		if len(a.vaultRetryQueued) > 0 {
			targets = a.vaultRetryQueued
			a.vaultRetryQueued = nil
			isEventPass = true
			passDeadline = now.Add(vaultSealedPassBudget)
		} else if a.vaultRetryStartupActive {
			if len(a.vaultSealedIDs) == 0 || !now.Before(a.vaultRetryStartupDeadline) {
				a.vaultRetryStartupActive = false
				a.vaultRetryRunning = false
				exitedCleanly = true
				a.vaultRetryMu.Unlock()
				return
			}
			targets = make(map[string]struct{}, len(a.vaultSealedIDs))
			for id := range a.vaultSealedIDs {
				targets[id] = struct{}{}
			}
			passDeadline = now.Add(vaultSealedPassBudget)
			if a.vaultRetryStartupDeadline.Before(passDeadline) {
				passDeadline = a.vaultRetryStartupDeadline
			}
		} else {
			a.vaultRetryRunning = false
			exitedCleanly = true
			a.vaultRetryMu.Unlock()
			return
		}
		wake := a.vaultRetryWake
		a.vaultRetryMu.Unlock()

		attemptStart := time.Now()
		attemptTimeout := a.vaultSealedAttemptTimeout()
		if isEventPass {
			attemptTimeout = readoptAttemptTimeout
		}
		pass := a.newVaultRetryPass(attemptTimeout)
		passCtx, cancelPass := context.WithDeadline(ctx, passDeadline)
		permanent, ok := retryVaultSealedPass(passCtx, a.sessionReconciler, targets, a.helperRegistry, pass,
			content.DefaultUnreconciledRetention, a.slogger)
		cancelPass()
		if !ok && ctx.Err() != nil {
			continue
		}
		a.pruneResolvedVaultSealedIDs(ctx, targets, permanent)

		if isEventPass {
			continue
		}

		a.vaultRetryMu.Lock()
		if len(a.vaultRetryQueued) > 0 {
			a.vaultRetryMu.Unlock()
			continue
		}
		if len(a.vaultSealedIDs) == 0 || !time.Now().Before(a.vaultRetryStartupDeadline) {
			a.vaultRetryStartupActive = false
			a.vaultRetryMu.Unlock()
			continue
		}
		untilDeadline := time.Until(a.vaultRetryStartupDeadline)
		a.vaultRetryMu.Unlock()

		wait := vaultSealedRetryAttempt - time.Since(attemptStart)
		if wait > untilDeadline {
			wait = untilDeadline
		}
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-wake:
				timer.Stop()
			case <-timer.C:
			}
		}
	}
}

// localHelperArtifacts is the artifact source Start installs the local
// generation from: the embedded binaries, unless a test said it may not write
// one into the home it is running under.
func localHelperArtifacts(opt optionSet) deploy.ArtifactSource {
	if opt.noLocalHelper {
		return nil
	}
	if opt.helperArtifacts != nil {
		return opt.helperArtifacts
	}
	return helperartifacts.DefaultSource
}

// installLocalHelper is step 6 of the local-helper design's start order: the
// current generation is installed if it is absent. This machine is an entry in
// the helper inventory like any other (L1), so it gets the same installer the
// remote path gets, from the same embedded artifact, keyed by the same content
// hash — the filesystem is simply the transport (L2). No consent is asked and
// none is owed: the binary arrives with the app, under the account already
// running it, and asking a person for permission to run part of the program
// they just started is theatre (L3, ADR-0057).
//
// It installs and it does not START anything: a daemon is begun by the first
// caller that reaches for the endpoint, and nothing reaches for it until local
// panes are opened through the helper (nocx-ie23r.3).
//
// A failure is still not a refused start: the backend must serve whatever
// happens to one machine's helper, and a refused start would take every other
// machine down with it. But a local pane DOES depend on this install now, and
// the refusal that answers for it EXISTS. So the failure is RECORDED here
// rather than announced — a person who has not asked for a terminal is not
// interrupted by a daemon they cannot act on — and it is raised AT THE ACT by
// nocx-ie23r.4 (L4): the person opening a pane is told what failed, why and
// what to do.
//
// It costs 34 ms on a cold home and 3 ms on a warm one, measured on Linux with
// the 4.2 MB artifact this build embeds — the warm cost being the verification
// read the completeness check makes. That answers §6's second open question:
// first-run latency is not felt, so the install stays here rather than moving
// in front of the window.
func (a *App) installLocalHelper(ctx context.Context, home string) {
	if a.helperArtifacts == nil {
		return
	}
	installed, err := helperlocal.Install(ctx, a.helperArtifacts, home)
	if err != nil {
		a.Logger.Warn("helper: the local generation is not installed", "error", err)
		// The refusal is raised at the ACT and not here (ADR-0057): a person
		// who has not asked for a terminal has not been harmed, and a startup
		// toast about a daemon is noise they cannot act on. So the failure is
		// RECORDED rather than announced, and the pane they do open is told
		// what broke, why and what to do (nocx-ie23r.4).
		if a.localHelper != nil {
			a.localHelper.installFailed(err)
		}
		return
	}
	a.Logger.Info("helper: the local generation is installed",
		"generation", string(installed.Generation), "binary", installed.Binary)
	// The install and the open route agree on ONE generation and ONE home,
	// because they are told them together. A route that resolved the home
	// itself would be a second answer to "where does this machine's helper
	// live", and the two would agree until somebody moved HOME.
	if a.localHelper != nil {
		a.localHelper.installedLocalGeneration(installed)
	}
	sweep, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	helperlocal.RetireStale(sweep, home, installed)
}

// SetLocalToolSocketPath tells this machine's local helper opener where THIS
// backend's tool endpoint is, so a local pane it starts can reach the worker
// tools nocx-rowqt built (nocx-2tesu).
//
// It is called LATER than every other Set* in this file and later than
// Start: whether this backend is running a tool endpoint at all is decided
// outside internal/app, by cmd/nocx-server's composition root, which starts
// the endpoint only after Start returns (it needs a.ToolAuthorizer and
// a.ToolDispatcher, which Start is what populates) and only when both are
// non-nil. So the caller is cmd/nocx-server, after it has that answer —
// never New, never Start.
//
// path is the endpoint's own SocketPath(), asked of it rather than
// recomputed: internal/toolendpoint is the one owner of the socket's name
// (AD-8), and an empty path is the honest answer when there is no endpoint
// to ask — see localHelperOpener.toolSocketPath's own doc for why that is a
// real state a pane must carry faithfully, not an unset default.
func (a *App) SetLocalToolSocketPath(path string) {
	if a.localHelper != nil {
		a.localHelper.setToolSocketPath(path)
	}
}

func (a *App) Shutdown(ctx context.Context) {
	a.Logger.Info("shutting down application")
	// First, before any session is closed: no lifecycle frame is applied
	// from here on (lifecycleCursor.applyFrame).
	if a.lifecycleStopping != nil {
		a.lifecycleStopping.Store(true)
	}
	a.vaultRetryMu.Lock()
	cancelVaultRetry := a.vaultRetryCancel
	a.vaultRetryMu.Unlock()
	if cancelVaultRetry != nil {
		cancelVaultRetry()
	}
	if a.helperRegistry != nil {
		a.helperRegistry.discardAllReadoptHelpers()
	}
	if a.sudoTicketDir != "" {
		defer func() { _ = os.Remove(a.sudoTicketDir) }()
	}
	if err := a.Transport.Stop(ctx); err != nil {
		a.Logger.Error("transport shutdown error", "error", err)
	}
	// After the transport, so no window can still be framing a page: closed
	// before Stop, a bootstrap that slipped through during the stop would hand
	// the window a URL whose port is already shut.
	if a.panelSource != nil {
		if err := a.panelSource.Close(); err != nil {
			a.Logger.Error("server panel shutdown error", "error", err)
		}
	}
	if a.assistantAgent != nil {
		if err := a.assistantAgent.Close(ctx); err != nil {
			a.Logger.Error("assistant shutdown error", "error", err)
		}
	}
	if a.claudeAgent != nil {
		if err := a.claudeAgent.Close(ctx); err != nil {
			a.Logger.Error("claude assistant shutdown error", "error", err)
		}
	}
	if a.codexAgent != nil {
		if err := a.codexAgent.Close(ctx); err != nil {
			a.Logger.Error("codex assistant shutdown error", "error", err)
		}
	}
	if a.ompAgent != nil {
		if err := a.ompAgent.Close(ctx); err != nil {
			a.Logger.Error("omp assistant shutdown error", "error", err)
		}
	}
	// After the transport, so no pane can still be opening. The daemon and
	// every session on it survive this — closing the connection is this
	// coordinator leaving, not the sessions ending.
	if a.toolSurfaceCloser != nil {
		a.toolSurfaceCloser.Close()
	}
	// The far helper's clients ride the local helper's connection, so they
	// close before it does.
	if a.farHelpers != nil {
		a.farHelpers.Close()
	}
	if a.localHelper != nil {
		a.localHelper.close()
	}
	// After the transport, so nothing is still writing a note.
	if a.noteCloser != nil {
		if err := a.noteCloser.Close(); err != nil {
			a.Logger.Error("notes database shutdown error", "error", err)
		}
	}
	// After the transport, so nothing is still asking the vault for secrets.
	// This seals it as well as stopping its timer: leaving the root key in a
	// live heap on the way out would undo the reason the seal exists.
	if a.vaultCloser != nil {
		a.vaultCloser.Close()
	}
	// Discovery cadence last: every lease is released and every timer
	// stopped, so no probe can outlive the process.
	if a.discoverySched != nil {
		_ = a.discoverySched.Close()
	}
	// The checkout sweep's cadence (nocx-xn63t.1.6) stops beside the other
	// background owners: no daily pass may wake after the stores it reads
	// are gone.
	if a.stopCheckoutSweep != nil {
		a.stopCheckoutSweep()
	}
	// The git environment resolution (nocx-6pz0) runs in the background
	// from factory construction; cancel it so no resolution child can
	// outlive the process.
	if a.gitFactory != nil {
		a.gitFactory.Stop()
	}
	// The process observer last of the background owners: nothing can ask
	// for a new watch once the transport and the sessions are gone.
	if a.procs != nil {
		_ = a.procs.Close()
	}
	// After transport recorders and other app-owned store users have stopped.
	if a.contentCloser != nil {
		if err := a.contentCloser.Close(); err != nil {
			a.Logger.Error("content database shutdown error", "error", err)
		}
	}
	// The UI-state document last of the writers: its debounce means the very
	// last drag of the session may still be pending, and Close is what turns
	// a clean quit into a write rather than a lost layout. After the
	// transport, so no renderer can still be setting a layout underneath it.
	if a.UIState != nil {
		if err := a.UIState.Close(); err != nil {
			a.Logger.Error("ui state shutdown error", "error", err)
		}
	}
	a.Logger.Info("application stopped")
	// Close the log file last, after the final line: the stable copy of
	// the log must not lose the stop record to a shutdown ordering. And a
	// line logged AFTER this by a goroutine this Shutdown did not wait for
	// is refused by the writer and dropped — Close is terminal
	// (nocx-atpw5.1.45) — so nothing puts the file back on disk once the
	// process has said it stopped.
	if a.logFile != nil {
		_ = a.logFile.Close()
	}
}

// proberAdapter answers transport.Prober through THIS MACHINE'S HELPER and
// transport.HostKeyTruster through this process's own ssh client, and the split
// between the two fields is the whole of what it is.
//
// A probe is a DIAL, and dials are the helper's (the owner's invariant of
// 2026-09-13, plan §3): sshOverHelper asks it, the helper authenticates with
// material the coordinator hands over the reverse channel, and the verdict on a
// host key the helper has never seen comes back here to be decided from this
// process's known_hosts. What is NOT the helper's is the WRITE: accepting a key
// is a change to ~/.ssh/known_hosts, that file is this process's, and the
// helper links no knownhosts at all (a forbidden import in the artifact
// deployed to somebody else's host). So the two methods of one wiring point
// have two owners, named here rather than blurred.
type proberAdapter struct {
	helper *sshOverHelper
	client *ssh.RealClient
}

func (a *proberAdapter) ProbeWithResult(ctx context.Context, host string, cfg *ssh.ConnectConfig) (string, error) {
	return a.helper.ProbeWithResult(ctx, host, cfg)
}

func (a *proberAdapter) TrustHostKey(ctx context.Context, addr string, key []byte) (string, error) {
	return a.client.TrustHostKey(addr, key)
}

// FingerprintsFor is connections.hostMode's known_hosts read (ADR-727g63tr
// decision 1): the connection editor names a saved connection, the transport
// resolves it as an open does, and this answers which keys this machine's
// known_hosts holds for the resolved destination. It dials nothing.
func (a *proberAdapter) FingerprintsFor(ctx context.Context, host string, cfg *ssh.ConnectConfig) ([]string, error) {
	return a.client.KnownHostsFingerprintsFor(ctx, host, cfg)
}

// remoteLauncherAdapter adapts shellintegration.RemoteLauncher to
// ssh.RemoteLauncher (nocx-ei04). internal/ssh and internal/shellintegration
// declare their own identically-named ShellKind, LaunchOptions and
// RefusalReason on purpose — internal/ssh must not depend on shellintegration
// — and Go interface satisfaction needs identical named types, so the
// composition root translates between the two declarations at wiring time.
// Reasons map explicitly; a value the ssh vocabulary does not know degrades
// to ssh.ReasonUnknown, a distinct "integration did not happen, and I cannot
// say why", never to ssh.ReasonNone — the product renders ReasonNone as
// "integration succeeded", which is how a soft degrade becomes invisible
// (AGENTS.md). The original tripwire for an unmapped reason was a panic; a
// crash in the composition root of a terminal backend is the most extreme
// violation of ADR-0004's fail-open invariant, so the tripwire shouts into
// the log and hands the caller a usable plain-shell fallback instead.
type remoteLauncherAdapter struct {
	inner  shellintegration.RemoteLauncher
	logger log.Logger
	// reportBootstrapOutcome carries the bootstrap's terminal outcome, as a
	// product reason, to the session integration axis. Keyed by the lifecycle
	// LANE, which is the addressing the transport already uses to route this
	// session's facts (RegisterLifecycleLane), so no second registry is
	// created for one more fact.
	//
	// Without it the outcome was a log line and nothing else: a refused
	// bootstrap left the axis in `starting` until some other detector — a
	// hello bound, a process observation — concluded it with a vaguer word,
	// or in the remote case with nothing at all. Nil leaves the outcome in
	// the log, which is the safe direction and the state before P5.
	reportBootstrapOutcome func(lane string, reason ssh.RefusalReason)
}

func (a *remoteLauncherAdapter) StartCommand(shell ssh.ShellKind, opts ssh.LaunchOptions) (string, ssh.RefusalReason, bool) {
	cmd, reason, ok := a.inner.StartCommand(
		shellintegration.ShellKind(shell),
		shellintegration.LaunchOptions{
			SessionID: opts.SessionID,
			Enhanced:  opts.Enhanced,
			// The lifecycle channel (ADR-0024 decision 2 "Over SSH"): the
			// port becomes NOCX_LIFECYCLE_PORT and the capability the
			// rcfile's @CAP@. Empty when no channel was established — the
			// session is conventional and the launch carries nothing.
			Capability:    opts.Capability,
			Recovery:      opts.Recovery,
			Lane:          opts.Lane,
			Domain:        opts.Domain,
			Epoch:         opts.Epoch,
			LifecyclePort: opts.LifecyclePort,
			// The stage-1 digest the carrier commits to. Empty until the
			// frame sender exists (design §12, P2).
			StageDigest: opts.StageDigest,
		},
	)
	if !ok {
		return "", a.mapRefusalReason(reason), false
	}
	// Accepted: the pinned contract says ok=true means the shell was
	// integrated, so the reason must be the empty "no refusal" value. A
	// launcher that accepts while claiming a refusal contradicts itself; the
	// ssh layer would drop the reason on an accept, so decline instead — the
	// claimed reason stays visible on the product and the session falls back
	// to a plain shell (ADR-0004:60) — and shout the contradiction into the
	// log rather than killing the backend with a panic.
	if reason != shellintegration.ReasonNone {
		a.logger.Error("shellintegration launcher accepted while naming a refusal reason; treating as a decline",
			"reason", reason, "shell", shell, "session_id", opts.SessionID)
		return "", a.mapRefusalReason(reason), false
	}
	return cmd, ssh.ReasonNone, true
}

// mapRefusalReason translates a shellintegration refusal into the ssh
// vocabulary. The switch is exhaustive over the declared set on purpose: the
// production launcher only ever returns these three, so the default arm is a
// tripwire for the next reason added to one package and forgotten in the
// other. It degrades to the distinct ssh.ReasonUnknown — never a silent
// ssh.ReasonNone — and shouts, keeping the tripwire while failing open
// (ADR-0004:60) instead of crashing the terminal.
func (a *remoteLauncherAdapter) mapRefusalReason(r shellintegration.RefusalReason) ssh.RefusalReason {
	switch r {
	case shellintegration.ReasonNone:
		return ssh.ReasonNone
	case shellintegration.ReasonUnsupportedShell:
		return ssh.ReasonUnsupportedShell
	case shellintegration.ReasonUnsupportedFishStartup:
		return ssh.ReasonUnsupportedFishStartup
	case shellintegration.ReasonNoSecureTemp:
		return ssh.ReasonNoSecureTemp
	default:
		a.logger.Error("shellintegration launcher returned unmapped refusal reason; add it to remoteLauncherAdapter",
			"reason", r)
		return ssh.ReasonUnknown
	}
}

// Prepare is remoteLauncherAdapter's other half: the frames the command's
// loader reads (design §12, P2). It lives on the same adapter as StartCommand
// because the two are one delivery — the command commits to the digest of the
// stage-1 frame, so a second component building the frames could disagree with
// the one building the command, and the far side would refuse a stage-1 that
// was perfectly valid.
//
// The gap it used to carry is closed. A bootstrap OUTCOME is more precise than
// ssh.RefusalReason could carry, so every one of the twenty-one outcomes
// reached the product as ssh.ReasonUnknown — "integration did not happen and
// the backend cannot say why" — with the precise answer only in a log. That is
// a soft degrade the UI contradicts. The vocabulary now has one member per
// outcome, spelled identically, and mapBootstrapOutcome below is the exhaustive
// switch that keeps the two tables from drifting apart silently.
//
// The secret is NOT built here. It is built inside the run, after frame 1 has
// been verified, the receiver has announced itself and the publish has reached
// a terminal outcome — design §6.1's steps 3, 4 and 5, the last two behind the
// MintGate this returns.
func (a *remoteLauncherAdapter) Prepare(shell ssh.ShellKind, opts ssh.LaunchOptions) (string, ssh.BootstrapRun, ssh.BootstrapGate, bool) {
	if opts.Capability != "" && (opts.LifecyclePort < 1 || opts.LifecyclePort > 65535) {
		a.logger.Error("shellintegration: capability supplied without a valid lifecycle port; the session runs a plain shell",
			"session_id", opts.SessionID, "port", opts.LifecyclePort)
		return "", nil, nil, false
	}
	sopts := shellintegration.LaunchOptions{
		SessionID:     opts.SessionID,
		Enhanced:      opts.Enhanced,
		Capability:    opts.Capability,
		Recovery:      opts.Recovery,
		Lane:          opts.Lane,
		Domain:        opts.Domain,
		Epoch:         opts.Epoch,
		LifecyclePort: opts.LifecyclePort,
	}
	stage, err := shellintegration.Stage1Frame(shellintegration.ShellKind(shell), sopts)
	if err != nil {
		// Fail closed and say so: no stage-1 means no carrier, and the
		// session opens a plain shell rather than one that blocks on a
		// frame nobody will send.
		a.logger.Error("shellintegration: stage-1 could not be rendered; the session runs a plain shell",
			"shell", shell, "session_id", opts.SessionID, "error", err)
		return "", nil, nil, false
	}
	gate := shellintegration.NewMintGate()
	// The publish's own error, kept so the §6.4 subsystem row can be
	// reported as its cause rather than as its symptom. It is written once,
	// by the ssh side, before the gate opens, and read once, after the
	// bootstrap has finished — the gate is the happens-before between them.
	publishFailure := &atomic.Pointer[error]{}
	plan := shellintegration.BootstrapPlan{Stage1: stage}
	// §6.1 steps 4 and 5, on EVERY path and not only the one with something
	// to mint: frame 2 is not delivered until the lifecycle receiver has
	// answered and the publish has reached a terminal outcome. Step 8 — the
	// far side re-proving the generation as it now stands — follows frame 2
	// whether it carried the pair or a refusal, so a session with no
	// lifecycle channel needs this barrier for exactly the reason a session
	// with one does. It was inside the `Capability != ""` arm below, and
	// that is what left a refused forward racing its own publish.
	//
	// The wait is bounded by T, and it has to be bounded here rather than
	// left to the session's own context: a publish that never settles would
	// otherwise hold the frame — and the session in `starting` — for the
	// life of the tab, which §7 forbids outright.
	plan.Ordered = func(ctx context.Context) error {
		wctx, cancel := context.WithTimeout(ctx, shellintegration.PublishDeadline)
		defer cancel()
		_, gerr := gate.Await(wctx)
		return gerr
	}
	if opts.Capability != "" {
		// The bearer itself. By the time this runs the barrier above has
		// returned without an error, so both facts are in; what is left is
		// the mint, and an error here still means the far side gets a
		// NON-SECRET refusal rather than a secret we then discard.
		plan.Secret = shellintegration.SecretFunc(func(context.Context) ([]byte, error) {
			return shellintegration.SecretFrame(sopts)
		})
	}
	run := func(ctx context.Context, stream ssh.BootstrapStream) ssh.RefusalReason {
		// The two BootstrapStream declarations have identical method
		// sets, so the ssh value satisfies the shellintegration
		// interface directly — the translation is in the types, not in
		// an object that copies bytes between them.
		outcome := shellintegration.DeliverBootstrap(ctx, a.logger, stream, plan)
		// The publish's own failure joins the outcome here, in the one
		// function that answers "which reason does the product hear" for
		// BOTH paths. The gate is the happens-before between the two: the
		// pointer is written by the ssh side before the gate opens, and read
		// here only after the bootstrap that waited on it has finished.
		var publishErr error
		if perr := publishFailure.Load(); perr != nil {
			publishErr = *perr
		}
		reason := bootstrapProductReason(a.logger, outcome, publishErr)
		if reason != ssh.ReasonNone {
			a.logger.Warn("shell bootstrap refused",
				"outcome", string(outcome), "reason", string(reason), "session_id", opts.SessionID)
		}
		// The fence's confidentiality interval, backend side, closes here
		// on the copy this attempt holds — refusal, timeout AND after a
		// SUCCESSFUL bootstrap alike (§5.3, assertion 11). The kernel's own
		// expected value is a DIFFERENT copy and deliberately outlives this
		// one: it is what validates a recovery acknowledgement, so closing
		// the authority interval is not what destroys it and the two must
		// not be conflated.
		sopts.Capability = ""
		sopts.Recovery = ""
		if a.reportBootstrapOutcome != nil {
			a.reportBootstrapOutcome(opts.Lane, reason)
		}
		return reason
	}
	return shellintegration.StageDigest(stage), run, gateAdapter{g: gate, publishErr: publishFailure}, true
}

// gateAdapter is the composition root doing what it is for: the ssh side
// produces §6.1's two facts and shellintegration.MintGate consumes them, and
// neither package may import the other. Four lines rather than a second
// vocabulary for one concept (AD-8).
//
// The publish OUTCOME does not cross: all four of §6.1's terminal outcomes
// open the gate, because a failed publish is not a refusal — the far side may
// still accept a generation installed earlier, and it is the owner of that
// question. What crosses is the error, and only so a diagnosis can name it.
type gateAdapter struct {
	g          *shellintegration.MintGate
	publishErr *atomic.Pointer[error]
}

func (a gateAdapter) ReceiverReady()                { a.g.ReceiverReady() }
func (a gateAdapter) ReceiverUnavailable(err error) { a.g.ReceiverUnavailable(err) }

func (a gateAdapter) PublishSettled(err error) {
	if a.publishErr != nil {
		a.publishErr.Store(&err)
	}
	if err != nil {
		a.g.PublishSettled(shellintegration.PublishFailed)
		return
	}
	a.g.PublishSettled(shellintegration.PublishCommitted)
}

// mapBootstrapOutcome turns the bootstrap's closed outcome set into the
// product vocabulary. The switch is exhaustive on purpose and the default arm
// is a tripwire: an outcome added to shellintegration and forgotten here is a
// loud log and ssh.ReasonUnknown, never a silent ReasonNone.
//
// The two vocabularies are spelled identically, which makes this look like a
// cast and is exactly why it is not one. A cast would accept a member that
// exists on one side and not the other and put an undeclared string on the
// wire, past a contract whose whole point is that the enum is closed
// (AGENTS.md rule 5). The switch cannot: a new outcome fails
// TestBootstrapOutcomes_EachHasAProductReason instead.
func mapBootstrapOutcome(lg log.Logger, o shellintegration.Outcome) ssh.RefusalReason {
	switch o {
	case shellintegration.OutcomeBootstrapAccepted:
		return ssh.ReasonNone
	case shellintegration.OutcomeLoaderTermiosUnavailable:
		return ssh.ReasonLoaderTermiosUnavailable
	case shellintegration.OutcomeBootstrapInterrupted:
		return ssh.ReasonBootstrapInterrupted
	case shellintegration.OutcomeBootstrapProtocol:
		return ssh.ReasonBootstrapProtocol
	case shellintegration.OutcomeStageTooLarge:
		return ssh.ReasonStageTooLarge
	case shellintegration.OutcomeNoSecureTemp:
		return ssh.ReasonNoSecureTemp
	case shellintegration.OutcomeStageDigestUnavailable:
		return ssh.ReasonStageDigestUnavailable
	case shellintegration.OutcomeStageDigestMismatch:
		return ssh.ReasonStageDigestMismatch
	case shellintegration.OutcomeStageFDUnavailable:
		return ssh.ReasonStageFDUnavailable
	case shellintegration.OutcomeStageSourceFailed:
		return ssh.ReasonStageSourceFailed
	case shellintegration.OutcomeSecretTooLarge:
		return ssh.ReasonSecretTooLarge
	case shellintegration.OutcomeSecretMalformed:
		return ssh.ReasonSecretMalformed
	case shellintegration.OutcomeSecretNotForThisSession:
		return ssh.ReasonSecretNotForThisSession
	case shellintegration.OutcomeCapabilityFDUnavailable:
		return ssh.ReasonCapabilityFDUnavailable
	case shellintegration.OutcomeCapabilityUnlinkFailed:
		return ssh.ReasonCapabilityUnlinkFailed
	case shellintegration.OutcomeCapabilityWriteFailed:
		return ssh.ReasonCapabilityWriteFailed
	case shellintegration.OutcomeGenerationUnavailable:
		return ssh.ReasonGenerationUnavailable
	case shellintegration.OutcomeReceiverUnready:
		return ssh.ReasonReceiverUnready
	case shellintegration.OutcomeBootstrapTimeout:
		return ssh.ReasonBootstrapTimeout
	case shellintegration.OutcomeBootstrapOutOfOrder:
		return ssh.ReasonBootstrapOutOfOrder
	case shellintegration.OutcomeChannelUnavailable:
		return ssh.ReasonChannelUnavailable
	default:
		lg.Error("shellintegration returned an unmapped bootstrap outcome; add it to mapBootstrapOutcome",
			"outcome", string(o))
		return ssh.ReasonUnknown
	}
}

// bootstrapProductReason is the WHOLE of "which reason does the product hear
// for this bootstrap", and it is one function because there are two paths and
// there must not be two answers (AD-8).
//
// The saved path reaches it from remoteLauncherAdapter.Prepare's run; the
// typed path from typedDelivery. Both produce the same two inputs — the
// bootstrap's terminal outcome, and whether nocx's own publish failed — and
// §6.4's subsystem row is the rule that joins them: the far side answers
// generation-unavailable, which is TRUE and is the symptom; when the publish
// also failed, the half a user can act on is that nocx could not write a
// generation, so the cause is reported in place of the symptom. Only when BOTH
// are true — a far side that found nothing AND a publish that failed — is the
// substitution honest; a far side that finds nothing after a SUCCESSFUL
// publish is a different fault and keeps its own name.
func bootstrapProductReason(lg log.Logger, o shellintegration.Outcome, publishErr error) ssh.RefusalReason {
	reason := mapBootstrapOutcome(lg, o)
	if reason == ssh.ReasonGenerationUnavailable && publishErr != nil {
		lg.Warn("shellintegration: the far host has no generation and the publish failed; "+
			"reporting the cause rather than the symptom", "error", publishErr)
		return ssh.ReasonPublishUnavailable
	}
	return reason
}

// remoteLifecycleProvider implements ssh.RemoteLifecycle with the lifecycle
// kernel and the ssh client (ADR-0024 decision 2 "Over SSH"; bead
type remoteLifecycleProvider struct {
	// tunnels is the transport the far side's loopback listener is asked for
	// through: a `forward` on THIS MACHINE'S HELPER (nocx-50w7p.8). It was the
	// coordinator's own ssh client until the owner's invariant moved the dial
	// (plan §3), and the channel's semantics are unchanged — the lease still
	// resolves to a pooled connection per destination, and the shell's
	// connection back still arrives as a channel over it.
	tunnels sshTunnelLeaser
	kernel  lifecyclechannel.Kernel
	logger  log.Logger
	// reportLoss carries the remote adapter's §6.2 loss cause to the session
	// integration axis, keyed by the adapter's own lane. Wired at the
	// composition root once the server exists; nil reports nowhere, which is
	// the state before P5 and the reason a refused remote session used to sit
	// in `starting` forever.
	reportLoss lifecycleremote.LossReporter
	// transports records each remote adapter's transport kind and its
	// forwarded port so the child grant builder can compose the child's
	// launch (nocx-u7uh.11).
	transports *transportRegistry
	// registerLane binds the minted lane to the session that owns it
	// (RegisterLifecycleLane at the transport), so the published facts of
	// this remote domain route to the right subscriber. Wired at the
	// composition root once the server exists; nil leaves facts unrouted,
	// the safe direction.
	registerLane func(lane lifecycle.LaneID, sid string)
}

// Establish implements ssh.RemoteLifecycle.
func (p *remoteLifecycleProvider) Establish(ctx context.Context, host string, opts ...ssh.ConnectOption) (ssh.RemoteLifecycleLaunch, io.Closer, error) {
	tc, err := p.tunnels.TunnelConn(ctx, host, opts...)
	if err != nil {
		return ssh.RemoteLifecycleLaunch{}, nil, fmt.Errorf("lifecycle tunnel lease: %w", err)
	}
	// The product decisions land here, not in the adapter: how long a
	// shell may take to prove itself (the protocol constant) and how many
	// candidate connections the adapter serves at once — the same reason
	// the local path passes its hello timeout at the composition root.
	adapter, cfg, err := lifecycleremote.New(
		p.logger, p.kernel, tc,
		lifecycleremote.WithHelloTimeout(lifecycle.HelloTimeout),
		lifecycleremote.WithMaxCandidates(lifecycleremote.DefaultMaxCandidates),
		// §6.2's loss events, routed to the session integration axis. The
		// local path has had this since nocx-dvql and the remote path had
		// nothing: a remote session whose shell never spoke established no
		// domain, so no fact was published and no cause was reported, and
		// the axis stayed at `starting` for the life of the tab — which §7
		// forbids outright.
		lifecycleremote.WithLossReporter(p.reportLoss),
	)
	if err != nil {
		_ = tc.Close()
		return ssh.RemoteLifecycleLaunch{}, nil, err
	}
	if p.transports != nil {
		p.transports.register(adapter.TransportID(), transportKind{local: false, port: cfg.Port})
	}
	// The session id rides the connect options (ssh.WithSessionID); apply
	// them to a scratch config to read it back — the lane must be bound to
	// the session that will receive its facts, or the whole remote
	// lifecycle publication is dropped at the transport.
	scratch := &ssh.ConnectConfig{}
	for _, opt := range opts {
		opt(scratch)
	}
	if scratch.SessionID != "" && p.registerLane != nil {
		p.registerLane(cfg.Lane, scratch.SessionID)
	}
	return ssh.RemoteLifecycleLaunch{
		Lane:              string(cfg.Lane),
		Domain:            string(cfg.Domain),
		Epoch:             cfg.Epoch,
		Port:              cfg.Port,
		Capability:        cfg.Capability,
		Recovery:          cfg.Recovery,
		RecoveryEpisodeID: cfg.RecoveryEpisodeID,
	}, adapter, nil
}

// apiRouteLeaser turns the PROFILE an API-testing environment names into a
// lease on that profile's pooled SSH connection (design §6.5, §7.1). It is
// apisend.ConnectionLeaser, and it exists here rather than in that package
// because resolving a profile is the composition root's job: the sender
// knows about routes, not about credentials, jump routes or the profile
// store.
//
// Two things it deliberately does NOT do.
//
// It does not resolve the profile itself. connection.Resolver is the one
// owner of "what does this profile id mean", the same one a tab and a port
// forward go through — so a request routed through a connection is
// authorized by exactly the credential authorization a tab is, and reaches
// the same host through the same jump route.
//
// It does not take a connection of its own. ssh.RealClient.TunnelConn goes
// through acquirePooled, which SHARES when the resolved pool key matches and
// establishes one otherwise (AD-7, AD-4). So a send rides the connection a
// tab already has when the key matches, and authenticates anew when it does
// not — a route names a destination, not a window, and the design says so in
// as many words rather than promising a particular live session.
//
// The lease is not released here. apisend's route holds it for as long as
// the connection lives and takes a fresh one when it dies; releasing it
// after one send would drop a pool reference other tabs and forwards are
// counting on, and would cost every send a new authentication.
type apiRouteLeaser struct {
	// tunnels leases the connection a routed send rides: a direct-tcpip
	// channel on THIS MACHINE'S HELPER (nocx-50w7p.8), resolved and
	// authorized by this process before the helper is asked. It was
	// *ssh.RealClient until the dial moved (plan §3), and the lease is still
	// pool-keyed by the resolved destination, so a send through a connection
	// reaches the same host through the same connection a tab does.
	tunnels sshTunnelLeaser

	// mu guards the resolver, which is set after construction. The
	// transport's own resolverHolder has the same shape for the same
	// reason: the value is read per call, never captured, so a lease taken
	// before SetProfileResolver refuses by name instead of dereferencing
	// nil.
	mu       sync.RWMutex
	resolver transport.ProfileResolver
}

func (l *apiRouteLeaser) setResolver(r transport.ProfileResolver) {
	l.mu.Lock()
	l.resolver = r
	l.mu.Unlock()
}

// LeaseForProfile implements apisend.ConnectionLeaser.
func (l *apiRouteLeaser) LeaseForProfile(ctx context.Context, profileID string) (ssh.TunnelConn, error) {
	l.mu.RLock()
	resolver := l.resolver
	l.mu.RUnlock()
	if resolver == nil {
		return nil, fmt.Errorf("no profile resolver is wired, so connection %s cannot be resolved", profileID)
	}
	host, cfg, err := resolver.Resolve(profileID)
	if err != nil {
		// Resolving reads the stored secret, so a sealed vault surfaces
		// here — and the sender wraps this into its own named refusal, so
		// the reason reaches a surface that can offer the unlock prompt.
		return nil, fmt.Errorf("resolve connection %s: %w", profileID, err)
	}
	if cfg == nil {
		return nil, fmt.Errorf("connection %s resolved to no configuration", profileID)
	}
	// The WHOLE resolved config rides one option, exactly as a forward's
	// does (ws_tunnel.go): credentials, jump route and authorized endpoints
	// together, so the lease is resolved and authorized like a tab and the
	// helper holds one pooled connection per resolved destination (AD-4).
	return l.tunnels.TunnelConn(ctx, host, func(dst *ssh.ConnectConfig) { *dst = *cfg })
}

// apiSecretMaterial is the composition root's join between the capability's
// reference grammar and the credential package's stanced read.
//
// IT EXISTS RATHER THAN THE CAPABILITY HOLDING THE RESOLVER because a
// capability may not (nocx-o3606): an operation-stance read blocks until a
// person answers the vault's unlock, and vault.unseal needs the lane an
// operation holds. The transport calls the reference pass after its operation
// has released that lane, and by then this adapter may block for as long as
// the dialog takes.
//
// THE STANCE IS AN OPERATION, deliberately. Report() would never raise the
// prompt, so a sealed vault would turn a perfectly good request into an
// unresolved reference and tell the person their collection was wrong. The
// reason is what the vault's own dialog shows.
type apiSecretMaterial struct{ resolver credential.Resolver }

func (m apiSecretMaterial) Material(ctx context.Context, id credential.SecretID) (credential.Secret, error) {
	if m.resolver == nil {
		return credential.Secret{}, vault.ErrVaultSealed
	}
	return m.resolver.Resolve(ctx, id, credential.Operation("send an API request"))
}
