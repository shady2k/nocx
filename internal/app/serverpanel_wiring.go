package app

import (
	"context"
	"errors"
	"os"
	"os/exec"

	"github.com/shady2k/nocx/internal/discovery"
	"github.com/shady2k/nocx/internal/farhelper"
	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/serverpanel"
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

func (b *localPanelBridge) ListUnits(ctx context.Context, format serverpanel.ListFormat) serverpanel.BridgeAnswer {
	if b.open == nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	}
	client, err := b.open(ctx)
	if err != nil || client == nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	}
	return systemdListUnits(ctx, client, format)
}

type panelBridge struct {
	far          *farhelper.Registry
	connectionID string
	// The frame uses one helper generation after its first listing.
	lease *farhelper.Lease
}

func (b *panelBridge) ListUnits(ctx context.Context, format serverpanel.ListFormat) serverpanel.BridgeAnswer {
	if b.far == nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	}
	if b.lease == nil {
		lease, err := b.far.Acquire(ctx, b.connectionID)
		if err != nil {
			return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
		}
		b.lease = lease
	}
	callCtx, cancel := leaseContext(ctx, b.lease.Ctx)
	defer cancel()
	if b.lease.Ctx.Err() != nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	}
	answer := systemdListUnits(callCtx, b.lease.Client(), format)
	if b.lease.Ctx.Err() != nil {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	}
	return answer
}

func systemdListUnits(ctx context.Context, client *helperclient.Client, format serverpanel.ListFormat) serverpanel.BridgeAnswer {
	var res proto.ProbeExecResult
	err := client.Call(ctx, proto.ServiceSystemd, proto.OpSystemdListUnits,
		proto.SystemdListUnitsParams{Format: string(format)}, &res)
	if err != nil {
		return serverpanel.BridgeAnswer{Failure: systemdFailure(err)}
	}
	if res.Truncated {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureTruncated}
	}
	return serverpanel.BridgeAnswer{Exit: res.ExitStatus, Stdout: string(res.Stdout), Stderr: string(res.Stderr)}
}

func systemdFailure(err error) serverpanel.Failure {
	if errors.Is(err, helperclient.ErrLost) {
		return serverpanel.FailureDisconnected
	}
	var refusal *helperclient.RefusalError
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case proto.ErrCodeExecProhibited:
			return serverpanel.FailureDenied
		case proto.ErrCodeUnknownService, proto.ErrCodeUnknownOp:
			return serverpanel.FailureUnsupported
		}
	}
	return serverpanel.FailureFailed
}

// panelConfig is the launcher's configuration for this build: where davish is,
// what to pass it, and the factory above.
//
// THE BINARY IS FOUND, NOT ASSUMED. An explicit NOCX_DAVISH_BIN wins (that is
// how a developer points a dev build at a checkout); otherwise PATH is searched.
// Nothing is installed by nocx, so "not there" is an ordinary state and the
// panel says `davish not installed` rather than framing nothing.
func panelConfig(far *farhelper.Registry, local *localHelperOpener) serverpanel.Config {
	factory := panelBridgeFactory{far: far}
	if local != nil {
		factory.local = func(ctx context.Context) (*helperclient.Client, error) {
			client, _, err := local.connect(ctx)
			return client, err
		}
	}
	return serverpanel.Config{
		Binary:    davishBinary(),
		Origin:    davishLaunchOrigin(),
		BridgeFor: factory.For,
	}
}

func davishBinary() string {
	binary := os.Getenv("NOCX_DAVISH_BIN")
	if binary == "" {
		binary = "davish"
	}
	found, err := exec.LookPath(binary)
	if err != nil {
		return ""
	}
	return found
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
