package app

// The composition root's half of internal/farhelper: the remote seams it
// declares (probe, install, dial), the connection source it reads, and the
// D25 closer that has to run beside the far helper's own clients.
//
// # Why the seams take a RESOLVED destination
//
// Every other adapter in this file starts from host + []ssh.ConnectOption and
// resolves the destination itself. A connection, however, is known to the
// coordinator by its id and by the destination the helper already resolved and
// dialled; resolving it again would be a second answer to "which address is
// this" and, on a route with a jump host, a second walk of the same hops.
// So farhelper's seams carry proto.SSHDestination, and the adapters here send
// it to the local helper unchanged — the same destination the pane's own
// channel uses, which is what makes the helper's pool hand them one
// authenticated connection.
//
// # What is deliberately absent
//
// No ssh client, no dial and no resolution happens here: the local helper owns
// the dial (ADR-0057). This file only shapes what farhelper asked for into the
// helper ops that already exist, and classifies what comes back into
// farhelper's typed reasons.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/consent"
	"github.com/shady2k/nocx/internal/helper/deploy"
	helperartifacts "github.com/shady2k/nocx/internal/helper/deploy/artifacts"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostconn"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/operation/catalog"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/version"
)

// farHelperProbe asks the far host what it is over a probe lease on the
// destination the connection already names.
type farHelperProbe struct {
	local  *localHelperOpener
	source deploy.ArtifactSource
}

func (p *farHelperProbe) Probe(ctx context.Context, target farhelper.Target) (farhelper.Platform, error) {
	helper, err := p.local.probeHelper(ctx)
	if err != nil {
		return farhelper.Platform{}, err
	}
	lease, err := helper.AcquireProbeLease(ctx, proto.LeaseParams{
		HostKeyFingerprint: target.HostKeyFingerprint,
		Destination:        target.Destination,
		AcceptOnTrust:      false,
	})
	if err != nil {
		return farhelper.Platform{}, classifyFarHelperRefusal(err)
	}
	defer func() { _ = lease.Close() }()
	platform, err := deploy.Probe(ctx, probeExec{&platformLease{
		helperProbeLease: &helperProbeLease{lease: lease},
		host:             target.Destination.Host,
	}})
	if err != nil {
		return farhelper.Platform{}, classifyFarHelperRefusal(err)
	}
	if p.source != nil {
		if _, _, aerr := p.source.Artifact(platform); aerr != nil {
			return farhelper.Platform{}, fmt.Errorf("%w: %v", farhelper.ErrUnsupportedPlatform, aerr)
		}
	}
	return farhelper.Platform{GOOS: platform.GOOS, GOARCH: platform.GOARCH}, nil
}

// farHelperInstall writes the artifact over an install channel on the same
// destination and reports the directory and the build hash.
type farHelperInstall struct {
	local    *localHelperOpener
	over     farInstallChannels
	source   deploy.ArtifactSource
	installs *consent.InstallStore
}

// farInstallChannels is the resolved-destination install channel the adapter needs.
type farInstallChannels interface {
	openInstallFor(context.Context, proto.OpenChannelParams) (ssh.HelperInstallConn, error)
}

func (h *sshOverHelper) openInstallFor(ctx context.Context, params proto.OpenChannelParams) (ssh.HelperInstallConn, error) {
	stream, err := h.openChannelFor(ctx, params)
	if err != nil {
		return nil, err
	}
	conn, err := ssh.NewHelperInstallConn(ctx, stream)
	if err != nil {
		_ = stream.Close()
		return nil, fmt.Errorf("install channel: %w", err)
	}
	return conn, nil
}

func (i *farHelperInstall) Find(ctx context.Context, target farhelper.Target, platform farhelper.Platform) (farhelper.Installed, bool, error) {
	conn, err := i.over.openInstallFor(ctx, proto.OpenChannelParams{
		HostKeyFingerprint: target.HostKeyFingerprint,
		Destination:        target.Destination,
		Kind:               proto.ChannelSFTP,
		AcceptOnTrust:      false,
	})
	if err != nil {
		return farhelper.Installed{}, false, classifyFarHelperRefusal(err)
	}
	defer func() { _ = conn.Close() }()
	home, err := conn.Home()
	if err != nil {
		return farhelper.Installed{}, false, fmt.Errorf("remote home: %w", err)
	}
	binary, hash, found, err := deploy.Find(ctx, installFS{conn}, i.source, home, deploy.Platform{GOOS: platform.GOOS, GOARCH: platform.GOARCH})
	if err != nil {
		return farhelper.Installed{}, false, classifyFarHelperRefusal(err)
	}
	if !found {
		return farhelper.Installed{}, false, nil
	}
	if err := i.sweepRetired(ctx, conn, target, home); err != nil {
		return farhelper.Installed{}, false, err
	}
	installed := farHelperArtifact(binary, hash)
	if err := i.record(target, installed); err != nil {
		return farhelper.Installed{}, false, err
	}
	return installed, true, nil
}

