package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/filesystem/helperfs"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/serverpanel"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/update"
)

// panelBridgeFactory takes the helper connection at bootstrap, before its
// document URL can escape. Neither a local reconnect nor an SSH refresh may
// give a previously issued frame authority over its replacement.
type panelBridgeFactory struct {
	far   func(context.Context, string) (panelBridge, error)
	local func(context.Context) (panelHelperClient, error)
	// lookPath answers "does THIS machine have this program", and only the local
	// bridge ever asks it. exec.LookPath in the product; a test hands in its own
	// so a machine that happens to have a program does not decide what the test
	// measures.
	lookPath   func(string) (string, error)
	newEffects func(serverpanel.Request) panelExecEffects
}

type panelHelperClient interface {
	Call(context.Context, string, string, any, any) error
	Done() <-chan struct{}
}

// panelExecEffects owns both authorization and dispatch on the captured host.
// The wire adapter never receives a separate execution capability.
type panelExecEffects interface {
	Exec(context.Context, serverpanel.Request, panelHelperClient, serverpanel.ExecRequest) serverpanel.BridgeAnswer
	// WriteFile calls the install callback only after authorizing this exact request.
	WriteFile(context.Context, serverpanel.Request, serverpanel.FileWriteRequest,
		func(context.Context) (serverpanel.FileWriteResult, error)) (serverpanel.FileWriteResult, error)
	MutateFile(context.Context, uint32, string, any, func(context.Context) error) error
	rootStream(context.Context, panelHelperClient, serverpanel.StreamRequest, func(context.Context, proto.PanelStreamParams) serverpanel.Failure) serverpanel.Failure
}

func (f panelBridgeFactory) For(ctx context.Context, target serverpanel.Request) serverpanel.Bridge {
	var bridge panelBridge
	if target.ConnectionID == discovery.LocalTargetID {
		if f.local == nil {
			return nil
		}
		client, err := f.local(ctx)
		if err != nil || client == nil {
			return nil
		}
		bridge = panelBridge{client: client, lifetime: context.Background()}
	} else {
		if f.far == nil {
			return nil
		}
		var err error
		bridge, err = f.far(ctx, target.ConnectionID)
		if err != nil || bridge.client == nil || bridge.disconnected() {
			return nil
		}
	}
	bridge.target = target
	if f.newEffects != nil {
		bridge.effects = f.newEffects(target)
	}
	if target.ConnectionID == discovery.LocalTargetID {
		return localBridge{panelBridge: bridge, lookPath: f.lookPath}
	}
	return bridge
}

type panelBridge struct {
	client   panelHelperClient
	lifetime context.Context
	target   serverpanel.Request
	effects  panelExecEffects
}

// localBridge is the bridge to the machine nocx itself runs on, and the one
// bridge that can say what that machine has installed: the local machine is
// this machine, so `exec.LookPath` here IS the host's PATH.
//
// It is the only bridge that implements serverpanel.HostTools, deliberately. A
// far host's operating system is not something nocx has learned — the connect
// path does not ask and the integration hello does not report it
// (internal/transport/ws_agent.go says the same where the assistant prompt needs
// the fact and must leave it out) — so a far bridge does not answer the
// question at all, and the applet answers for its own host instead.
type localBridge struct {
	panelBridge
	lookPath func(string) (string, error)
}

// HasTool implements serverpanel.HostTools over this machine's own PATH. The
// default is the product's answer, so a zero localBridge is still the local
// machine rather than "nothing is installed".
func (b localBridge) HasTool(_ context.Context, name string) bool {
	lookPath := b.lookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	_, err := lookPath(name)
	return err == nil
}

func (localBridge) HostKind() string { return "local" }

func (panelBridge) HostKind() string { return "ssh" }

func (b panelBridge) disconnected() bool {
	select {
	case <-b.client.Done():
		return true
	default:
		return b.lifetime.Err() != nil
	}
}

func (b panelBridge) Exec(ctx context.Context, request serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	if b.disconnected() {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	}
	callCtx, cancel := leaseContext(ctx, b.lifetime)
	defer cancel()
	if b.effects == nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDenied}
	}
	answer := b.effects.Exec(callCtx, b.target, b.client, request)
	if b.disconnected() {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	}
	return answer
}

func (b panelBridge) Files() serverpanel.FileReader {
	return helperfs.NewBoundFiles(b.client)
}

