package sudoask

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

// The askpass wire is deliberately tiny, because it is the one place the
// password crosses a process boundary on the host.
//
//	askpass → broker   one line:  {"v":1,"plan":"<ticket id>"}\n
//	broker  → askpass  EITHER nothing and EOF (refused, revoked, cancelled)
//	                   OR     uint16 big-endian length, then that many bytes
//
// The prompt sudo passes in argv[1] is never sent: what the card says comes
// from the plan the server prepared, not from text a process chose.
// Everything after the first reply is EOF — there is no second frame to
// confuse with the first — and a refusal carries NO reason, so a caller that
// is not the sudo this ticket belongs to learns nothing about why.

// WireVersion is the askpass wire's version. A mismatch is a refusal: the
// helper generation that offers the entry point and the one that serves it
// are one build, and a skewed pair does not get to prompt (the owner's design
// rule: old generations never enable the interactive mode).
const WireVersion = 1

// MaxSecretBytes is the longest password this channel carries. It is NOT sudo's
// limit in general: ALX-2846 measured 256 on one sudo build and one PAM
// stack, and the verified range is all this constant claims. Longer input is
// REJECTED at the card, never truncated, because a truncated password is a
// wrong password the person cannot find.
const MaxSecretBytes = 255

// maxHelloBytes bounds the first line; a legitimate hello is under 80.
const maxHelloBytes = 128

// askpassPrefix names the entry point: sudo runs `<dir>/askpass-<ticket id>`
// and the program reads its own ticket out of argv[0], so the identity travels
// by path (ALX-2846: nothing inherited above fd 2 survives sudo).
const askpassPrefix = "askpass-"

// socketSuffix names a ticket's socket beside its entry point.
const socketSuffix = ".sock"

// idEncoding is lower-case base32 without padding: path-safe on every OS, and
// a case-insensitive filesystem cannot make two ids collide.
var idEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// newID mints 128 random bits. It is the ONLY thing standing between a
// process that can list the directory and a ticket it did not start, so it is
// not derived from anything observable.
func newID() (string, error) {
	var raw [16]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return "", fmt.Errorf("sudoask: mint id: %w", err)
	}
	return strings.ToLower(idEncoding.EncodeToString(raw[:])), nil
}

// ValidRequestID reports whether id has the broker's request ID format.
func ValidRequestID(id string) bool { return validID(id) }

// validID is the shape newID produces. Both ends check it before using it in
// a path, so a hostile argv[0] cannot walk out of the directory.
func validID(id string) bool {
	if len(id) != 26 {
		return false
	}
	for _, c := range id {
		if (c < 'a' || c > 'z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

// ErrInvalidSecret is a password this channel will not carry.
var ErrInvalidSecret = errors.New("sudoask: the password is empty, too long, or holds NUL, CR or LF")

// ValidateSecret is the one validation of what the card may submit. NUL ends the
// string inside sudo, CR and LF end the line the askpass protocol is made of,
// and an empty reply is sudo's "no password was provided" — none of them are a
// password the person meant.
func ValidateSecret(secret []byte) error {
	if len(secret) == 0 || len(secret) > MaxSecretBytes {
		return ErrInvalidSecret
	}
	for _, b := range secret {
		if b == 0 || b == '\r' || b == '\n' {
			return ErrInvalidSecret
		}
	}
	return nil
}

// frameSecret is the reply a granted prompt gets.
func frameSecret(secret []byte) []byte {
	out := make([]byte, 2+len(secret))
	binary.BigEndian.PutUint16(out, uint16(len(secret))) //nolint:gosec // bounded by MaxSecretBytes
	copy(out[2:], secret)
	return out
}

// zero overwrites a secret this package holds. It is a courtesy to the next
// reader of the heap, not a promise: the JSON the renderer sent, the string
// the field held and the runtime's own copies are not ours to wipe, and the
// design does not claim they are.
func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
