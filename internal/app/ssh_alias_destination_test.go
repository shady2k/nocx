//go:build nocx_local_ssh

package app

// AN ALIAS OPEN RESOLVES ONCE, AND ABOUT THE ALIAS (nocx-u0yy1).
//
// `internal/transport`'s half of this bead asserts what the helper is HANDED:
// the name the person used and the port they chose. This file asserts what the
// helper DOES with it — the dial target it builds, and how many times it asks
// ~/.ssh/config what that name means.
//
// The defect: `resolveRemote` asked ssh -G for the alias, then wrote the
// resolved HostName back onto the session's config. Everything downstream —
// the shell-integration publish, the helper-platform probe, and the spawn's own
// `ssh.RealClient.ResolveTarget` — therefore asked ssh -G about the ADDRESS,
// which is a name no `Host` block in ~/.ssh/config matches. An alias's Port,
// IdentityFile and IdentitiesOnly exist only under the alias, so the pane
// dialed 22 with whatever keys the machine happened to have (ALX-999,
// ALX-1005: the probe authenticated on the port the person typed and the shell
// went to 22).
//
// The config resolver here is a stub that RECORDS every question, because
// "once, about the alias" is a claim about questions and not about answers.

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	helpersession "github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/hostmode"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/ssh"
)

// askingResolver answers ~/.ssh/config questions from a fixture and keeps the
// exact host it was asked about, in order.
type askingResolver struct {
	mu      sync.Mutex
	entries map[string]ssh.HostConfig
	asks    []string
}

func newAskingResolver(entries map[string]ssh.HostConfig) *askingResolver {
	return &askingResolver{entries: entries}
}

func (r *askingResolver) record(host string) {
	r.mu.Lock()
	r.asks = append(r.asks, host)
	r.mu.Unlock()
}

// asked is every host this resolver was asked about, in order.
func (r *askingResolver) asked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asks...)
}

func (r *askingResolver) ResolveHost(_ context.Context, host string) (string, error) {
	r.record(host)
	if e, ok := r.entries[host]; ok && e.HostName != "" {
		return e.HostName, nil
	}
	return host, nil
}

func (r *askingResolver) ResolveConfig(_ context.Context, host string) (*ssh.HostConfig, error) {
	r.record(host)
	if e, ok := r.entries[host]; ok {
		return &e, nil
	}
	// No `Host` block matches this name, so the answer is ssh's own defaults:
	// port 22, and the name itself as the HostName.
	return &ssh.HostConfig{HostName: host, Port: 22}, nil
}

func (r *askingResolver) ResolveArgv(ctx context.Context, argv []string) (*ssh.HostConfig, error) {
	if len(argv) == 0 {
		return &ssh.HostConfig{Port: 22}, nil
	}
	return r.ResolveConfig(ctx, argv[len(argv)-1])
}

// identityFile writes one real ed25519 private key and answers its path — the
// alias's IdentityFile, so the key assertion is about a key that exists.
func identityFile(t *testing.T) string {
	t.Helper()
	pemBytes, _ := testKeyMaterial(t, "")
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatalf("write the identity file: %v", err)
	}
	return path
}

// openRemoteThroughHelper opens one ssh pane through this machine's helper and
// answers the single spawn request it produced.
func openRemoteThroughHelper(t *testing.T, resolver ssh.ConfigResolver, cfg session.Config) []helpersession.SSHSpawnRequest {
	t.Helper()
	stand := startPaneStand(t, ssh.WithConfigResolver(resolver))
	opened, selected, err := stand.opener.OpenHosted(context.Background(), cfg, "")
	if !selected {
		t.Fatalf("this machine's opener declined an ssh pane (selected=false), which ADR-0057 forbids")
	}
	if err != nil {
		t.Fatalf("opening an ssh pane through this machine's helper: %v", err)
	}
	t.Cleanup(func() { _ = opened.Session.Close() })
	return stand.daemon.spawner.sshSpawns()
}

