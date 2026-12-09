package update

import (
	"crypto/mldsa"
	"encoding/base64"
	"fmt"
)

// componentKeys is the compiled-in set of public keys a COMPONENT manifest may
// be signed by: base64 of the raw 1952-byte ML-DSA-65 public key.
//
// # Why this is a separate keyring from releaseKeys
//
// The panel's fork is a different artifact with a different publisher and its
// own release process; one key that signs both would make a compromise of
// either reach both. The security design is written down with the delivery
// channel (ALX-3202).
//
// The key below is the one `shady2k/davish` publishes its component releases
// with; the publishing side is that fork's `docs/panel-release.md`, on the
// `feat/panel-transport` branch until it reaches its `main`. The seed that
// signs them lives in the team's secret store and never here — a release
// carries signatures, not key material.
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
var componentKeys = []string{
	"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",
}

// ComponentKeyring decodes the compiled-in component keys. An empty result with
// a nil error is the documented "no delivery channel in this build"; a
// malformed entry is an error, because a keyring nobody can decode must not
// quietly become an empty one.
func ComponentKeyring() ([]ManifestKey, error) {
	keys := make([]ManifestKey, 0, len(componentKeys))
	for i, enc := range componentKeys {
		raw, err := base64.StdEncoding.DecodeString(enc)
		if err != nil {
			return nil, fmt.Errorf("component keyring: key %d is not valid base64: %w", i, err)
		}
		if len(raw) != mldsa.MLDSA65PublicKeySize {
			return nil, fmt.Errorf("component keyring: key %d decodes to %d bytes, want %d",
				i, len(raw), mldsa.MLDSA65PublicKeySize)
		}
		keys = append(keys, ManifestKey{Algorithm: MLDSA65, Bytes: raw})
	}
	return keys, nil
}
