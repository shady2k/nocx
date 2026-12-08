package update

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
)

// componentKeys is the compiled-in set of public keys a COMPONENT manifest may
// be signed by: base64 of the raw 32-byte ed25519 public key, the same encoding
// releaseKeys uses.
//
// # Why this is a separate keyring from releaseKeys, and separately empty
//
// The panel's fork is a different artifact with a different publisher and its
// own release process; one key that signs both would make a compromise of
// either reach both. The security design is written down with the delivery
// channel the owner decides (ALX-3202), and until that decision exists this
// list is EMPTY ON PURPOSE.
//
// # What an empty list means, and what it must never mean
//
// Empty is "this build has no component delivery channel", not "accept
// anything": the composition root reads the list, sees nothing, and configures
// no cache at all — so the panel falls back to a copy from the environment or
// PATH and offers no download. It must never become a wildcard, an optional
// signature, or a key fetched at runtime: a verification that can be satisfied
// by whoever serves the bytes is not a verification.
//
// A rotation ADDS a line here — the same rule as releaseKeys, for the same
// reason: a build that only knew key A cannot authenticate a manifest signed
// solely by key B, so the old line stays until every install that needs it has
// upgraded past a release carrying both.
var componentKeys = []string{}

// ComponentKeyring decodes the compiled-in component keys. An empty result with
// a nil error is the documented "no delivery channel in this build"; a
// malformed entry is an error, because a keyring nobody can decode must not
// quietly become an empty one.
func ComponentKeyring() ([]ed25519.PublicKey, error) {
	keys := make([]ed25519.PublicKey, 0, len(componentKeys))
	for i, enc := range componentKeys {
		raw, err := base64.StdEncoding.DecodeString(enc)
		if err != nil {
			return nil, fmt.Errorf("component keyring: key %d is not valid base64: %w", i, err)
		}
		if len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("component keyring: key %d decodes to %d bytes, want %d",
				i, len(raw), ed25519.PublicKeySize)
		}
		keys = append(keys, ed25519.PublicKey(raw))
	}
	return keys, nil
}