func (i *farHelperInstall) Install(ctx context.Context, target farhelper.Target, platform farhelper.Platform, progress farhelper.InstallProgress) (farhelper.Installed, error) {
	// The row's account of the install crosses the deploy seam here, and only
	// here: farhelper deliberately does not import the package that writes the
	// artifact, so this adapter is where its two stages become deploy's.
	var deployProgress deploy.Progress
	if progress != nil {
		deployProgress = func(stage deploy.Stage, written, total int64) {
			progress(farhelper.InstallStage(stage), written, total)
		}
	}
	// An acknowledged SFTP open gives the install a channel to drain even
	// when the write itself was interrupted before it began.
	conn, err := i.over.openInstallFor(context.WithoutCancel(withoutOpenSSHTarget(ctx)), proto.OpenChannelParams{
		HostKeyFingerprint: target.HostKeyFingerprint,
		Destination:        target.Destination,
		Kind:               proto.ChannelSFTP,
		AcceptOnTrust:      false,
	})
	if err != nil {
		if errors.Is(err, helperclient.ErrLost) {
			return farhelper.Installed{}, errors.Join(farhelper.ErrUnconfirmedRemoteEffect, err)
		}
		return farhelper.Installed{}, classifyFarHelperRefusal(err)
	}
	defer func() { _ = conn.Close() }()
	if canceled := ctx.Err(); canceled != nil {
		return farhelper.Installed{}, canceled
	}
	home, err := conn.Home()
	if err != nil {
		return farhelper.Installed{}, fmt.Errorf("remote home: %w", err)
	}
	fs := installFS{conn}
	opts := []deploy.Option{deploy.WithBridgeLink(fs.Link)}
	var inflateUnconfirmed error
	if i.inflate(ctx, target, "") == nil {
		opts = append(opts, deploy.WithInflate(func(ctx context.Context, file string) error {
			inflateErr := i.inflate(ctx, target, file)
			if errors.Is(inflateErr, helperclient.ErrLost) {
				inflateUnconfirmed = errors.Join(farhelper.ErrUnconfirmedRemoteEffect, inflateErr)
			}
			return inflateErr
		}))
	}
	command, hash, err := deploy.Ensure(ctx, fs, i.source, home, deploy.Platform{
		GOOS: platform.GOOS, GOARCH: platform.GOARCH,
	}, deployProgress, opts...)
	if inflateUnconfirmed != nil {
		return farhelper.Installed{}, inflateUnconfirmed
	}
	if err != nil {
		return farhelper.Installed{}, classifyFarHelperRefusal(err)
	}
	if err := i.sweepRetired(ctx, conn, target, home); err != nil {
		return farhelper.Installed{}, err
	}
	installed := farHelperArtifact(command, hash)
	if err := i.record(target, installed); err != nil {
		return farhelper.Installed{}, err
	}
	return installed, nil
}

func farHelperArtifact(binary, hash string) farhelper.Installed {
	release := version.Identity()
	if _, err := time.Parse(time.RFC3339, release.BuiltAt); err != nil {
		release = version.BuildIdentity{}
	}
	return farhelper.Installed{Dir: path.Dir(binary), Generation: hash, Release: release}
}

func (i *farHelperInstall) sweepRetired(ctx context.Context, conn ssh.HelperInstallConn, target farhelper.Target, home string) error {
	if _, err := deploy.Prune(ctx, installFS{conn}, home, "", nil, func(dir string) error {
		return i.installs.Remove(target.HostKeyFingerprint, dir)
	}); err != nil {
		return fmt.Errorf("sweep retired helper installations: %w", err)
	}
	return nil
}

func destinationIdentity(dest proto.SSHDestination) string {
	return ssh.IdentityKey(&ssh.HostConfig{
		User:     dest.User,
		HostName: dest.Host,
		Port:     dest.Port,
	})
}

// record keeps the footprint surface's durable observation beside the remote
// success. A failed observation is an error, not an untracked success.
func (i *farHelperInstall) record(target farhelper.Target, installed farhelper.Installed) error {
	if err := i.installs.Record(consent.Install{
		Fingerprint: target.HostKeyFingerprint,
		Identity:    destinationIdentity(target.Destination),
		Path:        installed.Dir,
		Hash:        installed.Generation,
		InstalledAt: time.Now().UTC(),
	}); err != nil {
		return fmt.Errorf("record helper footprint: %w", err)
	}
	return nil
}

// inflate is the install's one optimisation seam: the host's own gzip over the
// artifact. Every failure is reported to the caller, whose answer is the plain
// upload the install already has.
func (i *farHelperInstall) inflate(ctx context.Context, target farhelper.Target, file string) error {
	helper, err := i.local.probeHelper(ctx)
	if err != nil {
		return err
	}
	lease, err := helper.AcquireProbeLease(ctx, proto.LeaseParams{
		HostKeyFingerprint: target.HostKeyFingerprint,
		Destination:        target.Destination,
		AcceptOnTrust:      false,
	})
	if err != nil {
		return err
	}
	defer func() { _ = lease.Close() }()
	// This command writes the inflated file. A request withdrawal is not
	// evidence that gzip exited; let the actual process result settle.
	if file != "" {
		ctx = context.WithoutCancel(withoutOpenSSHTarget(ctx))
	}
	result, err := lease.Inflate(ctx, file)
	if err != nil {
		return err
	}
	if result.ExitStatus != 0 {
		return fmt.Errorf("gzip exited %d", result.ExitStatus)
	}
	return nil
}

