package ssh

import (
	"fmt"
	"strings"
)

// Domain error markers for the SSH package. Each wraps a distinguishable
// type the UI layer can switch on to surface the right user-facing action
// (e.g. "unknown host — add to known_hosts?", "wrong key — try another?").

// ErrAuthFailed is returned when none of the supplied auth methods succeeded.
type ErrAuthFailed struct {
	User string
	Host string
	// Jump is the position, in the route's DIAL order, of the step whose
	// handshake failed: 1 is the hop connected first from this machine, and 0
	// is the destination (or a route nobody numbered).
	//
	// It is here because the sentence a person reads must name the machine a
	// server refused, and the refused address cannot answer that: two steps of
	// one route can share a host and an account and differ only in port, so a
	// reader matching addresses attributes the refusal to whichever it finds
	// first (ALX-3630 review). The dial knows the position it is dialing, so it
	// reports it.
	Jump int
	Err  error
}

func (e *ErrAuthFailed) Error() string {
	return fmt.Sprintf("ssh authentication failed for %s@%s: %v", e.User, e.Host, e.Err)
}

func (e *ErrAuthFailed) Unwrap() error { return e.Err }

// ErrAuthRejected is the far side's DEFINITIVE answer that the credential it was
// offered is not one it accepts, rebuilt on this side of the helper's wire.
//
// It exists beside ErrAuthFailed rather than instead of it, and the difference
// is what a caller DOES with it: ErrAuthFailed says "none of the methods this
// process tried succeeded", which a retry can sometimes change (a transient
// transport failure inside the handshake reaches it too); ErrAuthRejected says
// "the server answered no", which no second attempt can change. `no supported
// methods remain` is the server saying stop, and a terminal that turns one
// gesture into four handshakes can get a person locked out of their own host by
// fail2ban, MaxAuthTries or pam_faillock (nocx-1ebrs.18).
//
// Error preserves the helper's account of what it would not accept when supplied.
type ErrAuthRejected struct {
	// Host and User name the endpoint the answer is about. They are the
	// coordinator's resolved values and not a second parse of the message.
	//
	// THE ENDPOINT, NOT NECESSARILY THE DESTINATION: a probe dials every hop of
	// a route, and a bastion's refusal belongs to the bastion — naming the
	// destination there sends a person to check a machine the server never
	// refused (ALX-3630 review). Jump says which step it was.
	Host string
	User string
	// Jump is the refused step's position in dial order — 1-based among the
	// destination's jump hops, 0 for the destination itself, and 0 as well when
	// the refusal named no step at all. It is the index RouteStep.Jump uses, so
	// the step's credential facts can be looked up rather than re-derived.
	Jump int
	// Reason is the helper's sentence.
	Reason string
}

func (e *ErrAuthRejected) Error() string {
	if strings.TrimSpace(e.Reason) == "" {
		return "the SSH server rejected the sign-in"
	}
	return e.Reason
}

// ErrNoAuthMethod is returned when the connection had nothing to authenticate
// with: the auth method it names has no material behind it. It is a
// configuration answer, not a server one, and it is deliberately separate from
// ErrAuthFailed — the server rejecting a password and nocx never sending one
// are different problems with different fixes, and reporting the second as the
// first sends the user to look at the host.
//
// Reported from the running app: a connection set to publicKey whose
// credential held no key produced "attempted methods [none], no supported
// methods remain" — the Go library naming its own internals to a user whose
// actual problem was an empty credential.
type ErrNoAuthMethod struct {
	User string
	Host string
	// Mode is the auth method the connection names: publicKey, password,
	// agent, keyboardInteractive, or "" for auto.
	Mode string
}

func (e *ErrNoAuthMethod) Error() string {
	switch e.Mode {
	case "publicKey":
		return fmt.Sprintf(
			"no private key to offer %s@%s: this connection is set to key authentication and no key is stored for it",
			e.User, e.Host,
		)
	case "password":
		return fmt.Sprintf(
			"no password to offer %s@%s: this connection is set to password authentication and no password is stored for it",
			e.User, e.Host,
		)
	case "agent":
		return fmt.Sprintf(
			"no agent to ask for %s@%s: this connection is set to agent authentication and no SSH agent is reachable (SSH_AUTH_SOCK is unset or empty)",
			e.User, e.Host,
		)
	default:
		return fmt.Sprintf(
			"nothing to authenticate %s@%s with: no key, no password and no reachable agent",
			e.User, e.Host,
		)
	}
}

