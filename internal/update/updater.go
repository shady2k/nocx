package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/version"
)

// ---------------------------------------------------------------------------
// ManifestFetcher — injected for testability
// ---------------------------------------------------------------------------

// ManifestFetcher fetches the signed release manifest from a remote source.
// The production implementation hits GitHub Releases; tests inject a fake.
type ManifestFetcher interface {
	Fetch(ctx context.Context) (FetchedManifest, error)
}

// FetchedManifest binds signed bytes to the channel selected before either HTTP
// request. A settings change affects the next check, never the one in flight.
type FetchedManifest struct {
	Body      []byte
	Signature []byte
	Channel   Channel
}

// ---------------------------------------------------------------------------
// UpdateInfo — the result of a successful Check
// ---------------------------------------------------------------------------

// UpdateInfo describes an available update. It is returned by [Updater.Check]
// after manifest verification, channel-aware build comparison, and artefact matching.
// The caller passes it to [Updater.Apply].
type UpdateInfo struct {
	Version string
	// NotesURL is the link the notice offers. Stable keeps the manifest's own
	// notes page; the nightly channel has no notes of its own, so it is the
	// commit range between the installed build and the offered one — or empty
	// when that range cannot be named (nocx-vh2hr.1.5).
	NotesURL string
	// Channel is the channel whose signed manifest offered this build. The
	// notice's words depend on it: a nightly of the version a person already
	// runs is still a different build, and saying so takes more than the
	// version (ADR-0097, ADR-79b6cy61, nocx-vh2hr.1.5).
	Channel string
	// Commit and BuiltAt are the OFFERED build's stamped identity, from the
	// verified manifest — what the notice names and what the nightly channel
	// compares. They are the only renderer-visible description of a build the
	// person does not have yet.
	Commit  string
	BuiltAt string
	// BuildNumber is the OFFERED build's number beside the version —
	// YYYYMMDDHHMM, derived from the signed builtAt by the one derivation
	// (version.BuildNumberOf). It is what the notice names on a nightly, where
	// the version alone would describe the build the person already runs
	// (nocx-vh2hr.1.5). Empty when the manifest carried no usable instant.
	BuildNumber string
	URL         string
	SHA256      string
	Size        int64
	// OfferID identifies the signed manifest, including the selected artifact's
	// digest and the protocol warning shown before apply.
	OfferID string
	// HelperProtocolImpact is matches, changes, or unknown for older manifests.
	HelperProtocolImpact string
}

// buildIdentity is the offered build as the journal records it.
func (i *UpdateInfo) buildIdentity() version.BuildIdentity {
	return version.BuildIdentity{Commit: i.Commit, BuiltAt: i.BuiltAt}
}

// ---------------------------------------------------------------------------
// Updater interface
// ---------------------------------------------------------------------------

// Updater is the platform-agnostic auto-update mechanism.
//
// It orchestrates the Platform seam, manifest verification, and the
// crash-consistency transaction (§7 of the distribution-and-updates design).
type Updater interface {
	// Check fetches the signed manifest, verifies it against the
	// keyring, compares semver (or a later distinct nightly build), and matches an artefact for the
	// current platform. It returns nil, nil when already current.
	Check(ctx context.Context) (*UpdateInfo, error)

	// Apply downloads and installs the update described by info
	// (which must have been returned by a previous Check call).
	Apply(ctx context.Context, info *UpdateInfo) error

	// Reconcile settles any transaction in flight from a previous
	// launch. Call at startup before Check or Apply.
	Reconcile(ctx context.Context) error

	// HoldForCoordinator preserves a pending update when a verified old
	// coordinator could neither be stopped nor serve the installed window.
	// This is recovery evidence, so it cannot certify the installed pair.
	HoldForCoordinator(ctx context.Context, runningVersion string) error

	// ReportHealthy signals that the frontend is running correctly.
	// This is the gate that prevents an auto-rollback after a
	// successful update. Must only be called after the initial tab's
	// renderer mounted and its PTY session opened.
	//
	// Health is a claim about a PAIR: it finalises only when the UI
	// making the claim and its serving coordinator match the installed
	// version and build identity (ADR-kct3t8h6). A compatible coordinator
	// from another build holds the update and suspends automatic rollback.
	ReportHealthy(ctx context.Context) error

	// State reports what is in flight for a window to tell a person
	// about. Read-only; call after [Updater.Reconcile] has settled the
	// launch, so a journal that reconciliation is about to clean up is
	// not read as pending work.
	State(ctx context.Context) UpdateState
}