// farHelperDial opens a lane to the installed helper on the connection's own
// destination and completes the hello.
type farHelperDial struct {
	reverse *helperclient.ReverseRegistry
	over    *sshOverHelper
	log     *slog.Logger
}

func (d *farHelperDial) ResolveSpawn(ctx context.Context, target farhelper.Target, candidate farhelper.Installed) (farhelper.Installed, error) {
	openCtx, cancel := context.WithTimeout(context.WithoutCancel(withoutOpenSSHTarget(ctx)), farHelperAnswerTimeout)
	defer cancel()
	lane, err := d.over.openLaneFor(openCtx, proto.LaneParams{
		HostKeyFingerprint: target.HostKeyFingerprint,
		Destination:        target.Destination,
		Machine:            proto.Machine{Dir: candidate.Dir},
		Generation:         endpoint.SpawnLookup,
	})
	if err != nil {
		if errors.Is(err, helperclient.ErrLost) || errors.Is(err, context.DeadlineExceeded) {
			return farhelper.Installed{}, errors.Join(farhelper.ErrUnconfirmedRemoteEffect, err)
		}
		return farhelper.Installed{}, classifyFarHelperRefusal(err)
	}
	stop := context.AfterFunc(ctx, func() { _ = lane.Close() })
	bounded := context.AfterFunc(openCtx, func() { _ = lane.Close() })
	defer stop()
	defer bounded()
	defer func() { _ = lane.Close() }()

	if err := json.NewEncoder(lane.Stdin()).Encode(candidate.Release); err != nil {
		return farhelper.Installed{}, fmt.Errorf("send the supplying release to the selected host: %w", err)
	}
	var selected endpoint.GenerationSelection
	decodeErr := json.NewDecoder(io.LimitReader(lane.Stdout(), 2048)).Decode(&selected)
	if decodeErr != nil && !errors.Is(decodeErr, io.EOF) {
		return farhelper.Installed{}, fmt.Errorf("read the selected remote helper: %w", decodeErr)
	}
	status, waitErr := lane.Wait()
	if waitErr != nil {
		return farhelper.Installed{}, fmt.Errorf("resolve the selected remote helper: %w", waitErr)
	}
	if status != 0 {
		return farhelper.Installed{}, fmt.Errorf("resolve the selected remote helper: exit status %d", status)
	}
	if decodeErr != nil {
		return farhelper.Installed{}, fmt.Errorf("read the selected remote helper: %w", decodeErr)
	}
	hash := string(selected.Generation)
	if digest, err := hex.DecodeString(hash); err != nil || len(digest) != 32 || hash != strings.ToLower(hash) || selected.Generation == endpoint.SpawnLookup {
		return farhelper.Installed{}, errors.New("the selected remote helper returned an invalid digest")
	}
	prefix, ok := strings.CutSuffix(candidate.Dir, candidate.Generation)
	if !ok || !deploy.IsGenerationDir(prefix+hash) {
		return farhelper.Installed{}, errors.New("the selected remote helper has no canonical install directory")
	}
	return farhelper.Installed{Dir: prefix + hash, Generation: hash, Release: selected.Release}, nil
}

func (d *farHelperDial) Dial(ctx context.Context, target farhelper.Target, installed farhelper.Installed) (*helperclient.Client, error) {
	dialCtx := ctx
	if target.ConnectionID != "" {
		// A withdrawn ssh.lane call can still have opened a bridge on the helper.
		// FreezeFor bounds the caller's wait for background work without mistaking
		// an abandoned request for proof of no remote work.
		dialCtx = context.WithoutCancel(withoutOpenSSHTarget(ctx))
	}
	lane, err := d.over.openLaneFor(dialCtx, proto.LaneParams{
		HostKeyFingerprint: target.HostKeyFingerprint,
		Destination:        target.Destination,
		Machine:            proto.Machine{Dir: installed.Dir},
		Generation:         proto.GenerationID(installed.Generation),
	})
	if err != nil {
		if errors.Is(err, helperclient.ErrLost) {
			return nil, errors.Join(farhelper.ErrUnconfirmedRemoteEffect, err)
		}
		return nil, classifyFarHelperRefusal(err)
	}
	peer, err := helperclient.Dial(dialCtx, helperclient.Config{Exec: lane, ExpectHash: installed.Generation, Log: d.log, Reverse: d.reverse})
	if err != nil {
		if closeErr := helperclient.CloseLaneConfirmed(dialCtx, lane); closeErr != nil {
			return nil, errors.Join(farhelper.ErrUnconfirmedRemoteEffect, closeErr)
		}
		return nil, classifyFarHelperDial(err)
	}
	// An uninstall probe checks a recorded generation, not a live connection.
	if target.ConnectionID != "" && ctx.Err() == nil {
		d.reportStrandedTemporaries(ctx, target, peer)
	}
	return peer, nil
}

