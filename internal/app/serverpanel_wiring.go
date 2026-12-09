package app

// The bridge the panel's child talks to: two fixed `systemctl list-units`
// commands, executed on the connection the tab's session already holds.
//
// THE BRIDGE DECIDES NOTHING. Which command runs is fixed by
// internal/serverpanel (its two `BridgeCommand` values); this adapter only
// carries that argv out through the far helper and brings back the exit status
// and the text. A command line, a credential, a host selector or an elevation
// never crosses the socket, because none of them is representable here
// (ADR-727g63tr, ADR-5pfm5ste).

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/update"
)

// panelBridgeFactory answers with a bridge for ONE helper connection. The
// launcher asks for it at bootstrap, when the window has told us which session
// the panel belongs to.
type panelBridgeFactory struct {
	far *farhelper.Registry
	// local reaches THIS machine's helper. A local session's listing is the local
	// helper's job, and its id (discovery.LocalTargetID) is a discovery id the
	// far-helper registry has never heard of — handing it over would make every
	// local panel say `helper required` on a machine whose helper is running.
	local func(context.Context) (*helperclient.Client, error)
}

// For is the factory the launcher calls: one child, one connection.
func (f panelBridgeFactory) For(connectionID string) serverpanel.Bridge {
	if connectionID == discovery.LocalTargetID {
		return &localPanelBridge{open: f.local}
	}
	return &panelBridge{far: f.far, connectionID: connectionID}
}

// localPanelBridge runs the two fixed commands on this machine's helper, over
// the same client the rest of the coordinator uses.
type localPanelBridge struct {
	open func(context.Context) (*helperclient.Client, error)
}

