package ssh

import (
	"context"
)

// AskKind is what a person is being asked for on the connection-password
// surface. One surface, two secrets: a connection's password, and the
// passphrase of an encrypted private key the configuration names
// (ADR-zb1e12cx). The spelling is the wire's own (connections.passwordRequest's
// `kind`), so the two cannot drift.
type AskKind string

const (
	// AskPassword asks for the password a connection presents to the server.
	AskPassword AskKind = "password"
	// AskPassphrase asks for the passphrase of one encrypted private key,
	// once, for the attempt that is using it. It is never stored — the answer
	// lives in the coordinator's memory for that attempt only.
	AskPassphrase AskKind = "passphrase"
)

// PasswordRequest names which connection and account a secret is being asked
// for, and WHAT secret. Every prompt must name what it is asking about
// (nocx-s8jn) — a bare "enter password" box is how the wrong password ends up
// in the wrong connection, and a passphrase typed into a password box is the
// same defect one kind over.
type PasswordRequest struct {
	// Kind is the secret wanted. Empty is a password, which is the old
	// caller's meaning and the only kind that existed before ADR-zb1e12cx.
	Kind AskKind
	// Connection is the saved profile's display name; empty for
	// direct-host opens, which do not raise prompts.
	Connection string
	User       string
	Host       string
	// Port is the resolved port, display data for the ask like Host. Zero
	// means the caller did not carry one, which is the old wire.
	Port int
	// Key is the private key file a passphrase belongs to — the coordinator's
	// own naming of it, shown to the person. Empty for a password.
	Key string
	// KeyFingerprint is the SHA256 fingerprint of that key's public half, so
	// the ask can be about a key rather than about a path. Empty for a
	// password.
	KeyFingerprint string
	// Reason says why the secret is being asked for: no password is stored
	// for the connection, the stored one was rejected, or the key is
	// encrypted and no passphrase was stored. Display text, never a code.
	Reason string
}

// PasswordAnswer is the renderer's answer to a PasswordRequest.
type PasswordAnswer struct {
	// Password is the answer's value: the password for AskPassword, the
	// passphrase for AskPassphrase. It is one field because it is one
	// question surface, and the ask's Kind says which secret it is.
	Password string
	// Remember asks the caller to store the answer as a vault secret the
	// profile references (ADR-0017), so the next open is silent. The
	// caller — the connection layer — decides how and where it stores;
	// this package only ever uses Password for the auth attempt. It has no
	// meaning for AskPassphrase: a config-named key's passphrase is asked
	// once per attempt and never stored (ADR-zb1e12cx).
	Remember bool
}

// ConnectionPasswordRequester asks the user for a connection password. The
// same shape as the vault unlock requester (backend asks a renderer and
// blocks for the answer, AD-8: behind an interface, wired at the one
// composition root), so the ssh package never imports transport. The
// connection resolver implements it: it adapts the transport's wire ask
// and does the remember (vault secret + profile reference).
type ConnectionPasswordRequester interface {
	RequestConnectionPassword(ctx context.Context, req PasswordRequest) (PasswordAnswer, error)
}