// reportStrandedTemporaries asks a freshly dialled helper what an earlier
// generation of it could not clean up, and warns about each temporary.
//
// The question is asked HERE — right after the hello, on the lane that will
// carry the pane's own requests — because the answer is about this host's disk
// and this coordinator is the one party that will tell the person about it. The
// helper's start-up sweep has already tried to remove every one of these; what
// comes back is the set it could not, with the operating system's reason.
//
// A helper that does not answer does NOT fail the dial, and that asymmetry is
// deliberate: `unknown_service` and `unknown_op` are how a generation older
// than this app says it has no journal to report — a fact about the install,
// not about the connection, and one a pane must not be refused over. Neither is
// a transport failure disguised: a lost lane fails the dial below it, where the
// error belongs.
func (d *farHelperDial) reportStrandedTemporaries(ctx context.Context, target farhelper.Target, peer *helperclient.Client) {
	var inventory proto.FSInventoryResult
	if err := peer.Call(ctx, proto.ServiceFS, proto.OpInventory, proto.FSInventoryParams{}, &inventory); err != nil {
		nocxlog.From(ctx).Debug("far helper: the write-session inventory was not answered",
			"host", target.Destination.Host, "connection_id", target.ConnectionID, "error", err)
		return
	}
	for _, temporary := range inventory.Stranded {
		// A WARNING, not an informational line: this is a file this product left
		// in a directory somebody owns, it is not going away by itself, and the
		// reason is what says what would have to change before it can.
		nocxlog.From(ctx).Warn("far helper: a write session left a temporary file behind",
			"host", target.Destination.Host,
			"connection_id", target.ConnectionID,
			"path", temporary.Path,
			"reason", temporary.Reason)
	}
}

// classifyFarHelperRefusal maps the refusals the helper already speaks onto
// farhelper's own closed set. Everything it does not know keeps its own error,
// and farhelper's install-failed is the honest bucket for it.
func classifyFarHelperRefusal(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, deploy.ErrUnsupportedPlatform),
		errors.Is(err, helperartifacts.ErrArtifactsNotBuilt):
		return fmt.Errorf("%w: %v", farhelper.ErrUnsupportedPlatform, err)
	case errors.Is(err, helperclient.ErrExecForbidden):
		return fmt.Errorf("%w: %v", farhelper.ErrExecForbidden, err)
	case errors.Is(err, helperclient.ErrVersionMismatch), errors.Is(err, helperclient.ErrHashMismatch):
		return fmt.Errorf("%w: %v", farhelper.ErrVersionMismatch, err)
	}
	return err
}

// classifyFarHelperDial is classifyFarHelperRefusal plus the handshake states
// only a dial can answer. The background axis reports these as exec refusals;
// uninstall still needs to distinguish a bridge that confirms no helper is serving.
func classifyFarHelperDial(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, helperclient.ErrNotOurHelper),
		errors.Is(err, helperclient.ErrSentinelTimeout),
		errors.Is(err, helperclient.ErrHelperNotServing):
		return fmt.Errorf("%w: %w", farhelper.ErrExecForbidden, err)
	}
	return classifyFarHelperRefusal(err)
}

// openChannelFor opens one channel on a resolved destination. It is openChannel
// without the resolution: the caller already holds the destination the
// connection was dialled with.
func (h *sshOverHelper) openChannelFor(ctx context.Context, params proto.OpenChannelParams) (*helperclient.ChannelStream, error) {
	local, _, err := h.local.connect(ctx)
	if err != nil {
		return nil, err
	}
	stream, err := local.OpenChannel(ctx, params)
	if err != nil {
		return nil, h.translateChannel(params.Kind, params.Destination.Host, err)
	}
	return stream, nil
}

// openLaneFor opens the exec lane a remote helper's bridge rides, on a
// destination the caller already resolved.
func (h *sshOverHelper) openLaneFor(ctx context.Context, params proto.LaneParams) (helperclient.HelperConn, error) {
	local, _, err := h.local.connect(ctx)
	if err != nil {
		return nil, err
	}
	lane, err := local.OpenLane(ctx, params)
	if err != nil {
		return nil, h.translate(params.Destination.Host, err)
	}
	return lane, nil
}

// farHelperConnections is the ConnectionSource farhelper reads. Its entries are
// the local helper's connection table: the `connections` answer names every
// connection the helper's supervisors hold — a tunnel, a probe lease or the far
// helper's own lane included — with the destination and the host key its link
// was verified against, and the connection-state stream keeps those entries
// current. What of that table is worth deciding about is this adapter's half;
// the helper's answer is unfiltered (see farHelperDecidable).
//
// # Why the table is the source, and what a pane's bind still adds
//
// A coordinator that restarts knows nothing, and the connections its panes
// never bound are exactly the ones a per-pane subscription could never show
// it (design §5.10, scenario 7). So the table is read from the helper (Sync)
// rather than rebuilt from what this process saw. A pane's bind still runs
// first for a connection that has not dialled: it names the destination and
// the pin the open was built with, which the helper's table cannot have until
// something acquires the connection.
//
// # Generation and Shells are the helper's, not this adapter's
//
// The helper reports which LINK an observation is about (hostconn's Facts
// carries the same generation, on the wire since protocol 30), so a decision's
// fence is the transport's own number rather than a local count of
// transitions: a reconnect under a stall and a replaced link are no longer the
// same event here either. ShellReady reports an accepted shell channel on
// that link, not the count of provisional or routed shell holds.
//
// # A helper that restarted is a new epoch
//
// The sequence and generation numbers belong to one helper PROCESS (the
// hello's instance id), and a replacement daemon starts them over. Observations
// from an instance this cache has not seen are therefore applied with a fresh
// fence, and the entries of the replaced instance are announced as ended: the
// helper that held them is gone, and a decision that kept riding its client
// would serve a dead transport.
type farHelperConnections struct {
	mu       sync.Mutex
	conns    map[string]farhelper.Connection
	pending  map[string]proto.ConnectionStateEvent
	watchers map[uint64]func(farhelper.Connection)
	next     uint64
	// instance is the helper process the cached sequences were observed from,
	// as the hello named it. Empty until the first observation.
	instance string
}