// ErrHostKeyMismatch is returned when the host key presented by the remote
// does not match the one recorded in known_hosts.
type ErrHostKeyMismatch struct {
	Addr string
	// KnownHostsAddr is the storage identity used for this route. It equals
	// Addr for direct connections and is an opaque route identity for a
	// target reached through one or more jump hosts.
	KnownHostsAddr string
	KeyAlgo        string
	Fingerprint    string
	// Expected holds the fingerprint(s) recorded in known_hosts. A host
	// with several entries (key rotation) yields a comma-joined list.
	Expected string
	// Key is the wire-format marshalled offered public key — public
	// material, carried so the accept path can append it to known_hosts
	// without re-probing.
	Key []byte
}

func (e *ErrHostKeyMismatch) Error() string {
	return fmt.Sprintf("host key mismatch for %s: got %s, expected %s",
		e.Addr, e.Fingerprint, e.Expected)
}

// ErrHostKeyPinMismatch is returned when a host presents a different key
// from the caller's approved fingerprint. Unlike ErrHostKeyMismatch, this
// does not reject the host's ordinary known_hosts trust decision.
type ErrHostKeyPinMismatch struct {
	Addr        string
	KeyAlgo     string
	Fingerprint string
	Expected    string
	Key         []byte
}

func (e *ErrHostKeyPinMismatch) Error() string {
	return "the host key does not match the approved fingerprint"
}

// ErrUnknownHostKey is returned when the remote host is not present in
// known_hosts at all. The UI should prompt the user to accept and add it.
type ErrUnknownHostKey struct {
	Addr    string
	KeyAlgo string
	// KnownHostsAddr is the storage identity used for this route. It equals
	// Addr for direct connections and is an opaque route identity for a
	// target reached through one or more jump hosts.
	KnownHostsAddr string
	Fingerprint    string
	// Key is the wire-format marshalled offered public key — public
	// material, carried so the accept path can append it to known_hosts
	// without re-probing.
	Key []byte
}

func (e *ErrUnknownHostKey) Error() string {
	return fmt.Sprintf("unknown host key for %s: %s %s",
		e.Addr, e.KeyAlgo, e.Fingerprint)
}

// ErrKnownHostsParse is returned when this machine's known_hosts store cannot
// be read or does not parse, and it is deliberately NOT ErrUnknownHostKey.
//
// The two used to be one answer, and that was the defect: a store knownhosts
// refuses was reported as first contact, so every host on the machine read as a
// host nobody had ever trusted and nocx offered the mild accept for a file
// whose meaning it had never established. Accepting a key then writes into the
// same file that cannot be read, so the "trust" lands where nothing will ever
// verify it.
//
// A store we cannot read is a refusal a retry cannot change: the fix is a
// person editing the file, never another handshake. That is why it is a typed
// error of its own — the connection surface tells it apart from first contact
// and from a changed key, and nothing retries from it.
//
// Line is 1-based and names the offending line when the failure is tied to one.
// It is zero when the whole file could not be read (a permission, a directory
// in its place): there is no line to blame, and inventing one would send a
// person to edit content that is not the problem.
type ErrKnownHostsParse struct {
	Path string
	Line int
	Err  error
}

func (e *ErrKnownHostsParse) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("known_hosts %s:%d does not parse: %v", e.Path, e.Line, e.Err)
	}
	return fmt.Sprintf("known_hosts %s cannot be read: %v", e.Path, e.Err)
}

func (e *ErrKnownHostsParse) Unwrap() error { return e.Err }

// ErrEncryptedKey is returned when a private key requires a passphrase.
type ErrEncryptedKey struct {
	Path string
}

func (e *ErrEncryptedKey) Error() string {
	return fmt.Sprintf("private key %s is encrypted and requires a passphrase (not supported)", e.Path)
}

// ErrCredentialAuthorizationFailed is returned when a linked credential is not
// authorized for the resolved endpoint. The credential may only be spent on the
// endpoint its profile identifies (computed authorization, replacing the old
// host-bound check). Matching uses the resolved hostname and effective port
// after ~/.ssh/config merge — never the alias the renderer chose.
type ErrCredentialAuthorizationFailed struct {
	CredentialID string
	Expected     string // endpoint the credential is authorized for
	ResolvedHost string
	ResolvedPort int
	Jump         bool
}

func (e *ErrCredentialAuthorizationFailed) Error() string {
	hop := "target"
	if e.Jump {
		hop = "jump host"
	}
	return fmt.Sprintf(
		"credential %s is authorized for %s but the %s resolves to %s:%d — refusing to submit it",
		e.CredentialID, e.Expected, hop, e.ResolvedHost, e.ResolvedPort,
	)
}
