package app

import (
	"context"
	"errors"

	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/operation/catalog"
	"github.com/shady2k/nocx/internal/panedriver"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
	"github.com/shady2k/nocx/internal/version"
)

// RegisterReconnect registers the connection supervisor's operation before any
// shell is torn down. The supervisor rejects a connection that recovered.
func (o *localHelperOpener) RegisterReconnect(ctx context.Context, cfg session.Config, sequence uint64) error {
	if cfg.Remote == nil {
		return errors.New("reconnect has no SSH destination")
	}
	target, err := o.resolveTarget(ctx, cfg.Host, session.SSHOptionsFromConfig(cfg.Remote)...)
	if err != nil {
		return err
	}
	return o.registerTargetReconnect(ctx, cfg.PaneID, target, sequence)
}

func (o *localHelperOpener) registerTargetReconnect(ctx context.Context, paneID string, target ssh.DialTarget, sequence uint64) error {
	driver := o.paneConnections()
	if driver != nil {
		if source := driver.HelperInstance(paneID); source != "" {
			c, err := o.reconnectTransportPeer(ctx, source)
			if err != nil {
				return err
			}
			return c.RegisterReconnect(ctx, ssh.WireDestination(target), sequence)
		}
	}
	c, _, err := o.connect(ctx)
	if err != nil {
		return err
	}
	return c.RegisterReconnect(ctx, ssh.WireDestination(target), sequence)
}

// reconnectTransportPeer can recover a subscription carrier, but the
// reconnect sequence belongs to the daemon that issued it. A restarted
// daemon at the same generation's endpoint cannot accept that sequence.
func (o *localHelperOpener) reconnectTransportPeer(ctx context.Context, instance string) (*helperclient.Client, error) {
	peer := o.transportPeer(instance)
	if peer != nil {
		select {
		case <-peer.Done():
		default:
			return peer, nil
		}
	}
	o.mu.Lock()
	installed := o.lastInstalledTransportInstance == instance || (peer != nil && o.client == peer)
	o.mu.Unlock()
	var err error
	if installed {
		peer, _, err = o.connectInstalled(ctx, version.BuildIdentity{})
	} else if peer != nil {
		peer, err = o.olderTransportClient(ctx, proto.GenerationID(peer.BuildHash()))
	} else {
		return nil, helperclient.ErrLost
	}
	if err != nil {
		return nil, err
	}
	if peer.InstanceID() != instance {
		return nil, helperclient.ErrLost
	}
	if err = o.adoptConnectionTable(ctx, peer); err != nil && !helperAnswersNoSuchOp(err) {
		return nil, err
	}
	return peer, nil
}

func (o *localHelperOpener) transportPeer(instance string) *helperclient.Client {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c := o.client; c != nil && (instance == "" || c.InstanceID() == instance) {
		return c
	}
	for _, c := range o.olderTransport {
		if c.InstanceID() == instance {
			return c
		}
	}
	return nil
}

type paneConnectionOwner struct {
	*panedriver.Driver
	opener *localHelperOpener
}

// PaneOpening paints the pane's first observation before the opener is asked
// anything. It binds a provisional connection id; the opener's real bind
// replaces it before the spawn, and the provisional entry is dropped.
func (o paneConnectionOwner) PaneOpening(paneID string) uint64 {
	if o.Driver == nil || paneID == "" {
		return 0
	}
	return o.Driver.Bind(paneID, "pending:"+paneID)
}

// PaneOpeningFailed settles a provisional opening whose opener failed before
// the real bind, so the pane is not left counting "Connecting". The cause goes
// with it: the driver is the owner of the state a pane reads, and a host that
// refused every session channel is design §5.2's failed(no-channel) rather than
// a lost link (nocx-oalo1.8.8).
func (o paneConnectionOwner) PaneOpeningFailed(paneID string, generation uint64, cause error) {
	if o.Driver != nil {
		o.Driver.FailOpening(paneID, generation, cause)
	}
}

func (o paneConnectionOwner) PaneClosed(paneID string) {
	// A close must release the helper hold even after the request has ended.
	unlock, _ := o.opener.lockPaneHold(context.Background(), paneID)
	defer unlock()
	source := o.Driver.HelperInstance(paneID)
	o.Driver.PaneClosed(paneID)
	c := o.opener.transportPeer(source)
	if c != nil {
		scope := catalog.BeginInternal(context.Background(), catalog.OpInternalSshRelease)
		defer scope.Complete()
		ctx, cancel := context.WithDeadline(catalog.WithScope(context.Background(), scope), scope.Deadline())
		defer cancel()
		_ = c.ReleaseConnection(ctx, paneID)
	}
}

func (h *hostedOpeners) RegisterReconnect(ctx context.Context, cfg session.Config, sequence uint64) error {
	return h.local.RegisterReconnect(ctx, cfg, sequence)
}

func (h *hostedOpeners) RegisterPreparedReconnect(ctx context.Context, paneID string, target ssh.DialTarget, sequence uint64) error {
	return h.local.registerTargetReconnect(ctx, paneID, target, sequence)
}