// farHelperTable is the one question this adapter asks the local helper: every
// connection it holds, and the subscription that keeps answering. The helper
// client is the implementation; the pair is an interface so the adapter is
// testable without a daemon.
type farHelperTable interface {
	Connections(ctx context.Context) ([]proto.ConnectionSummary, error)
	InstanceID() string
}

// Sync adopts the helper's whole connection table.
//
// IT IS THE TABLE and not a delta: the answer replaces what the cache holds
// for a helper this coordinator has not seen before, so a restart builds
// entries for connections no pane of this process ever bound. The instance is
// adopted BEFORE the request is made, so an observation the new helper sends
// while this read is in flight is folded into the new epoch rather than
// discarded with the old one.
//
// WHAT IT DOES NOT UNFOLD is the table's dead half: a record in `ended` or
// `failed`, and one that never had a link (generation zero), is not a
// connection the far helper can act on, and the helper keeps its supervisors
// for the life of the daemon. See farHelperDecidable.
func (f *farHelperConnections) Sync(ctx context.Context, table farHelperTable, observe func(string, proto.ConnectionStateEvent)) error {
	if table == nil {
		return nil
	}
	f.adoptInstance(table.InstanceID())
	summaries, err := table.Connections(ctx)
	if err != nil {
		return err
	}
	if observe != nil {
		for _, summary := range summaries {
			observe(table.InstanceID(), summary.Connection)
		}
	}
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.acceptInstance(table.InstanceID()) {
		return nil
	}
	for _, summary := range summaries {
		f.foldLocked(summary.Connection, summary.Destination, summary.HostKeyFingerprint)
	}
	return nil
}

// adoptInstance makes instance the helper process this cache reads, and ends
// the entries of the one it replaces.
//
// THE ENTRIES END BECAUSE NOTHING THEY SAID IS ABOUT THE NEW PROCESS: its
// supervisors and their sequence numbers begin again, so a fence built on the
// old numbers would refuse every observation for ever, and a client a decision
// is still riding rides a transport that died with the helper. An entry that
// the new helper also holds comes back from Sync with a current observation,
// and a fresh decision.
//
// It is called before the table is read, not after, so an observation the new
// helper sends while the read is in flight is folded into the epoch it belongs
// to instead of being discarded with the old one.
func (f *farHelperConnections) adoptInstance(instance string) {
	if f == nil || instance == "" {
		return
	}
	f.mu.Lock()
	if f.instance == instance {
		f.mu.Unlock()
		return
	}
	first := f.instance == ""
	f.instance = instance
	if first {
		f.mu.Unlock()
		return
	}
	dropped := f.conns
	f.conns = make(map[string]farhelper.Connection)
	f.pending = make(map[string]proto.ConnectionStateEvent)
	watchers := f.snapshotLocked()
	defer f.mu.Unlock()
	for _, c := range dropped {
		c.State = hostconn.Ended
		for _, fn := range watchers {
			fn(c)
		}
	}
}

// acceptInstance reports whether an observation from instance may be applied:
// the first instance is adopted, one this cache has already replaced is
// refused. The epoch is opened explicitly — by adoptInstance, on the client the
// opener handed out — rather than by whichever frame arrives next, so a
// replaced helper's last queued event cannot take the cache back.
// The caller holds mu.
func (f *farHelperConnections) acceptInstance(instance string) bool {
	if instance == "" {
		return true
	}
	if f.instance == "" {
		f.instance = instance
		return true
	}
	return f.instance == instance
}

func newFarHelperConnections() *farHelperConnections {
	return &farHelperConnections{
		conns:    make(map[string]farhelper.Connection),
		pending:  make(map[string]proto.ConnectionStateEvent),
		watchers: make(map[uint64]func(farhelper.Connection)),
	}
}

func (f *farHelperConnections) List() []farhelper.Connection {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]farhelper.Connection, 0, len(f.conns))
	for _, c := range f.conns {
		out = append(out, c)
	}
	return out
}

// Watch callbacks run under mu and may run on the helper reader goroutine.
// They may only enqueue O(1) work and cancel contexts, never wait or re-enter.
func (f *farHelperConnections) Watch(fn func(farhelper.Connection)) (stop func()) {
	f.mu.Lock()
	f.next++
	id := f.next
	f.watchers[id] = fn
	f.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			delete(f.watchers, id)
			f.mu.Unlock()
		})
	}
}

