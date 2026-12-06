package ssh

// The identity of a connection, derived from what is on the wire.
//
// AD-4 gives one SSH connection per (host, port, user, credential principal,
// route), and `PooledSpec.Key` is the one derivation of that key. Two ends need
// it from different material: the helper holds a destination it received
// (proto.SSHDestination), the coordinator holds the target it resolved
// (DialTarget). This file is the ONE conversion between the two spellings of
// that material, so that "which connection is this" cannot be answered twice
// with two values — the failure connkey's own doc records (nocx-oalo1.4.4).
//
// It exists because a forwarding record has to name the connection it runs on
// (nocx-oalo1.21). A profile id cannot: it is the key of an EDITABLE record, so
// two tabs of one profile — connect, change the address, connect again — are
// two connections under one profile id. A pane is bound to `connkey.Key.ID()`,
// the helper's supervisor keys its state by it, and the pool keys the transport
// by it, so a forward naming the same value is a forward whose owner can be
// asked for by name.

import (
	"fmt"
	"strings"

	"github.com/shady2k/nocx/internal/connkey"
	"github.com/shady2k/nocx/internal/helper/proto"
	gossh "golang.org/x/crypto/ssh"
)

// WireConnectionIdentity is the credential component of a destination's
// connection identity, and the ONLY place "which principal is this" is decided
// (nocx-oalo1.4.4). The connection key itself is derived once, in
// PooledSpec.Key, from this string plus the endpoint and the route; two
// derivations of the component would eventually disagree about the one pair of
// destinations that matters: a stored credential is identified by the
// COORDINATOR's reference (which is reminted when the material rotates, so a
// rotated credential cannot reuse a transport authenticated with the old
// secret), and an inline key by the fingerprint of the public half that rides
// in the identity — never by a path, which the helper does not have anyway.
//
// A KEY identity offers a QUEUE, so the principal it identifies is the whole
// queue: its fingerprints joined in offer order, which is what makes two
// coordinators that would offer different keys two different pool entries. An
// entry whose public half cannot be parsed falls back to its reference, so a
// malformed entry still separates the entry it stands for rather than
// collapsing every such destination into one.
func WireConnectionIdentity(id proto.SSHIdentity) string {
	if id.Auth == proto.SSHAuthKey {
		parts := make([]string, 0, len(id.Keys))
		for _, offer := range id.Keys {
			if key, err := gossh.ParsePublicKey(offer.PublicKey); err == nil {
				parts = append(parts, gossh.FingerprintSHA256(key))
				continue
			}
			parts = append(parts, offer.Credential.Ref)
		}
		if len(parts) > 0 {
			return strings.Join(parts, ",")
		}
	}
	return id.CredentialOf().Ref
}

// ConnectionKey derives the identity a destination dials under from the wire
// destination itself: host, port, account, credential principal and the route
// in dial order. It reads the destination and nothing else — no client
// configuration, no host-key callback, no credential material — because naming
// a connection must not be as expensive, or as interruptible, as making one.
//
// The helper's supervisor keys a connection by this from the destination the
// coordinator sent it; `DialTarget.ConnectionKey` answers the same value from
// the target the coordinator resolved, and both go through PooledSpec.Key.
func ConnectionKey(d proto.SSHDestination) connkey.Key {
	return connkey.Key{
		Host:     d.Host,
		Port:     d.Port,
		User:     d.User,
		Identity: WireConnectionIdentity(d.Identity),
		Route:    connectionRouteKey(d.Jumps),
	}
}

// connectionRouteKey renders a destination's route component: each hop through
// the one spelling (`routeComponent`), joined by ">" as the pool's own
// `routeKeyOf` joins it. It is the same renderer over the same fields, which is
// what makes a coordinator's key and a helper's key the same string for one
// destination.
func connectionRouteKey(hops []proto.SSHHop) string {
	if len(hops) == 0 {
		return ""
	}
	parts := make([]string, 0, len(hops))
	for _, hop := range hops {
		parts = append(parts, routeComponent(hop.Host, hop.Port, hop.User, WireConnectionIdentity(hop.Identity)))
	}
	return strings.Join(parts, ">")
}

// routeComponent renders ONE hop into the route component of a connection key:
// its own identity, the same sentence a key's String uses with the route left
// out. It is the one spelling — a route's component is these joined by ">"
// (ssh_pooled.go's routeKeyOf), and a hop's own key uses it too — so the
// rendering is never rewritten wherever a hop is named.
//
// The values are the hop's own identity fields, so a target reached through two
// bastions (or the same bastion with two jump credentials) gets two keys. A hop
// is itself pooled under its own key (ssh_pooled.go's acquireHop), so this
// string is the deduplication that keeps a target-through-a-route entry
// separate from the same target dialled directly or through a different route.
func routeComponent(host string, port int, user, identity string) string {
	if host == "" {
		return ""
	}
	return fmt.Sprintf("%s@%s:%d/%s", user, host, port, identity)
}

// ConnectionKey names the connection a resolved target will dial under — the
// same key the helper derives from the same destination on the wire, so a
// coordinator and a helper name one connection with one value.
func (t DialTarget) ConnectionKey() connkey.Key {
	return ConnectionKey(WireDestination(t))
}
