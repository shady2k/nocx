package transport

// A PANE'S SAVED CONNECTION AND ROUTE CROSS THE WIRE AND COME BACK
// (nocx-oalo1.9.2, carrying nocx-yrgxc).
//
// The store's half is asserted in internal/content. This is the half a
// restore actually depends on: a renderer that reloads asks layout.read for
// the rows and binds each ssh pane by `profileId` — so if the field stops
// crossing, every pane falls back to a string match and the three regressions
// the column exists for come back with every store test still green.
//
// The second test is the refusal side, and it is the one that keeps the
// columns honest: a local pane has no connection and no route, and an ssh
// pane that names port 0 names nothing at all.

import (
	"encoding/json"
	"testing"

	"github.com/gorilla/websocket"
)

type routedPane struct {
	ID        string  `json:"id"`
	Kind      string  `json:"kind"`
	Endpoint  *string `json:"endpoint"`
	ProfileID *string `json:"profileId"`
	SSHHost   *string `json:"sshHost"`
	SSHPort   *int    `json:"sshPort"`
	SSHUser   *string `json:"sshUser"`
}

// panesOfSnapshot reads every pane of a layout.read answer, keeping the route
// fields this file is about.
func panesOfSnapshot(t *testing.T, conn *websocket.Conn, id int) []routedPane {
	t.Helper()
	var out struct {
		Panes []routedPane `json:"panes"`
	}
	if err := json.Unmarshal(mustLayoutCall(t, conn, "layout.read", map[string]any{}, id), &out); err != nil {
		t.Fatalf("decode layout.read: %v", err)
	}
	return out.Panes
}

func TestAPaneKeepsItsSavedConnectionAndRouteOverTheWire(t *testing.T) {
	ws, _ := newLayoutWSServer(t)
	conn := connectWS(t, ws)
	seedWire(t, conn)

	mustLayoutCall(t, conn, "panes.create", map[string]any{
		"id": paneID2, "tabId": tabID1, "cwd": "/srv", "kind": "ssh",
		"endpoint": "deploy@[::1]:2222", "profileId": "profile-loopback",
		"sshHost": "::1", "sshPort": 2222, "sshUser": "deploy", "sizeShare": 0.5,
	}, 1)

	// The SECOND connection is the renderer reloading: the backend is the same
	// process, and this is the read a fresh window draws itself from.
	reloaded := connectWS(t, ws)
	var found *routedPane
	for _, p := range panesOfSnapshot(t, reloaded, 2) {
		if p.ID == paneID2 {
			p := p
			found = &p
		}
	}
	if found == nil {
		t.Fatal("the ssh pane is not in the snapshot a reloaded renderer reads")
	}
	switch {
	case found.ProfileID == nil || *found.ProfileID != "profile-loopback":
		t.Errorf("profileId over the wire = %v, want profile-loopback", found.ProfileID)
	case found.SSHHost == nil || *found.SSHHost != "::1":
		// The bare IPv6 spelling is the whole point: `[::1]` is what the
		// endpoint carries, `::1` is what the profile matched on, and a
		// restore that re-derived one from the other never found it.
		t.Errorf("sshHost over the wire = %v, want ::1 exactly as it was given", found.SSHHost)
	case found.SSHPort == nil || *found.SSHPort != 2222:
		t.Errorf("sshPort over the wire = %v, want 2222", found.SSHPort)
	case found.SSHUser == nil || *found.SSHUser != "deploy":
		t.Errorf("sshUser over the wire = %v, want deploy", found.SSHUser)
	}

	// The ordinary pane beside it: a local row has no connection and no route,
	// and the wire says so with four nulls rather than omitting the keys — a
	// reader that cannot tell "absent" from "null" would have to guess.
	for _, p := range panesOfSnapshot(t, reloaded, 3) {
		if p.ID != paneID1 {
			continue
		}
		if p.ProfileID != nil || p.SSHHost != nil || p.SSHPort != nil || p.SSHUser != nil {
			t.Errorf("a local pane carries a route over the wire: %+v", p)
		}
	}
}

func TestAPaneRouteIsRefusedWhereItCannotBeHonest(t *testing.T) {
	ws, db := newLayoutWSServer(t)
	conn := connectWS(t, ws)
	seedWire(t, conn)

	local := func(extra map[string]any) map[string]any {
		params := map[string]any{
			"id": paneID2, "tabId": tabID1, "cwd": "/srv", "kind": "local", "sizeShare": 1,
		}
		for k, v := range extra {
			params[k] = v
		}
		return params
	}
	ssh := func(extra map[string]any) map[string]any {
		params := map[string]any{
			"id": paneID2, "tabId": tabID1, "cwd": "/srv", "kind": "ssh",
			"endpoint": "deploy@srv-01:22", "sizeShare": 1,
		}
		for k, v := range extra {
			params[k] = v
		}
		return params
	}

	for name, params := range map[string]map[string]any{
		"a local pane naming a connection":         local(map[string]any{"profileId": "profile-srv-01"}),
		"a local pane naming a host":               local(map[string]any{"sshHost": "srv-01"}),
		"a local pane naming a port":               local(map[string]any{"sshPort": 22}),
		"a local pane naming an account":           local(map[string]any{"sshUser": "deploy"}),
		"an ssh pane naming port zero":             ssh(map[string]any{"sshPort": 0}),
		"an ssh pane naming a port above 65535":    ssh(map[string]any{"sshPort": 65536}),
		"an ssh pane whose host is blank":          ssh(map[string]any{"sshHost": "  "}),
		"an ssh pane whose connection id is blank": ssh(map[string]any{"profileId": ""}),
		"an ssh pane with no endpoint at all":      ssh(map[string]any{"endpoint": nil}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, rpcErr := layoutCall(t, conn, "panes.create", params, 1); rpcErr == nil || rpcErr.Code != -32602 {
				t.Fatalf("panes.create with %s = %+v, want -32602", name, rpcErr)
			}
		})
	}
	panes, err := db.Layout().Panes(t.Context(), tabID1)
	if err != nil {
		t.Fatalf("Panes: %v", err)
	}
	if len(panes) != 1 {
		t.Fatalf("panes after the refusals = %d, want the one the tab was created with — nothing may be written before the shape is checked", len(panes))
	}
}
