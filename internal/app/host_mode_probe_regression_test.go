package app

import (
	"context"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/ssh"
)

type rejectingPlatformProvider struct {
	*fakeLaneProvider
	calls *int
}
type rejectingPlatformConn struct {
	ssh.DiscoveryConn
	calls *int
}

func (p rejectingPlatformProvider) DiscoveryConn(ctx context.Context, host string, opts ...ssh.ConnectOption) (ssh.DiscoveryConn, error) {
	conn, err := p.fakeLaneProvider.DiscoveryConn(ctx, host, opts...)
	if err != nil {
		return nil, err
	}
	return rejectingPlatformConn{conn, p.calls}, nil
}

func (c rejectingPlatformConn) Exec(context.Context, string) (*ssh.ExecResult, error) {
	*c.calls++
	return nil, errors.New("platform probe must not run for explicit raw or script")
}
func (c rejectingPlatformConn) HostKeyFingerprint() string { return "SHA256:explicit" }

func TestExplicitHostModeSkipsPlatformProbe(t *testing.T) {
	for _, mode := range []hostmode.Mode{hostmode.Raw, hostmode.Script} {
		t.Run(string(mode), func(t *testing.T) {
			provider := &fakeLaneProvider{owner: t.Name()}
			r := newTestRegistry(t, provider, nil)
			calls := 0
			r.install = rejectingPlatformProvider{provider, &calls}
			mustRecordHostMode(t, r.modes, "SHA256:explicit", mode)
			cfg := remoteConfigFor()
			_, hold, selected, err := r.openHoldingLease(context.Background(), cfg, "claim")
			defer hold.release()
			if calls != 0 {
				t.Errorf("platform probe ran %d times", calls)
			}
			if err != nil || selected || hostmode.Mode(cfg.Remote.IntegrationMode) != mode {
				t.Fatalf("selected=%v mode=%s err=%v", selected, cfg.Remote.IntegrationMode, err)
			}
		})
	}
}