func (b panelBridge) Stream(ctx context.Context, request serverpanel.StreamRequest, emit func([]byte) bool) serverpanel.Failure {
	if b.writeBindingEnded() {
		return serverpanel.FailureDisconnected
	}
	if request.Kind == "monitor.sample" && b.target.ConnectionID == discovery.LocalTargetID {
		return serverpanel.FailureUnsupported
	}
	callCtx, cancel := leaseContext(ctx, b.lifetime)
	defer cancel()
	client, available := b.client.(panelStreamClient)
	open := func(runCtx context.Context, params proto.PanelStreamParams) serverpanel.Failure {
		if !available {
			return serverpanel.FailureHelperUnavailable
		}
		return b.openStream(runCtx, client, params, emit)
	}
	if request.AsRoot {
		if b.effects == nil {
			return serverpanel.FailureDenied
		}
		return b.effects.rootStream(callCtx, b.client, request, open)
	}
	return open(callCtx, proto.PanelStreamParams{Kind: request.Kind, Source: request.Source, Target: request.Target})
}

type panelStreamClient interface {
	OpenPanelStream(context.Context, proto.PanelStreamParams, func([]byte) bool) (proto.PanelStreamEnd, error)
}

func (b panelBridge) openStream(ctx context.Context, client panelStreamClient, params proto.PanelStreamParams, emit func([]byte) bool) serverpanel.Failure {
	if b.writeBindingEnded() {
		return serverpanel.FailureDisconnected
	}
	end, err := client.OpenPanelStream(ctx, params, emit)
	var refusal *helperclient.RefusalError
	switch {
	case b.writeBindingEnded(), errors.Is(err, helperclient.ErrLost):
		return serverpanel.FailureDisconnected
	case errors.Is(err, helperclient.ErrCancelUnconfirmed):
		return serverpanel.FailureCancellationUnconfirmed
	case errors.Is(err, helperclient.ErrPanelStreamLimit):
		return serverpanel.FailureLimitExceeded
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return serverpanel.FailureCancelled
	case errors.As(err, &refusal):
		switch refusal.Code {
		case proto.ErrCodePanelSudoDenied:
			return serverpanel.FailureDenied
		case proto.ErrCodePanelTool:
			return serverpanel.FailureUtilityUnavailable
		case proto.ErrCodeBadParams, "unsupported_operation":
			return serverpanel.FailureUnsupported
		case proto.ErrCodeUnknownService, proto.ErrCodeUnknownOp:
			return serverpanel.FailureHelperUnavailable
		}
	case err == nil && end.Exit == 0:
		return ""
	}
	return serverpanel.FailureFailed
}

func (b panelBridge) WriteFile(ctx context.Context, request serverpanel.FileWriteRequest) (serverpanel.FileWriteResult, error) {
	if b.writeBindingEnded() {
		return serverpanel.FileWriteResult{}, serverpanel.FailureDisconnected
	}
	if b.effects == nil {
		return serverpanel.FileWriteResult{}, serverpanel.FailureDenied
	}
	if request.Backup {
		return serverpanel.FileWriteResult{}, serverpanel.FailureUnsupported
	}
	callCtx, cancel := leaseContext(ctx, b.lifetime)
	defer cancel()
	return b.effects.WriteFile(callCtx, b.target, request, func(effectCtx context.Context) (serverpanel.FileWriteResult, error) {
		if b.writeBindingEnded() {
			return serverpanel.FileWriteResult{}, serverpanel.FailureDisconnected
		}
		// The provider budget starts at approval. The effect owner bounds the
		// question itself, and the captured frame can revoke either phase.
		ioCtx, endIO := context.WithTimeout(effectCtx, 10*time.Second)
		defer endIO()
		files := helperfs.NewBoundFiles(b.client)
		version, err := files.Versioned().Commit(ioCtx, request.Path, request.Data, request.Expect)
		if err != nil {
			return serverpanel.FileWriteResult{}, err
		}
		meta, err := files.Metadata(ioCtx, request.Path)
		if err != nil || meta.Size != version.Size || meta.MtimeNs != version.MtimeNs {
			// The host committed the write, but the full receipt is unavailable.
			// A refusal here would imply the operation never changed the file.
			return serverpanel.FileWriteResult{}, serverpanel.FailureFailed
		}
		return serverpanel.FileWriteResult{Metadata: meta, Version: version}, nil
	})
}

func (b panelBridge) Mkdir(ctx context.Context, id uint32, name string) error {
	return b.mutateFile(ctx, id, "file.mkdir", proto.FSPathParams{Path: name}, func(ioCtx context.Context, files *helperfs.BoundFiles) error {
		return files.Mkdir(ioCtx, name)
	})
}

func (b panelBridge) Rename(ctx context.Context, id uint32, from, to string) error {
	return b.mutateFile(ctx, id, "file.rename", proto.FSRenameParams{From: from, To: to}, func(ioCtx context.Context, files *helperfs.BoundFiles) error {
		return files.Rename(ioCtx, from, to)
	})
}