// Observe records what a bind knows about a connection. A bind names the
// destination and the machine, and it carries no ordered state, so an
// observation of a connection the table already named keeps that connection's
// state, generation and counts: the bind is newer information about WHERE, and
// nothing at all about WHAT the transport is doing.
func (f *farHelperConnections) Observe(c farhelper.Connection) {
	if f == nil || c.ID == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if previous, known := f.conns[c.ID]; known {
		if c.Destination.Host != "" {
			previous.Destination = c.Destination
		}
		if c.HostKeyFingerprint != "" {
			previous.HostKeyFingerprint = c.HostKeyFingerprint
		}
		c = previous
	}
	f.conns[c.ID] = c
	if pending, ok := f.pending[c.ID]; ok {
		delete(f.pending, c.ID)
		if pending.Seq > c.Seq || c.Seq == 0 {
			f.foldLocked(pending, nil, "")
			return
		}
	}
	watchers := f.snapshotLocked()
	for _, fn := range watchers {
		fn(c)
	}
}

// Apply folds one connection-state notification into the cache.
//
// A notification carries no destination, so an unknown connection is retained
// only as a pending observation until the table or a pane's bind names where
// it dials. No decision is published without that destination.
func (f *farHelperConnections) Apply(source string, ev proto.ConnectionStateEvent) {
	if f == nil || ev.ConnectionID == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.acceptInstance(source) {
		return
	}
	f.foldLocked(ev, nil, "")
}

// foldLocked merges one observation — a table entry or a notification — into the
// cache. Both arrive in the same shape because the helper answers the table
// with the event it publishes (proto.ConnectionSummary), which is what lets
// one function own the fence, the generation and the shell count.
// It also delivers callbacks under mu, preserving observation order.
// Subscribers only enqueue work; they must never wait or re-enter this source.
func (f *farHelperConnections) foldLocked(ev proto.ConnectionStateEvent, destination *proto.SSHDestination, fingerprint string) {
	c, known := f.conns[ev.ConnectionID]
	if !known {
		if destination == nil {
			// Keep the sequence fence until a table or bind supplies the
			// destination. A subscription can precede its table response.
			if previous, ok := f.pending[ev.ConnectionID]; !ok || ev.Seq > previous.Seq {
				f.pending[ev.ConnectionID] = ev
			}
			return
		}
		if pending, ok := f.pending[ev.ConnectionID]; ok {
			if pending.Seq > ev.Seq {
				ev = pending
			}
		}
		if !farHelperDecidable(ev) {
			f.pending[ev.ConnectionID] = ev
			// The helper's table is every supervisor it has ever created and is
			// never pruned, so it carries connections that ended, ones whose
			// last link failed, and ones that never dialled. None of them is
			// unfolded: a dead host is not something to probe, and a connection
			// with no link cannot be decided about at all. A later table or
			// bind supplies the destination before a newer pending observation
			// can bring such a connection back.
			return
		}
		delete(f.pending, ev.ConnectionID)
		c = farhelper.Connection{ID: ev.ConnectionID}
	}
	if ev.Seq != 0 && c.Seq != 0 && ev.Seq <= c.Seq {
		return
	}
	if destination != nil {
		c.Destination = *destination
	}
	if fingerprint != "" {
		c.HostKeyFingerprint = fingerprint
	}
	c.Seq = ev.Seq
	c.Generation = ev.Generation
	c.State = farHelperKind(ev.State)
	c.Slow = ev.Slow
	c.ShellReady = ev.ShellReady
	f.conns[c.ID] = c
	watchers := f.snapshotLocked()
	for _, fn := range watchers {
		fn(c)
	}
}

func (f *farHelperConnections) snapshotLocked() []func(farhelper.Connection) {
	if len(f.watchers) == 0 {
		return nil
	}
	out := make([]func(farhelper.Connection), 0, len(f.watchers))
	for _, fn := range f.watchers {
		out = append(out, fn)
	}
	return out
}

// farHelperDecidable reports whether a connection the table reports is one the
// far helper may ever act on.
//
// TWO THINGS DISQUALIFY IT, and both are facts the table cannot hide by
// omission. A connection in `ended` or `failed` is a host not to probe: the
// helper keeps its supervisors for the life of the daemon, so a record of a
// link that is gone outlives it. Generation zero means no link has ever existed
// for the connection, which is what a supervisor created by a `connection` or a
// `disconnect` op looks like before anything dials — there is nothing to decide
// and nothing to write to. Anything else — opening, waiting for a person,
// connected, stalled, reconnecting — has a link to reason about.
func farHelperDecidable(ev proto.ConnectionStateEvent) bool {
	if ev.Generation == 0 {
		return false
	}
	switch farHelperKind(ev.State) {
	case hostconn.Ended, hostconn.Failed:
		return false
	}
	return true
}

