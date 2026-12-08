package update

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/mod/semver"
)

// The panel's component is a separate artifact with its own signed manifest:
// the same shape as nocx's own release manifest (manifest.go), because the
// mechanism that already verifies one must be the mechanism that verifies the
// other (AD-8). What differs is only WHAT the manifest describes.
//
// # Why compatibility is an exact identity and not a version range
//
// The component talks to this process over a socket with a fixed frame schema
// (serverpanel/bridge.go). A "minimum version" would let a new component meet
// an old bridge and fail at the first frame, in the user's panel, with a
// timeout. The component declares the protocol it speaks; this build declares
// the one it serves; anything else is refused before a process starts. That
// number moves in the same commit that moves the bridge.
const (
	// ComponentFormat is the artifact format a launchable component uses: one
	// executable file, not a tarball. A component that later needs resources
	// beside the binary is a new format and a deliberate change, not an
	// accidental one.
	ComponentFormat = "binary"

	// ComponentBinary is the file name the cache expects inside a version
	// directory. It is the launcher's argv[0] and nothing else reads it.
	ComponentBinary = "davish"

	// ComponentManifest is the signed manifest's file name inside the cache,
	// and ComponentSignature is its detached ed25519 signature — the same two
	// names nocx's own release uses, so one reader knows both.
	ComponentManifest  = "manifest.json"
	ComponentSignature = "manifest.json.sig"
)

// ComponentID is the artifact identity a component cache resolves for: this
// platform and the launchable format.
func ComponentID(goos, goarch string) ArtifactID {
	return ArtifactID{OS: goos, Arch: goarch, Format: ComponentFormat}
}

// ComponentError names which check refused a component. A person reads the
// panel's sentence and an operator reads the log, and "the component did not
// verify" is not an answer either of them can act on.
type ComponentError struct {
	// Check is "signature", "compatibility", "sha256" or "read".
	Check string
	// Err is the underlying cause, safe to log: it carries no key material.
	Err error
}

func (e *ComponentError) Error() string { return "component " + e.Check + ": " + e.Err.Error() }
func (e *ComponentError) Unwrap() error { return e.Err }

func componentFailure(check string, err error) error {
	return &ComponentError{Check: check, Err: err}
}

// VerifyComponent checks a component's signed manifest and the bytes on disk
// before anything is activated or started.
//
// The order is the contract: the signature is verified over the raw bytes
// BEFORE the manifest is parsed (VerifyManifest), so nothing a forger wrote is
// ever read as configuration; compatibility is checked before the hash, so an
// incompatible component is refused without hashing tens of megabytes; and the
// hash is checked last, because it is the expensive one and the only one that
// can change without the signature changing.
//
// protocol is the identity THIS build serves. An empty protocol is a wiring
// defect, not "accept anything": a component verified against no compatibility
// rule is a component nobody checked.
func VerifyComponent(body []byte, sigBase64 string, keyring []ed25519.PublicKey, protocol string, id ArtifactID, binaryPath string) error {
	if protocol == "" {
		return componentFailure("compatibility", errors.New("this build declares no component protocol"))
	}
	manifest, err := VerifyManifest(body, sigBase64, keyring)
	if err != nil {
		return componentFailure("signature", err)
	}
	if manifest.ComponentProtocol != protocol {
		return componentFailure("compatibility", fmt.Errorf("the component speaks %q, this build serves %q",
			manifest.ComponentProtocol, protocol))
	}
	artifact, err := MatchArtifact(manifest.Artifacts, id)
	if err != nil {
		return componentFailure("compatibility", err)
	}
	want, err := normaliseSHA256(artifact.SHA256)
	if err != nil {
		return componentFailure("sha256", err)
	}
	got, err := hashRegularFile(binaryPath)
	if err != nil {
		return componentFailure("read", err)
	}
	if got != want {
		return componentFailure("sha256", fmt.Errorf("%s does not match the signed manifest", binaryPath))
	}
	return nil
}

// VerifyComponentManifest parses a manifest that has already been verified, for
// a caller that needs the version or the download URL before the bytes exist.
// It is VerifyManifest with the component-specific checks that do not need the
// file: an empty protocol is still a refused component.
func VerifyComponentManifest(body []byte, sigBase64 string, keyring []ed25519.PublicKey, id ArtifactID) (*Manifest, *Artifact, error) {
	manifest, err := VerifyManifest(body, sigBase64, keyring)
	if err != nil {
		return nil, nil, componentFailure("signature", err)
	}
	if manifest.ComponentProtocol == "" {
		return nil, nil, componentFailure("compatibility", errors.New("the manifest names no component protocol"))
	}
	if manifest.Version == "" || !semver.IsValid("v"+manifest.Version) {
		return nil, nil, componentFailure("compatibility", fmt.Errorf("the manifest version %q is not a version", manifest.Version))
	}
	artifact, err := MatchArtifact(manifest.Artifacts, id)
	if err != nil {
		return nil, nil, componentFailure("compatibility", err)
	}
	if _, err := normaliseSHA256(artifact.SHA256); err != nil {
		return nil, nil, componentFailure("sha256", err)
	}
	return manifest, artifact, nil
}

// normaliseSHA256 is the one reader of the manifest's hash spelling: hex, case
// insensitive, exactly 64 characters. A manifest carrying something else is
// refused rather than compared loosely — a "hash" that is not a hash is a
// signature that signed nothing.
func normaliseSHA256(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != sha256.Size*2 {
		return "", fmt.Errorf("the manifest's sha256 is %d characters, want %d", len(s), sha256.Size*2)
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", fmt.Errorf("the manifest's sha256 is not hex: %w", err)
	}
	return s, nil
}

// hashRegularFile hashes a file that must be a regular file and must not be a
// symlink.
//
// A SYMLINK IS A REFUSAL, NOT A SHORTcut. The verified copy is the thing that
// runs; a link lets somebody who can write the cache directory point the
// verified path at bytes nobody signed, between two launches, without touching
// the manifest. The launcher runs this check on every start for exactly that
// reason, so it has to be the check the hash is computed through.
func hashRegularFile(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symlink", path)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path) //nolint:gosec // the path is a verified cache entry
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// DecodeSignature turns the bytes of a stored `.sig` file into the base64 text
// VerifyManifest reads, tolerating the trailing newline every text file has.
// One reader, because a signature with a stray "\n" is a signature that fails
// to verify for a reason nobody enjoys diagnosing.
func DecodeSignature(raw []byte) string {
	return strings.TrimSpace(string(raw))
}
