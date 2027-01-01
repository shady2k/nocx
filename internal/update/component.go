package update

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"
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
	// and ComponentSignature is its detached ML-DSA-65 signature (FIPS 204,
	// `crypto/mldsa`, ALX-3227/ALX-3202 — ed25519 is refused for a component).
	// The two names are the ones nocx's own release uses, so one reader knows
	// both; the algorithm is not the same and is never read from the bytes —
	// it comes from the compiled key in `component_keys.go`.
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

// ComponentTooOld reports whether have is older than floor. An empty floor
// disables the check; an empty version is treated as too old because a copy
// that cannot name its version cannot satisfy the floor.
func ComponentTooOld(version, floor string) bool {
	if floor == "" {
		return false
	}
	if version == "" {
		return true
	}
	return !ComponentAtLeast(version, floor)
}

// ComponentAtLeast reports whether have is want or newer, comparing the version
// spellings a component manifest may carry: runs of digits compare as numbers,
// the rest as text, and a version that runs out first is the older one.
func ComponentAtLeast(have, want string) bool {
	h, w := versionSegments(have), versionSegments(want)
	for i := 0; i < len(h) && i < len(w); i++ {
		a, b := h[i], w[i]
		if a == b {
			continue
		}
		if an, aerr := strconv.Atoi(a); aerr == nil {
			if bn, berr := strconv.Atoi(b); berr == nil {
				return an > bn
			}
			// A number and a word at the same place: the number names a versioned
			// part (1.16.0-panel.2), the word a pre-release label (1.16.0-rc).
			// The number is the newer spelling.
			return true
		}
		if _, berr := strconv.Atoi(b); berr == nil {
			return false
		}
		return a > b
	}
	return len(h) >= len(w)
}

// versionSegments splits a version on anything that is not a letter or a digit:
// `1.16.0-panel.2` is 1,16,0,panel,2 — the units a component release bumps.
func versionSegments(v string) []string {
	return strings.FieldsFunc(strings.TrimSpace(v), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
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
//
// It answers the manifest it verified (nocx-e6kmg.44). A caller that needs
// something the publisher signed — the version, above all — reads it from this
// answer rather than decoding the same bytes a second time: a second read can
// describe a different file, and a second decode can only disagree with the one
// the signature was checked against.
func VerifyComponent(body []byte, sigBase64 string, keyring []ManifestKey, protocol string, id ArtifactID, binaryPath string) (*Manifest, error) {
	if protocol == "" {
		return nil, componentFailure("compatibility", errors.New("this build declares no component protocol"))
	}
	manifest, err := VerifyManifest(body, sigBase64, keyring)
	if err != nil {
		return nil, componentFailure("signature", err)
	}
	if manifest.ComponentProtocol != protocol {
		return nil, componentFailure("compatibility", fmt.Errorf("the component speaks %q, this build serves %q",
			manifest.ComponentProtocol, protocol))
	}
	artifact, err := MatchArtifact(manifest.Artifacts, id)
	if err != nil {
		return nil, componentFailure("compatibility", err)
	}
	want, err := normaliseSHA256(artifact.SHA256)
	if err != nil {
		return nil, componentFailure("sha256", err)
	}
	got, err := hashRegularFile(binaryPath)
	if err != nil {
		return nil, componentFailure("read", err)
	}
	if got != want {
		return nil, componentFailure("sha256", fmt.Errorf("%s does not match the signed manifest", binaryPath))
	}
	return manifest, nil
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