func (b panelBridge) PlanRemove(ctx context.Context, name string) (proto.FSRemovePlan, error) {
	if b.writeBindingEnded() {
		return proto.FSRemovePlan{}, serverpanel.FailureDisconnected
	}
	callCtx, cancel := leaseContext(ctx, b.lifetime)
	defer cancel()
	return helperfs.NewBoundFiles(b.client).PlanRemove(callCtx, name)
}

func (b panelBridge) Remove(ctx context.Context, id uint32, params proto.FSRemoveParams) error {
	planCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	plan, err := b.PlanRemove(planCtx, params.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return serverpanel.FailureVersionConflict
	}
	if err != nil {
		return err
	}
	if plan.Version != params.Version || len(plan.Paths) == 0 {
		return serverpanel.FailureVersionConflict
	}
	// The policy checks the displayed name and every canonical entry in the
	// approved tree. A symlink in the path does not hide a protected target.
	effect := struct {
		proto.FSRemoveParams
		Operation string   `json:"operation"`
		Paths     []string `json:"paths"`
	}{params, "remove", plan.Paths}
	return b.mutateFile(ctx, id, "file.remove", effect, func(ioCtx context.Context, files *helperfs.BoundFiles) error {
		return files.Remove(ioCtx, params)
	})
}

func (b panelBridge) mutateFile(ctx context.Context, id uint32, op string, args any,
	apply func(context.Context, *helperfs.BoundFiles) error,
) error {
	if b.writeBindingEnded() {
		return serverpanel.FailureDisconnected
	}
	if b.effects == nil {
		return serverpanel.FailureDenied
	}
	callCtx, cancel := leaseContext(ctx, b.lifetime)
	defer cancel()
	return b.effects.MutateFile(callCtx, id, op, args, func(effectCtx context.Context) error {
		if b.writeBindingEnded() {
			return serverpanel.FailureDisconnected
		}
		ioCtx, endIO := context.WithTimeout(effectCtx, 10*time.Second)
		defer endIO()
		return apply(ioCtx, helperfs.NewBoundFiles(b.client))
	})
}

func (b panelBridge) writeBindingEnded() bool {
	select {
	case <-b.target.SessionDone:
		return true
	default:
		return b.disconnected()
	}
}

func (b panelBridge) Done() <-chan struct{} {
	if done := b.lifetime.Done(); done != nil {
		return done
	}
	return b.client.Done()
}

// panelConfig is the launcher's configuration for this build: where davish is,
// what to pass it, and the factory above.
//
// THE EXECUTABLE IS ASKED FOR AT EVERY LAUNCH, not captured here
// (serverpanel.Locator owns the order: NOCX_DAVISH_BIN, the verified cache on
// disk, PATH). A path read once at startup would keep saying "not installed"
// after a download finished, and would keep launching a copy that was
// tampered with afterwards.
func panelConfig(far *farhelper.Registry, local *localHelperOpener, newEffects func(serverpanel.Request) panelExecEffects) serverpanel.Config {
	factory := panelBridgeFactory{newEffects: newEffects}
	if far != nil {
		factory.far = func(ctx context.Context, id string) (panelBridge, error) {
			lease, err := far.Acquire(ctx, id)
			if err != nil {
				return panelBridge{}, err
			}
			return panelBridge{client: lease.Client(), lifetime: lease.Ctx}, nil
		}
	}
	if local != nil {
		factory.local = func(ctx context.Context) (panelHelperClient, error) {
			client, _, err := local.connect(ctx)
			if client == nil {
				return nil, err
			}
			return client, err
		}
	}
	factory.lookPath = exec.LookPath
	return serverpanel.Config{
		Executable: panelExecutable(),
		Origin:     davishLaunchOrigin(),
		BridgeFor:  factory.For,
		Install:    panelInstall(),
	}
}

// componentChannelBaseURL is where this build downloads the panel's component
// from: the moving channel of the fork's component releases (ALX-3202). It
// serves `manifest.json` and `manifest.json.sig`; the signed manifest names
// each binary under the release tag of its version.
//
// A VERSIONED TAG IS NOT A FROZEN ONE, and nothing here may claim otherwise:
// GitHub lets an asset of a published release be replaced and a tag be moved.
// What makes a component trustworthy is the SHA-256 inside the signed
// manifest — checked before activation and again before every launch — so
// replaced bytes are refused rather than run, while the copy already installed
// keeps working. This address only has to stay constant, and the channel moving
// between versions is what it is for.
//
// The address and the key that signs what it serves are the channel's: an
// empty one means "this build offers no download", never "download from
// somewhere" (`update.ErrNoComponentChannel`).
const componentChannelBaseURL = "https://github.com/shady2k/davish/releases/download/panel-latest/"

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
		Cache:      cache,
		BaseURL:    base,
		MinVersion: serverpanel.MinimumComponent,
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
