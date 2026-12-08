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

// panelBridgeFactory takes the helper connection at bootstrap, before its
// document URL can escape. Neither a local reconnect nor an SSH refresh may
// give a previously issued frame authority over its replacement.
type panelBridgeFactory struct {
	far   func(context.Context, string) (panelBridge, error)
	local func(context.Context) (panelHelperClient, error)
}

type panelHelperClient interface {
	Call(context.Context, string, string, any, any) error
	Done() <-chan struct{}
}

func (f panelBridgeFactory) For(ctx context.Context, connectionID string) serverpanel.Bridge {
	if connectionID == discovery.LocalTargetID {
		if f.local == nil {
			return nil
		}
		client, err := f.local(ctx)
		if err != nil || client == nil {
			return nil
		}
		return panelBridge{client: client, lifetime: context.Background()}
	}
	if f.far == nil {
		return nil
	}
	bridge, err := f.far(ctx, connectionID)
	if err != nil || bridge.client == nil || bridge.disconnected() {
		return nil
	}
	return bridge
}

type panelBridge struct {
	client   panelHelperClient
	lifetime context.Context
}

func (b panelBridge) disconnected() bool {
	select {
	case <-b.client.Done():
		return true
	default:
		return b.lifetime.Err() != nil
	}
}

func (b panelBridge) ListUnits(ctx context.Context, format serverpanel.ListFormat) serverpanel.BridgeAnswer {
	if b.disconnected() {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	}
	callCtx, cancel := leaseContext(ctx, b.lifetime)
	defer cancel()
	answer := systemdListUnits(callCtx, b.client, format)
	if b.disconnected() {
		return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDisconnected}
	}
	return answer
}

func systemdListUnits(ctx context.Context, client panelHelperClient, format serverpanel.ListFormat) serverpanel.BridgeAnswer {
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
	var factory panelBridgeFactory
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
