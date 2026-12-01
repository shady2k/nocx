package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/helper/proto"
)

// LegacyUpdateCloser exposes the single mutation needed to retire a session
// that a helper using an older protocol still owns.
type LegacyUpdateCloser struct {
	client *Client
	pid    int
}

func DialLegacyUpdateCloser(ctx context.Context, conn *net.UnixConn, version, generation string) (*LegacyUpdateCloser, error) {
	if !proto.IsLegacyUpdateVersion(version) {
		return nil, fmt.Errorf("unsupported legacy helper protocol %q", version)
	}
	peers := coordinator.SystemPeerCredentials{}
	uid, err := peers.PeerUID(conn)
	if err != nil || uid != coordinator.SelfUID() {
		return nil, errors.New("legacy helper socket peer UID could not be verified")
	}
	pid, err := peers.PeerPID(conn)
	if err != nil {
		return nil, fmt.Errorf("identify legacy helper socket peer: %w", err)
	}
	c, err := dial(ctx, Config{Exec: NewSocketConn(conn), ExpectHash: generation}, version)
	if err != nil {
		return nil, err
	}
	if c.InstanceID() == "" || pid <= 0 {
		_ = c.Close()
		return nil, errors.New("legacy helper did not identify its running instance")
	}
	return &LegacyUpdateCloser{client: c, pid: pid}, nil
}

func (c *LegacyUpdateCloser) PID() int { return c.pid }

func (c *LegacyUpdateCloser) CloseSession(ctx context.Context, sessionID string) error {
	var result json.RawMessage
	err := c.client.Call(ctx, proto.ServiceSession, proto.OpCloseSession, proto.CloseSessionParams{
		Session: proto.HostSessionID{Generation: proto.GenerationID(c.client.cfg.ExpectHash), Session: sessionID},
	}, &result)
	if err == nil && string(result) != "{}" {
		return errors.New("legacy helper did not confirm that the session closed")
	}
	return err
}

func (c *LegacyUpdateCloser) Close() error { return c.client.Close() }