// UpdateState is what a window can say out loud about an update
// transaction. It carries no remedy and takes no action: the words and the
// button are the update surface's; these are the facts underneath them.
type UpdateState struct {
	// Pending: a transaction is in flight — the exchange happened and
	// nothing has certified or rolled it back yet.
	Pending bool
	// Version is the version the pending update installs. "" when not
	// pending.
	Version string
	// HeldByOlderCoordinator reports that a coordinator from another build
	// survived takeover. Automatic rollback is suspended while the update
	// waits for the installed coordinator to certify with the window.
	HeldByOlderCoordinator bool
	// Downloading is true while an artefact body is arriving, and Downloaded
	// and Total are its bytes against the signed manifest's size. The notice
	// reads them as percent and size (nocx-vh2hr.1.15).
	Downloading bool
	Downloaded  int64
	Total       int64
}

// ---------------------------------------------------------------------------
// Concrete implementation
// ---------------------------------------------------------------------------

// UpdaterConfig holds the parameters for NewUpdater.
type UpdaterConfig struct {
	// Platform provides the OS-specific seam (darwin/linux impl).
	Platform Platform

	// Fetcher retrieves the signed manifest. Use NewGitHubManifestFetcher
	// for production; inject a fake for tests.
	Fetcher ManifestFetcher

	// Keyring is the set of trusted ed25519 public keys. Any key
	// in the keyring may sign the manifest.
	Keyring []ManifestKey

	// CurrentVersion is the version of the running build
	// (internal/version.Version).
	CurrentVersion string

	// InstallPath is the destination bundle, independent of the running copy.
	InstallPath string

	// StateDir holds the profile's update lock and transaction journal.
	StateDir string

	// Progress, when set, is called as the artefact's bytes arrive: how many
	// are on disk and how many the signed manifest declared. It is called from
	// the download goroutine and must not block; the window turns it into the
	// number a person reads (nocx-vh2hr.1.15).
	Progress func(done, total int64)

	// Coordinator answers which backend build is actually serving this
	// client. [Updater.ReportHealthy] refuses to finalise without it:
	// certifying an update means certifying a UI/server PAIR, and a
	// composition root that cannot name the backend cannot certify one
	// (see pair.go). The production implementation is the launcher's,
	// coordinator.LaunchProbe.
	Coordinator CoordinatorProbe

	// HelperRollback coordinates the local helper admission change with the
	// bundle exchange. Its plan is persisted before either bundle moves.
	HelperRollback HelperRollbackCoordinator

	// HTTPClient is used for artefact downloads. If nil, a
	// 30-second-timeout default is used.
	HTTPClient *http.Client

	// Logger receives structured operational logs.
	Logger log.Logger
}

// updater is the concrete [Updater].
type updater struct {
	platform       Platform
	fetcher        ManifestFetcher
	keyring        []ManifestKey
	currentVersion string
	currentBuild   version.BuildIdentity
	installPath    string
	stateDir       string
	coordinator    CoordinatorProbe
	helperRollback HelperRollbackCoordinator
	httpClient     *http.Client
	log            log.Logger
	lockPath       string // path to the flock file
	progress       func(done, total int64)
	stallOverride  time.Duration
	progressMu     sync.Mutex
	downloading    bool
	downloaded     int64
	downloadTotal  int64
}

// NewUpdater constructs a concrete Updater.
func NewUpdater(cfg UpdaterConfig) Updater {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = DownloadClient()
	}
	l := cfg.Logger
	if l == nil {
		l = log.NewSlogAdapter(nil) // uses slog.Default()
	}
	lockPath := filepath.Join(cfg.StateDir, ".nocx-update.lock")
	return &updater{
		platform:       cfg.Platform,
		fetcher:        cfg.Fetcher,
		keyring:        cfg.Keyring,
		currentVersion: cfg.CurrentVersion,
		currentBuild:   version.Identity(),
		installPath:    cfg.InstallPath,
		stateDir:       cfg.StateDir,
		coordinator:    cfg.Coordinator,
		helperRollback: cfg.HelperRollback,
		httpClient:     hc,
		log:            l,
		lockPath:       lockPath,
		progress:       cfg.Progress,
	}
}

// ---------------------------------------------------------------------------
// GitHub manifest fetcher (production)
// ---------------------------------------------------------------------------

// GitHubManifestFetcher fetches the signed manifest from GitHub Releases.
// Which release it follows is the CHANNEL (ADR-0097): stable — the default —
// rides the "latest" redirect, nightly rides the moving `nightly` prerelease
// tag. It makes two GET requests: one for manifest.json and one for
// manifest.json.sig, from whichever base the selected channel names.
type GitHubManifestFetcher struct {
	// BaseURL is the STABLE channel's base. The field stays settable so a
	// test can point the fetch at its own server; production gets the
	// constant.
	BaseURL string
	// NightlyBaseURL is the NIGHTLY channel's base, overridable for the
	// same reason.
	NightlyBaseURL string
	HTTPClient     *http.Client

	selected channelState
}

