package content_test

// A PANE REMEMBERS WHICH CONNECTION IT WAS AND WHERE IT APPLIED
// (nocx-oalo1.9.2, carrying nocx-yrgxc).
//
// The row used to carry an endpoint string and nothing else, so a restore had
// to re-derive the saved connection by matching that string — which is wrong
// for a bare IPv6 address, for two profiles on one host told apart by port,
// and for a profile that was deleted and made again. These assert the durable
// half: the id and the route survive the write, a retry replays, and a retry
// asking for a different connection under the same id is refused.

import (
	"context"
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/content"
)

func anSSHRoute(profile, host, user string, port int) (profileID, sshHost, sshUser *string, sshPort *int) {
	return str(profile), str(host), str(user), &port
}

// THE ORDINARY CASE, paired with the regression below: an ssh pane opened
// from a saved connection keeps the id AND the route, and a local pane keeps
// four nulls rather than a zero standing in for "unknown".
func TestAPaneRowKeepsItsSavedConnectionAndRoute(t *testing.T) {
	_, layout := newLayout(t)
	ctx := context.Background()

	profileID, sshHost, sshUser, sshPort := anSSHRoute("profile-srv-01", "srv-01", "deploy", 2222)
	sshPane := content.Pane{
		ID: "pane-ssh", TabID: "tab-1", Cwd: "/srv", Kind: content.PaneSSH,
		Endpoint: str("deploy@srv-01:2222"), ProfileID: profileID,
		SSHHost: sshHost, SSHPort: sshPort, SSHUser: sshUser, SizeShare: 1,
	}
	localPane := content.Pane{ID: "pane-local", TabID: "tab-1", Cwd: "/repos", Kind: content.PaneLocal, SizeShare: 1}

	made, err := layout.CreateWorkspace(ctx, content.Workspace{ID: "ws-1", Name: "ws-1"},
		content.Tab{ID: "tab-1", WorkspaceID: "ws-1", Layout: content.LayoutRow}, sshPane)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if got := made.Object.FirstPane.ProfileID; got == nil || *got != "profile-srv-01" {
		t.Fatalf("the create's answer lost the profile: %+v", made.Object.FirstPane)
	}
	if _, createErr := layout.CreatePane(ctx, localPane); createErr != nil {
		t.Fatalf("CreatePane (local): %v", createErr)
	}

	snapshot, err := layout.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snapshot.Panes) != 2 {
		t.Fatalf("snapshot holds %d panes, want 2: %+v", len(snapshot.Panes), snapshot.Panes)
	}
	byID := map[string]content.Pane{}
	for _, p := range snapshot.Panes {
		byID[p.ID] = p
	}
	got := byID["pane-ssh"]
	switch {
	case got.ProfileID == nil || *got.ProfileID != "profile-srv-01":
		t.Errorf("profileId after a reload = %v, want profile-srv-01", got.ProfileID)
	case got.SSHHost == nil || *got.SSHHost != "srv-01":
		t.Errorf("sshHost after a reload = %v, want srv-01", got.SSHHost)
	case got.SSHPort == nil || *got.SSHPort != 2222:
		t.Errorf("sshPort after a reload = %v, want 2222 (the profile's port, not ssh's default)", got.SSHPort)
	case got.SSHUser == nil || *got.SSHUser != "deploy":
		t.Errorf("sshUser after a reload = %v, want deploy", got.SSHUser)
	}
	// A bare IPv6 host is stored as typed. `[::1]` is the spelling an endpoint
	// carries; re-deriving the host from it is exactly what lost the match.
	loopback := content.Pane{
		ID: "pane-v6", TabID: "tab-1", Cwd: "/srv", Kind: content.PaneSSH,
		Endpoint: str("deploy@[::1]:22"), SSHHost: str("::1"), SizeShare: 1,
	}
	if _, createErr := layout.CreatePane(ctx, loopback); createErr != nil {
		t.Fatalf("CreatePane (IPv6): %v", createErr)
	}
	panes, err := layout.Panes(ctx, "tab-1")
	if err != nil {
		t.Fatalf("Panes: %v", err)
	}
	for _, p := range panes {
		if p.ID == "pane-v6" && (p.SSHHost == nil || *p.SSHHost != "::1") {
			t.Errorf("a bare IPv6 host after a reload = %v, want ::1 exactly as typed", p.SSHHost)
		}
		if p.ID == "pane-local" && (p.ProfileID != nil || p.SSHHost != nil || p.SSHPort != nil || p.SSHUser != nil) {
			t.Errorf("a local pane stored a route: %+v", p)
		}
	}
}

// A RETRY REPLAYS; A RETRY ASKING FOR A DIFFERENT CONNECTION DOES NOT.
//
// The id is the durable identity and the digest is what makes it honest: a
// pane that came back through a different profile, or at a different port, is
// a different object wearing a used key — and a restore that silently accepted
// it would connect a person somewhere they never were.
func TestReplayingAPaneWithTheSameRouteReplaysAndADifferentOneIsRefused(t *testing.T) {
	_, layout := newLayout(t)
	ctx := context.Background()
	seedWorkspace(t, layout, "ws-1", "tab-1", "pane-1")

	profileID, sshHost, sshUser, sshPort := anSSHRoute("profile-srv-01", "srv-01", "deploy", 22)
	pane := content.Pane{
		ID: "pane-2", TabID: "tab-1", Cwd: "/srv", Kind: content.PaneSSH,
		Endpoint: str("deploy@srv-01:22"), ProfileID: profileID,
		SSHHost: sshHost, SSHPort: sshPort, SSHUser: sshUser, SizeShare: 1,
	}
	first, err := layout.CreatePane(ctx, pane)
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	repeated, err := layout.CreatePane(ctx, pane)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !repeated.Replayed {
		t.Fatal("an identical retry was not reported as a replay")
	}
	if repeated.Object.ProfileID == nil || *repeated.Object.ProfileID != "profile-srv-01" {
		t.Fatalf("the replay answered with another row: %+v", repeated.Object)
	}

	for name, change := range map[string]func(*content.Pane){
		"another profile": func(p *content.Pane) { p.ProfileID = str("profile-elsewhere") },
		"another host":    func(p *content.Pane) { p.SSHHost = str("srv-02") },
		"another port":    func(p *content.Pane) { p.SSHPort = &[]int{2222}[0] },
		"another user":    func(p *content.Pane) { p.SSHUser = str("root") },
		"no profile":      func(p *content.Pane) { p.ProfileID = nil },
	} {
		t.Run(name, func(t *testing.T) {
			alias := first.Object
			change(&alias)
			if _, createErr := layout.CreatePane(ctx, alias); !errors.Is(createErr, content.ErrIDConflict) {
				t.Fatalf("create on a taken id = %v, want ErrIDConflict", createErr)
			}
		})
	}
	kept, err := layout.Panes(ctx, "tab-1")
	if err != nil {
		t.Fatalf("Panes: %v", err)
	}
	for _, p := range kept {
		if p.ID != "pane-2" {
			continue
		}
		if p.ProfileID == nil || *p.ProfileID != "profile-srv-01" || p.SSHPort == nil || *p.SSHPort != 22 {
			t.Fatalf("a refused alias changed the row: %+v", p)
		}
	}
}
