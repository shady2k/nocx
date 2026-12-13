package update

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/shady2k/nocx/internal/version"
	"golang.org/x/mod/semver"
)

// Manifest is the signed release manifest fetched from GitHub Releases
// (§6 of the distribution-and-updates design).
//
// The raw JSON bytes are verified against a detached signature
// before this struct is populated (see [VerifyManifest]).
type Manifest struct {
	HelperProtocol    string                `json:"helperProtocol,omitempty"`
	ComponentProtocol string                `json:"componentProtocol,omitempty"`
	Version           string                `json:"version"`
	Build             version.BuildIdentity `json:"build"`
	Helpers           []HelperArtifact      `json:"helpers"`
	Released          string                `json:"released"`
	NotesURL          string                `json:"notesUrl"`
	Artifacts         []Artifact            `json:"artifacts"`
}

// HelperArtifact describes a published remote helper in the signed manifest.
type HelperArtifact struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Artifact describes one downloadable update payload.
type Artifact struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Format string `json:"format"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// SignatureAlgorithm is selected by the trusted keyring.
type SignatureAlgorithm string

const (
	Ed25519 SignatureAlgorithm = "ed25519"
	MLDSA65 SignatureAlgorithm = "mldsa-65"

	// ComponentManifestContext separates panel manifests from other uses of an ML-DSA key.
	ComponentManifestContext = "nocx-component-manifest-v1"
)

// ManifestKey is a pinned public key and the algorithm that can verify with it.
type ManifestKey struct {
	Algorithm SignatureAlgorithm
	Bytes     []byte
}

// VerifyManifest checks the detached signature before decoding the manifest.
func VerifyManifest(body []byte, sigBase64 string, keyring []ManifestKey) (*Manifest, error) {
	if err := VerifyManifestSignature(body, sigBase64, keyring); err != nil {
		return nil, err
	}
	return parseManifest(body)
}

// parseManifest decodes a manifest whose detached signature has already been
// verified. It is the one decoder: a caller that needs what the publisher signed
// asks the function that verified the bytes (VerifyManifest, VerifyComponent)
// rather than reading or decoding them again, because the second pass can
// describe a different file than the one the signature covered.
func parseManifest(body []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("manifest parse after signature verification: %w", err)
	}
	return &m, nil
}

// VerifyManifestSignature authenticates the exact bytes with a pinned key.
// It accepts the standard base64 contents of manifest.json.sig, including its
// trailing newline. Errors are safe to log and never include key material.
func VerifyManifestSignature(body []byte, sigBase64 string, keyring []ManifestKey) error {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigBase64))
	if err != nil {
		return fmt.Errorf("manifest signature: invalid base64: %w", err)
	}
	if len(keyring) == 0 {
		return errors.New("manifest signature verification: keyring is empty")
	}
	for _, key := range keyring {
		if key.verifies(body, sig) {
			return nil
		}
	}
	return errors.New("manifest signature verification failed: no key in the keyring validated the signature — the manifest may be forged or the key may have been rotated")
}

func (key ManifestKey) verifies(body, sig []byte) bool {
	switch key.Algorithm {
	case Ed25519:
		return len(key.Bytes) == ed25519.PublicKeySize && ed25519.Verify(ed25519.PublicKey(key.Bytes), body, sig)
	case MLDSA65:
		pub, err := mldsa.NewPublicKey(mldsa.MLDSA65(), key.Bytes)
		return err == nil && mldsa.Verify(pub, body, sig, &mldsa.Options{Context: ComponentManifestContext}) == nil
	default:
		return false
	}
}

// IsNewer returns true when remote is a newer semver than current.
//
// Both versions are normalised to "vMAJOR.MINOR.PATCH" canonical form
// via [semver.Canonical] before comparison. If either version string
// is not valid semver the function returns false (an unparseable
// version is treated as "not newer" rather than panicking).
func IsNewer(current, remote string) bool {
	cur := semver.Canonical("v" + current)
	rem := semver.Canonical("v" + remote)
	if cur == "" || rem == "" {
		return false
	}
	return semver.Compare(rem, cur) > 0
}

// MatchArtifact selects the [Artifact] from the manifest whose
// {OS, Arch, Format} triplet matches id.
//
// The matching rules follow ADR-0007:
//   - An exact match on all three fields wins.
//   - For darwin targets where the runtime reports arm64 or amd64 but
//     the manifest carries universal, the universal entry matches any
//     architecture. An exact-arch match (if present) still wins.
//   - If nothing matches, an error is returned.
func MatchArtifact(artifacts []Artifact, id ArtifactID) (*Artifact, error) {
	// Pass 1: exact match across all three fields.
	for i := range artifacts {
		a := &artifacts[i]
		if a.OS == id.OS && a.Arch == id.Arch && a.Format == id.Format {
			return a, nil
		}
	}

	// Pass 2: darwin universal fallback — a universal artefact
	// matches any darwin architecture.
	if id.OS == "darwin" && id.Arch != "universal" {
		for i := range artifacts {
			a := &artifacts[i]
			if a.OS == "darwin" && a.Arch == "universal" && a.Format == id.Format {
				return a, nil
			}
		}
	}

	return nil, fmt.Errorf("no artifact in manifest matching os=%s arch=%s format=%s", id.OS, id.Arch, id.Format)
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (u *updater) newerNightly(channel Channel, remote *Manifest) bool {
	if channel != ChannelNightly {
		return false
	}
	currentVersion := semver.Canonical("v" + u.currentVersion)
	remoteVersion := semver.Canonical("v" + remote.Version)
	if currentVersion == "" || remoteVersion == "" || semver.Compare(currentVersion, remoteVersion) != 0 {
		return false
	}
	current, candidate := u.currentBuild, remote.Build
	if current.Commit == candidate.Commit {
		return false
	}
	currentTime, valid := buildTime(current)
	if !valid {
		return false
	}
	remoteTime, valid := buildTime(candidate)
	return valid && remoteTime.After(currentTime)
}

// buildTime accepts only complete stamped identities, never dev defaults or
// partial identities. Nightly comparison and certification share this rule.
func buildTime(build version.BuildIdentity) (time.Time, bool) {
	if !fullCommit.MatchString(build.Commit) {
		return time.Time{}, false
	}
	const layout = "2006-01-02T15:04:05Z"
	builtAt, err := time.Parse(layout, build.BuiltAt)
	return builtAt, err == nil && builtAt.Format(layout) == build.BuiltAt
}