// NewGitHubManifestFetcher returns a fetcher pointed at the nocx releases,
// on the stable channel — the default every install keeps until the person
// opts into nightly.
//
// A nil client means "no client was chosen", not "no client exists": it
// falls back to the same 30-second-timeout default NewUpdater applies to
// its download client. One package, one rule for the same missing input —
// before nocx-1ebrs.36 the nil was stored instead and panicked on every
// check, because main.go (the one production caller) passes nil.
func NewGitHubManifestFetcher(client *http.Client) *GitHubManifestFetcher {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &GitHubManifestFetcher{
		BaseURL:        stableManifestBaseURL,
		NightlyBaseURL: nightlyManifestBaseURL,
		HTTPClient:     client,
	}
}

// SetChannel selects the manifest the NEXT fetch reads. Safe beside a check
// in flight; the one that is running keeps the channel it started with.
func (f *GitHubManifestFetcher) SetChannel(c Channel) { f.selected.set(c) }

func (f *GitHubManifestFetcher) Fetch(ctx context.Context) (FetchedManifest, error) {
	selected := f.selected.get()
	base := f.BaseURL
	if selected == ChannelNightly {
		base = f.NightlyBaseURL
	}
	body, err := f.get(ctx, base+"/manifest.json")
	if err != nil {
		return FetchedManifest{}, fmt.Errorf("fetch manifest: %w", err)
	}
	sig, err := f.get(ctx, base+"/manifest.json.sig")
	if err != nil {
		return FetchedManifest{}, fmt.Errorf("fetch manifest signature: %w", err)
	}
	return FetchedManifest{Body: body, Signature: sig, Channel: selected}, nil
}

func (f *GitHubManifestFetcher) get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected status %d from %s", resp.StatusCode, url)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MiB limit
	if err != nil {
		return nil, err
	}
	return b, nil
}

// ---------------------------------------------------------------------------
// Download helper with sha256 + size verification
// ---------------------------------------------------------------------------

// downloadVerified fetches url, writes to destPath, and verifies the
// declared sha256 and size against the downloaded bytes.
//
// IT RESUMES (nocx-vh2hr.1.15): a body that stops arriving, or a connection
// that drops mid-body, leaves what was written on disk and asks again with a
// Range request. The server's own `ETag` is sent back with `If-Range`, so a
// file that changed under us is re-downloaded rather than stitched into a
// corrupt whole, and a server that ignores Range (answering 200) restarts the
// transfer from zero. The declared SHA-256 is still the only acceptance: a
// resume that produced one wrong byte fails here.
//
// The mechanism itself is [DownloadFile], the same one a component install
// uses: a second resuming downloader would be a second set of answers to
// "what counts as a stall" and "what may be stitched together" (AD-8). This
// method adds only the updater's own state around it.
func (u *updater) downloadVerified(ctx context.Context, url, sha256Hex string, size int64, destPath string) error {
	u.recordProgress(0, size)
	defer u.endDownload()
	return DownloadFile(ctx, u.httpClient, url, sha256Hex, size, destPath, u.stallWindow(), u.recordProgress)
}

func isTruncated(err error) bool {
	// A body cut short by the server is io.ErrUnexpectedEOF (or a bare EOF
	// when nothing arrived). Anything else is a real fault.
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// progressReader reports the running total as bytes pass.
type progressReader struct {
	r      io.Reader
	done   int64
	total  int64
	report func(done, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.done += int64(n)
		if p.report != nil {
			p.report(p.done, p.total)
		}
	}
	return n, err
}

// recordProgress is the download's own progress state: the same numbers the
// optional callback carries, kept so a surface that asks LATER (the notice
// polls every tick and is rebuilt on every render) can still say where the
// transfer is. It is the ONLY writer of those fields, so the state a person
// sees and any callback cannot disagree.
func (u *updater) recordProgress(done, total int64) {
	u.progressMu.Lock()
	u.downloading, u.downloaded, u.downloadTotal = true, done, total
	u.progressMu.Unlock()
	if u.progress != nil {
		u.progress(done, total)
	}
}

func (u *updater) endDownload() {
	u.progressMu.Lock()
	u.downloading = false
	u.progressMu.Unlock()
}

// stallWindow is the silence this updater calls a stall: the build's default,
// or the shorter one a test states explicitly.
func (u *updater) stallWindow() time.Duration {
	if u.stallOverride > 0 {
		return u.stallOverride
	}
	return downloadStallTimeout
}