func (b *localPanelBridge) Run(ctx context.Context, cmd serverpanel.BridgeCommand) (serverpanel.BridgeAnswer, error) {
	format, known := cmd.Format()
	if !known || b.open == nil {
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
	client, err := b.open(ctx)
	if err != nil || client == nil {
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
	var res proto.ServicesListResult
	if err := client.Call(ctx, proto.ServiceServices, proto.OpServicesList,
		proto.ServicesListParams{Format: string(format)}, &res); err != nil {
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
	return bridgeAnswer(res)
}

type panelBridge struct {
	far          *farhelper.Registry
	connectionID string
}

// Run executes the one command the child asked for, on the session's own
// connection. Every failure — no axis, no lease, a lost connection, an answer
// this host cannot give — is `unavailable`, which the child turns into its own
// reason rather than an empty list.
func (b *panelBridge) Run(ctx context.Context, cmd serverpanel.BridgeCommand) (serverpanel.BridgeAnswer, error) {
	format, known := cmd.Format()
	if !known {
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
	if b.far == nil {
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
	if axis, ok := b.far.Axis(b.connectionID); !ok || axis.State != farhelper.StateServing {
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
	lease, err := b.far.Acquire(ctx, b.connectionID)
	if err != nil {
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
	var res proto.ServicesListResult
	if err := lease.Client().Call(ctx, proto.ServiceServices, proto.OpServicesList,
		proto.ServicesListParams{Format: string(format)}, &res); err != nil {
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
	return bridgeAnswer(res)
}

// bridgeAnswer is the ONE translation from the helper's listing state to what
// the child's socket says. `unavailable` is this connection being unable to
// answer; `ok` with the command's own exit status — including 127, the host that
// has no systemctl — is an answer the child draws (ADR-5pfm5ste §5).
func bridgeAnswer(res proto.ServicesListResult) (serverpanel.BridgeAnswer, error) {
	switch res.State {
	case proto.ServicesStateAvailable:
		return serverpanel.BridgeAnswer{Exit: res.Exit, Stdout: res.Stdout}, nil
	default:
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
}

// panelConfig is the launcher's configuration for this build: where davish is,
// what to pass it, and the factory above.
//
// THE EXECUTABLE IS ASKED FOR AT EVERY LAUNCH, not captured here
// (serverpanel.Locator owns the order: NOCX_DAVISH_BIN, the verified cache on
// disk, PATH). A path read once at startup would keep saying "not installed"
// after a download finished, and would keep launching a copy that was
// tampered with afterwards.
func panelConfig(far *farhelper.Registry, local *localHelperOpener) serverpanel.Config {
	factory := panelBridgeFactory{far: far}
	if local != nil {
		factory.local = func(ctx context.Context) (*helperclient.Client, error) {
			client, _, err := local.connect(ctx)
			return client, err
		}
	}
	return serverpanel.Config{
		Executable: panelExecutable(),
		Origin:     davishLaunchOrigin(),
		BridgeFor:  factory.For,
		Install:    panelInstall(),
	}
}

// componentChannelBaseURL is where this build downloads the panel's component
// from. The address and the key that signs it are the owner's decision
// (ALX-3202); until that decision exists this constant is EMPTY and the panel
// offers no download — a channel invented here would be a build promising an
// artifact nobody publishes.
const componentChannelBaseURL = ""

// panelInstall is the install a panel with nothing to launch offers, or nil
// when this build has no delivery channel.
//
// NOTHING IS BUILT FROM HALF A CHANNEL. No address, no keyring or no profile
// directory means no installer: an install that could reach only one of them
// would either verify against nothing or write nowhere, and both failures
// happen after the person pressed the button.
func panelInstall() *serverpanel.ComponentInstall {
	base := componentChannel()
	if base == "" {
		return nil
	}
	cache, ok := panelComponentCacheValue()
	if !ok {
		return nil
	}
	return &serverpanel.ComponentInstall{Installer: update.ComponentInstaller{
		Cache:    cache,
		BaseURL:  base,
		Progress: nil,
	}}
}

// componentChannel is the address the install downloads from: the build's
// own constant, overridden by NOCX_PANEL_COMPONENT_URL for a dev stand and for
// the end-to-end suite, exactly as NOCX_DAVISH_BIN overrides the binary. It is
// read per composition root, not at package load, so every test isolates its
// own channel.
func componentChannel() string {
	if explicit := strings.TrimSpace(os.Getenv("NOCX_PANEL_COMPONENT_URL")); explicit != "" {
		return explicit
	}
	return componentChannelBaseURL
}

// panelExecutable is the one place the panel's executable is resolved.
func panelExecutable() serverpanel.Executable {
	locator := serverpanel.Locator{
		Env:      serverpanel.CleanEnvValue(os.Getenv("NOCX_DAVISH_BIN")),
		Cache:    panelComponentCache(),
		LookPath: exec.LookPath,
	}
	return locator.Executable
}

// panelComponentCache builds the verified cache this build launches from, or
// nil when this build has NO delivery channel.
//
// THE KEYRING DECIDES. An empty component keyring means the owner has not yet
// chosen who signs the component (ALX-3202); a cache built without keys would
// refuse everything it is asked to verify, which is a different sentence from
// "there is nothing to download". So no keys, no cache: the panel uses a copy
// from the environment or PATH exactly as it did before this iteration, and
// offers nothing it cannot check.
func panelComponentCache() serverpanel.ComponentSource {
	cache, ok := panelComponentCacheValue()
	if !ok {
		return nil
	}
	return cache
}

// panelComponentCacheValue is the cache both the launcher and the installer
// use — ONE construction, so "which keys, which protocol, which directory" has
// one answer (AD-8). `ok` is false when this build has no delivery channel.
func panelComponentCacheValue() (update.ComponentCache, bool) {
	dir := resolvePanelComponentDir()
	if dir == "" {
		return update.ComponentCache{}, false
	}
	keys, err := update.ComponentKeyring()
	if err != nil {
		log.From(context.Background()).Warn("server panel: the component keyring does not decode", "error", err.Error())
		return update.ComponentCache{}, false
	}
	if len(keys) == 0 {
		return update.ComponentCache{}, false
	}
	cache := update.ComponentCache{
		Dir:      dir,
		Keys:     keys,
		Protocol: serverpanel.ComponentProtocol,
		Artifact: update.ComponentID(runtime.GOOS, runtime.GOARCH),
	}
	// Debris of a killed download belongs to a process that is gone: this is the
	// only moment it can be told apart from an install running now.
	if err := cache.Sweep(); err != nil {
		log.From(context.Background()).Warn("server panel: the component cache was not swept", "error", err.Error())
	}
	return cache, true
}

// resolvePanelComponentDir is where verified component versions live, inside
// the profile THIS build owns (storage.AppDirName is chosen by the build tag),
// or "" when the profile cannot be resolved.
//
// Data rather than cache: the component is downloaded once, must open offline,
// and re-downloading it because a cache cleaner ran would be a feature that
// works until somebody cleans a cache. It is resolved per composition root, not
// at package load: every test isolates its own profile, and a value captured
// before the first test ran would be a directory nobody owns.
func resolvePanelComponentDir() string {
	paths, err := storage.NewAppPaths()
	if err != nil {
		log.From(context.Background()).Warn("server panel: the profile directory was not resolved", "error", err.Error())
		return ""
	}
	return filepath.Join(paths.DataDir(), "panel")
}

// davishLaunchOrigin is the parent page's origin, which the child puts in its
// CSP so only this window may frame it. The packaged build serves the renderer
// from `wails://localhost`; a dev-web stand overrides it, because there the
// parent is vite's own loopback origin.
func davishLaunchOrigin() string {
	if explicit := os.Getenv("NOCX_PANEL_ORIGIN"); explicit != "" {
		return explicit
	}
	return "wails://localhost"
}
