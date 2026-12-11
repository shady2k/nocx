package app

import (
	"context"
	"crypto/rand"
	"sync"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/ssh"
)

// attemptRegistry authorizes a config-key question only while its pane open is
// live (ADR-zb1e12cx). An attempt ID keeps identical simultaneous opens and
// background reconnects from borrowing each other's permission.
type attemptRegistry struct {
	mu   sync.Mutex
	live map[string]*attemptRecord
}

type attemptRecord struct {
	ctx   context.Context
	keys  map[attemptEndpoint]map[string]bool
	asked map[string]bool
}

type attemptEndpoint struct {
	host, user, connection, profileID string
	port                              int
}

func (r *attemptRegistry) begin(ctx context.Context, target ssh.DialTarget) (string, func()) {
	if r == nil {
		return "", func() {}
	}
	id := rand.Text()
	ctx, cancel := context.WithCancel(ctx)
	rec := &attemptRecord{
		ctx: ctx, keys: make(map[attemptEndpoint]map[string]bool), asked: make(map[string]bool),
	}
	rec.addKeys(target.DialEndpoint)
	for _, hop := range target.Route {
		// The helper describes a hop by its address and account.
		hop.ConnectionName, hop.ProfileID = "", ""
		rec.addKeys(hop)
	}
	r.mu.Lock()
	if r.live == nil {
		r.live = make(map[string]*attemptRecord)
	}
	r.live[id] = rec
	r.mu.Unlock()
	return id, func() {
		cancel()
		r.mu.Lock()
		delete(r.live, id)
		r.mu.Unlock()
	}
}

func (r *attemptRecord) addKeys(ep ssh.DialEndpoint) {
	endpoint := attemptEndpoint{
		host: ep.Host, user: ep.User, port: ep.Port,
		connection: ep.ConnectionName, profileID: ep.ProfileID,
	}
	for _, key := range ep.Keys {
		if key.Credential.Kind() != ssh.CredentialFile || key.Passphrase.Kind() != "" {
			continue
		}
		if r.keys[endpoint] == nil {
			r.keys[endpoint] = make(map[string]bool)
		}
		r.keys[endpoint][key.Credential.String()] = true
	}
}

// claimAsk consumes the question before any renderer can see it. It returns
// the pane's lifetime so a reverse request cannot hold a prompt open after
// its pane has gone, even if the helper is still finishing a shared dial.
func (r *attemptRegistry) claimAsk(ref string, at *proto.SignAttempt) (context.Context, bool) {
	if r == nil || at == nil || at.ID == "" || !at.Interactive {
		return nil, false
	}
	endpoint := attemptEndpoint{
		host: at.Host, user: at.User, port: at.Port,
		connection: at.Connection, profileID: at.ProfileID,
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.live[at.ID]
	if rec == nil || rec.ctx.Err() != nil || !rec.keys[endpoint][ref] || rec.asked[ref] {
		return nil, false
	}
	rec.asked[ref] = true
	return rec.ctx, true
}
