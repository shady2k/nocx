package transport

// The durable claim an open writes before its first irreversible effect
// (design §5.2, L7; ALX-2174).
//
// A CLAIM IS PER CARRIER, NOT PER REQUEST. The integrated attempt and the plain
// fallback are two shells on two machines: the far helper's id space settles
// one key, this machine's helper settles the other. The claim therefore records
// the generation of the helper that will run the spawn, and the open that
// writes it does so immediately before the RPC — not before the dial, when
// nobody yet knows which helper (or route) will be asked.
//
// THE ROW NAMES A REQUEST, NOT A SESSION: Generation stays empty. Address,
// account, profile, route, fingerprint and helper command are the route back,
// so a restart can ask the RIGHT machine whether the request is over.

import (
	"context"
	"fmt"
	"sync"

	"github.com/shady2k/nocx/internal/content"
)

// DurableSpawnClaim is one open's two keys and the one writer that records
// them. A key is written by the carrier that is about to spend it and can be
// routed again after an explicit refusal before admission.
type DurableSpawnClaim struct {
	key         string
	plainKey    string
	workspaceID string
	paneID      string
	write       func(context.Context, content.Session) error
	remove      func(context.Context, string) error

	mu      sync.Mutex
	written map[string]bool
}

func newDurableSpawnClaim(key, workspaceID, paneID string, write func(context.Context, content.Session) error, remove func(context.Context, string) error) *DurableSpawnClaim {
	return &DurableSpawnClaim{
		key: key, plainKey: key + "-plain",
		workspaceID: workspaceID, paneID: paneID, write: write, remove: remove,
		written: make(map[string]bool, 2),
	}
}

// ReleaseRefusedSpawnClaim withdraws the recorded route after the helper
// explicitly refused admission before creating a session. A retry records its
// own route before sending the same key to another generation.
func ReleaseRefusedSpawnClaim(ctx context.Context, key string) error {
	c, ok := DurableSpawnClaimFrom(ctx)
	if !ok {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.written[key] {
		return nil
	}
	if err := c.remove(ctx, key); err != nil {
		return err
	}
	delete(c.written, key)
	return nil
}

// Key is the integrated attempt's key.
func (c *DurableSpawnClaim) Key() string {
	if c == nil {
		return ""
	}
	return c.key
}

// PlainKey is the fallback's key: one more request on one more shell.
func (c *DurableSpawnClaim) PlainKey() string {
	if c == nil {
		return ""
	}
	return c.plainKey
}

// Written answers whether this key's row exists. A written claim is never
// deleted by the open that wrote it: its helper, or reconciliation, is the
// party that must confirm the request is over.
func (c *DurableSpawnClaim) Written(id string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.written[id]
}

func (c *DurableSpawnClaim) writeRow(ctx context.Context, sess content.Session) error {
	if c == nil || c.write == nil {
		return nil
	}
	if sess.ID != c.key && sess.ID != c.plainKey {
		return fmt.Errorf("transport: claim %q is not one of this open's keys", sess.ID)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.written[sess.ID] {
		return nil
	}
	sess.WorkspaceID = c.workspaceID
	sess.PaneID = c.paneID
	if err := c.write(ctx, sess); err != nil {
		return err
	}
	c.written[sess.ID] = true
	return nil
}

type durableSpawnClaimKey struct{}

func withDurableSpawnClaim(ctx context.Context, c *DurableSpawnClaim) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, durableSpawnClaimKey{}, c)
}

// DurableSpawnClaimFrom returns the open's claim, when it has one.
func DurableSpawnClaimFrom(ctx context.Context) (*DurableSpawnClaim, bool) {
	c, ok := ctx.Value(durableSpawnClaimKey{}).(*DurableSpawnClaim)
	return c, ok && c != nil
}

// WriteSpawnClaim records the claim row for this request immediately before the
// spawn that spends it. The ID must be the integrated key or its plain
// sibling; the workspace and pane are the open's own and are filled here so no
// carrier has to restate them.
func WriteSpawnClaim(ctx context.Context, sess content.Session) error {
	c, ok := DurableSpawnClaimFrom(ctx)
	if !ok {
		return nil
	}
	return c.writeRow(ctx, sess)
}