// farHelperKind translates the wire's state name into hostconn's own kind. An
// unknown name is opening, the state every connection starts in; a name this
// build does not know cannot be allowed to look like a usable link.
func farHelperKind(state string) hostconn.Kind {
	switch state {
	case proto.ConnectionWaitingPerson:
		return hostconn.WaitingPerson
	case proto.ConnectionConnected:
		return hostconn.Connected
	case proto.ConnectionStalled:
		return hostconn.Stalled
	case proto.ConnectionReconnecting:
		return hostconn.Reconnecting
	case proto.ConnectionFailed:
		return hostconn.Failed
	case proto.ConnectionEnded:
		return hostconn.Ended
	default:
		return hostconn.Opening
	}
}

type connectionTableRead struct {
	done chan struct{}
	err  error
}

// adoptConnectionTable reads and subscribes once for each retained client.
// Waiters share the in-flight snapshot, and a transient refusal allows a later
// caller to retry. The far-helper decisions read the installed daemon's table.
func (o *localHelperOpener) adoptConnectionTable(ctx context.Context, c *helperclient.Client) error {
	o.mu.Lock()
	panes, far := o.paneConns, o.farConnections
	installed := o.client == c
	if !installed {
		far = nil
	}
	if panes == nil && far == nil {
		o.mu.Unlock()
		return nil
	}
	if read := o.tableReads[c]; read != nil {
		o.mu.Unlock()
		select {
		case <-read.done:
			return read.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	read := &connectionTableRead{done: make(chan struct{})}
	if o.tableReads == nil {
		o.tableReads = make(map[*helperclient.Client]*connectionTableRead)
	}
	o.tableReads[c] = read
	o.mu.Unlock()

	if installed && panes != nil {
		panes.SetHelperAxisInstance(c.InstanceID())
	}
	err := far.Sync(ctx, c, helperConnectionEvents(panes, nil))

	o.mu.Lock()
	read.err = err
	if err != nil && !helperAnswersNoSuchOp(err) {
		delete(o.tableReads, c)
	}
	close(read.done)
	o.mu.Unlock()
	if err != nil {
		nocxlog.From(ctx).Debug("ssh: the helper's connection table was not read", "error", err)
	}
	return err
}

// helperAnswersNoSuchOp reports whether a refusal is the helper saying it does
// not have the op, which is how a generation older than this app answers one
// it never knew.
func helperAnswersNoSuchOp(err error) bool {
	var refusal *helperclient.RefusalError
	return errors.As(err, &refusal) &&
		(refusal.Code == proto.ErrCodeUnknownOp || refusal.Code == proto.ErrCodeUnknownService)
}

// farHelperCloser holds both owners' admission gates from before the first
// inventory until the caller finishes the file and local store operation.
type farHelperCloser struct {
	far      *farhelper.Registry
	reg      *helperRegistry
	installs *consent.InstallStore
	probe    func(context.Context, string, transport.HelperUninstallRoute, consent.Install) (*helperclient.Client, error)
}

func (c farHelperCloser) CloseHelpersFor(ctx context.Context, fingerprint string, route transport.HelperUninstallRoute) (err error) {
	if err = c.reg.reserveHelperClose(fingerprint); err != nil {
		return err
	}
	farReserved := false
	defer func() {
		if err != nil {
			if farReserved {
				c.far.FinishFor(fingerprint, false)
			}
			c.reg.FinishHelpersFor(fingerprint)
		}
	}()
	peers, err := c.far.FreezeFor(ctx, fingerprint)
	if err != nil {
		return err
	}
	farReserved = true
	hosted, err := c.reg.helpersForClose(ctx, fingerprint)
	if err != nil {
		return err
	}
	peers = append(peers, hosted...)

	// The durable footprint can name a daemon left running across a restart.
	// A bridge to a known generation never starts it; an explicit "not
	// serving" is evidence of absence, not a transport error.
	var probes []*helperclient.Client
	defer func() {
		for _, peer := range probes {
			_ = peer.Close()
		}
	}()
	if c.installs != nil {
		for _, install := range c.installs.All() {
			if install.Fingerprint != fingerprint {
				continue
			}
			if c.probe == nil {
				return errors.New("cannot check the recorded helper generation")
			}
			peer, probeErr := c.probe(ctx, fingerprint, route, install)
			if errors.Is(probeErr, helperclient.ErrHelperNotServing) {
				continue
			}
			if probeErr != nil {
				return fmt.Errorf("check recorded helper generation %s: %w", install.Hash, probeErr)
			}
			probes = append(probes, peer)
		}
	}
	peers = append(peers, probes...)
	if err := closeFarHelperSessions(ctx, peers); err != nil {
		return err
	}
	if err := c.reg.closeHelpersConfirmed(ctx, fingerprint); err != nil {
		return err
	}
	if err := c.far.ConfirmClosedFor(ctx, fingerprint); err != nil {
		return err
	}
	for _, peer := range probes {
		if err := peer.CloseConfirmed(ctx); err != nil {
			return fmt.Errorf("confirm close of inventory lane: %w", err)
		}
	}
	return nil
}

func closeFarHelperSessions(ctx context.Context, peers []*helperclient.Client) error {
	type daemonKey struct{ instance, hash string }
	seen := make(map[daemonKey]bool)
	seenPeers := make(map[*helperclient.Client]bool)
	for _, peer := range peers {
		if seenPeers[peer] {
			continue
		}
		seenPeers[peer] = true
		id := daemonKey{peer.InstanceID(), peer.BuildHash()}
		if id.instance != "" && id.hash != "" {
			if seen[id] {
				continue
			}
			seen[id] = true
		}
		entries, err := peer.Sessions(ctx)
		if err != nil {
			return fmt.Errorf("list helper sessions: %w", err)
		}
		for _, entry := range entries {
			if entry.HostSessionID.Generation != id.hash {
				return fmt.Errorf("helper inventory returned session %s for an unexpected generation", entry.HostSessionID.Session)
			}
			if err := peer.CloseSession(ctx, entry.HostSessionID); err != nil {
				var refusal *helperclient.RefusalError
				if errors.As(err, &refusal) && refusal.Code == proto.ErrCodeNoSuchSession {
					continue // The same daemon confirms the session already ended.
				}
				return fmt.Errorf("close helper session %s: %w", entry.HostSessionID.Session, err)
			}
		}
	}
	return nil
}

func (c farHelperCloser) FinishHelpersFor(fingerprint string, installInvalidated bool) {
	c.far.FinishFor(fingerprint, installInvalidated)
	c.reg.FinishHelpersFor(fingerprint)
}

func (h *sshOverHelper) probeUninstallGeneration(ctx context.Context, fingerprint string, route transport.HelperUninstallRoute, install consent.Install) (*helperclient.Client, error) {
	if route.Host == "" {
		return nil, errors.New("no uninstall profile route")
	}
	target, err := h.resolve.ResolveTarget(ctx, route.Host, route.Options...)
	if err != nil {
		return nil, err
	}
	dest := ssh.WireDestination(target)
	if identity := destinationIdentity(dest); install.Identity != identity {
		return nil, fmt.Errorf("uninstall profile resolves to %s, not recorded route %s", identity, install.Identity)
	}
	return (&farHelperDial{over: h, log: h.log}).Dial(ctx, farhelper.Target{
		HostKeyFingerprint: fingerprint,
		Destination:        dest,
	}, farhelper.Installed{Dir: install.Path, Generation: install.Hash})
}

// paneHelperAxis adapts internal/farhelper's per-connection axis to the source
// panedriver declares. The direction is deliberate: panedriver must not import
// the party that decides the axis (design §5.10, "panedriver reads the axis
// through an interface it declares"), and the composition root is where the
// two neutral shapes meet (AD-8).
type paneHelperAxis struct {
	reg *farhelper.Registry
}

func (a paneHelperAxis) Axis(connectionID string) (panedriver.Helper, bool) {
	if a.reg == nil {
		return panedriver.Helper{}, false
	}
	status, ok := a.reg.Axis(connectionID)
	if !ok {
		return panedriver.Helper{}, false
	}
	return paneHelperOf(status), true
}

func (a paneHelperAxis) Watch(fn func(connectionID string, helper panedriver.Helper)) func() {
	if a.reg == nil {
		return func() {}
	}
	return a.reg.Watch(func(connectionID string, status farhelper.Status) {
		fn(connectionID, paneHelperOf(status))
	})
}

// Refresh is the one action the axis offers. The registry decides whether it
// applies — it redials only a helper it has installed — so this adapter adds
// no rule of its own.
func (a paneHelperAxis) Refresh(ctx context.Context, connectionID string) error {
	if a.reg == nil {
		return &farhelper.Unavailable{Reason: farhelper.ReasonConnection, Action: farhelper.ActionNone}
	}
	return a.reg.Refresh(ctx, connectionID)
}

func paneHelperOf(status farhelper.Status) panedriver.Helper {
	return panedriver.Helper{
		State:  panedriver.HelperState(status.State),
		Reason: string(status.Reason),
		Action: string(status.Action),
	}
}

// farHelperInstallRows is the composition root's half of the background
// row: farhelper knows the attempt, the machine and the stage, and this is
// where the catalogue's sentence and the wire's kind join them.
//
// THE TITLE IS READ FROM THE CATALOGUE, not written here: the declaration's
// waiting sentence is the one owner of that wording (ADR-8eej3e66 §1), and a
// second copy in the adapter would be the sentence that drifts when the
// catalogue's changes.
type farHelperInstallRows struct {
	rows *transport.OperationRows
}

func (p farHelperInstallRows) Started(row farhelper.InstallRow) {
	if p.rows != nil {
		p.rows.Started(installOperationRow(row))
	}
}

func (p farHelperInstallRows) Progress(row farhelper.InstallRow) {
	if p.rows != nil {
		p.rows.Progress(installOperationRow(row))
	}
}

func (p farHelperInstallRows) Ended(operationID string) {
	if p.rows != nil {
		p.rows.Ended(operationID)
	}
}

func installOperationRow(row farhelper.InstallRow) transport.OperationRow {
	return transport.OperationRow{
		OperationID: row.OperationID,
		Revision:    row.Revision,
		Kind:        transport.OperationKindInstall,
		Title:       catalog.OpInternalHelperInstall.Declaration().Waiting,
		Machine:     row.Machine,
		Stage:       string(row.Stage),
		Done:        row.Done,
		Total:       row.Total,
	}
}