// TestAnAliasOpenResolvesOnceThroughTheHelper is nocx-u0yy1's DONE WHEN #2: an
// alias whose ~/.ssh/config block names a non-default Port and an IdentityFile
// dials THAT port with THAT identity, and ssh -G is asked ONCE, about the alias.
func TestAnAliasOpenResolvesOnceThroughTheHelper(t *testing.T) {
	keyPath := identityFile(t)
	resolver := newAskingResolver(map[string]ssh.HostConfig{
		"workbox": {
			HostName:       "10.1.2.3",
			User:           "deploy",
			Port:           2222,
			IdentityFiles:  []string{keyPath},
			IdentitiesOnly: true,
		},
	})

	spawns := openRemoteThroughHelper(t, resolver, session.Config{
		Kind: session.KindRemote,
		// The alias, exactly as the transport hands it over now: the name the
		// person typed, with no port and no account chosen.
		Host:   "workbox",
		Remote: &ssh.ConnectConfig{IntegrationMode: string(hostmode.Raw)},
	})
	if len(spawns) != 1 {
		t.Fatalf("this machine's helper was asked to spawn %d ssh panes, want 1", len(spawns))
	}
	dest := spawns[0].Destination
	if dest.Host != "10.1.2.3" {
		t.Fatalf("the helper dials %q, want the alias's HostName %q", dest.Host, "10.1.2.3")
	}
	if dest.Port != 2222 {
		t.Fatalf("the helper dials port %d, want the alias's Port 2222 — a shell that goes to a "+
			"different port than the one authentication succeeded on is ALX-999/ALX-1005", dest.Port)
	}
	if dest.User != "deploy" {
		t.Fatalf("the helper dials as %q, want the alias's User %q", dest.User, "deploy")
	}
	if len(dest.Identity.Keys) != 1 {
		t.Fatalf("the helper was offered %d keys, want the alias's single IdentityFile",
			len(dest.Identity.Keys))
	}
	if ref := dest.Identity.Keys[0].Credential.Ref; ref != "file:"+keyPath {
		t.Fatalf("the helper was offered key %q, want the alias's IdentityFile %q", ref, "file:"+keyPath)
	}

	asks := resolver.asked()
	if len(asks) != 1 || asks[0] != "workbox" {
		t.Fatalf("~/.ssh/config was asked about %v, want exactly [workbox]: an alias must be "+
			"resolved ONCE, and about itself — a second question about the resolved address is "+
			"how its Port and its keys were lost", asks)
	}
}

// TestAChosenPortBeatsTheDestinationsOwn is the paired case for a host the
// person named a port for: what they chose wins over the destination's Port
// directive, exactly as `ssh -p 2222 host` does.
func TestAChosenPortBeatsTheDestinationsOwn(t *testing.T) {
	resolver := newAskingResolver(map[string]ssh.HostConfig{
		"srv-01": {HostName: "srv-01", User: "pi", Port: 2200, IdentityFiles: []string{identityFile(t)}},
	})

	spawns := openRemoteThroughHelper(t, resolver, session.Config{
		Kind:   session.KindRemote,
		Host:   "srv-01",
		Remote: &ssh.ConnectConfig{Port: 2222, IntegrationMode: string(hostmode.Raw)},
	})
	if len(spawns) != 1 {
		t.Fatalf("this machine's helper was asked to spawn %d ssh panes, want 1", len(spawns))
	}
	if got := spawns[0].Destination.Port; got != 2222 {
		t.Fatalf("the helper dials port %d, want the chosen 2222 (the destination's own 2200 is "+
			"outranked by an explicit choice, as ssh's -p outranks a Port directive)", got)
	}
}

// TestAHostWithNothingConfiguredDialsTwentyTwo is DONE WHEN #3: the ordinary
// case must not become a casualty of the port fix. Nothing chosen, nothing
// configured means ssh's own 22 — and an account, because a dial names one.
func TestAHostWithNothingConfiguredDialsTwentyTwo(t *testing.T) {
	resolver := newAskingResolver(map[string]ssh.HostConfig{
		"bare.example": {HostName: "bare.example", Port: 22, IdentityFiles: []string{identityFile(t)}},
	})

	spawns := openRemoteThroughHelper(t, resolver, session.Config{
		Kind:   session.KindRemote,
		Host:   "bare.example",
		Remote: &ssh.ConnectConfig{IntegrationMode: string(hostmode.Raw)},
	})
	if len(spawns) != 1 {
		t.Fatalf("this machine's helper was asked to spawn %d ssh panes, want 1", len(spawns))
	}
	if got := spawns[0].Destination.Port; got != 22 {
		t.Fatalf("the helper dials port %d, want ssh's default 22", got)
	}
	if got := spawns[0].Destination.User; got == "" {
		t.Fatalf("the helper dials with no account: an unconfigured host still names the user " +
			"ssh would run as")
	}
}
