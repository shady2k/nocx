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

	"github.com/shady2k/nocx/internal/farhelper"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/serverpanel"
)

// panelBridgeFactory answers with a bridge for ONE helper connection. The
// launcher asks for it at bootstrap, when the window has told us which session
// the panel belongs to.
type panelBridgeFactory struct {
	far *farhelper.Registry
}

// For is the factory the launcher calls: one child, one connection.
func (f panelBridgeFactory) For(connectionID string) serverpanel.Bridge {
	return &panelBridge{far: f.far, connectionID: connectionID}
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
	if res.State != proto.ServicesStateAvailable {
		return serverpanel.BridgeAnswer{Unavailable: true}, nil
	}
	return serverpanel.BridgeAnswer{Exit: res.Exit, Stdout: res.Stdout}, nil
}

// panelConfig is the launcher's configuration for this build: where davish is,
// what to pass it, and the factory above.
//
// THE BINARY IS FOUND, NOT ASSUMED. An explicit NOCX_DAVISH_BIN wins (that is
// how a developer points a dev build at a checkout); otherwise PATH is searched.
// Nothing is installed by nocx, so "not there" is an ordinary state and the
// panel says `davish not installed` rather than framing nothing.
func panelConfig(far *farhelper.Registry) serverpanel.Config {
	return serverpanel.Config{
		Binary:    davishBinary(),
		Module:    "services",
		Origin:    davishLaunchOrigin(),
		BridgeFor: panelBridgeFactory{far: far}.For,
	}
}

func davishBinary() string {
	if explicit := os.Getenv("NOCX_DAVISH_BIN"); explicit != "" {
		return explicit
	}
	found, err := exec.LookPath("davish")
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
