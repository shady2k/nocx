package transport

import (
	"context"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
)

// The standalone wire fixtures supply a pre-resolved SSH connection. The
// application wires the real resolver when it composes the server.
func newSSHTestServer(logger log.Logger, reg session.Registry, opts ...WSServerOption) *WSServer {
	s := NewWSServer(logger, reg, opts...)
	s.SetSSHOpenPreparer(func(_ context.Context, spec OpenSpec) (SSHOpenPlan, error) {
		if spec.ProfileID != "" {
			resolver, ok := s.resolver.get()
			if !ok {
				return SSHOpenPlan{}, refuse(-32603, "SSH sessions not available (no profile resolver wired)")
			}
			host, cfg, err := resolver.Resolve(spec.ProfileID)
			return SSHOpenPlan{Host: host, ProfileID: spec.ProfileID, Config: cfg}, err
		}
		if spec.Host == "" {
			return SSHOpenPlan{}, refuse(-32602, "Invalid params: profileId or host is required for an ssh session")
		}
		return SSHOpenPlan{Host: spec.Host, Config: &ssh.ConnectConfig{User: spec.User, Port: spec.Port}}, nil
	})
	return s
}

func TestSSHOpenRequiresTheUnifiedResolver(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	legacy := &fakeResolver{resolveFn: func(string) (string, *ssh.ConnectConfig, error) {
		t.Error("an SSH open reached the legacy profile resolver")
		return "legacy.example", &ssh.ConnectConfig{}, nil
	}}
	s := NewWSServer(logger, newRegWithStub(logger), WithProfileResolver(legacy))
	_, err := s.OpenSession(t.Context(), OpenSpec{Kind: "ssh", ProfileID: "saved", Cols: 80, Rows: 24})
	if err == nil || !strings.Contains(err.Error(), "no connection resolver wired") {
		t.Fatalf("open without application wiring returned %v", err)
	}
}
