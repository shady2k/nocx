package update

// Installing the panel's component: fetch its signed manifest, fetch the
// artifact the manifest describes, verify it, and let the cache activate it.
//
// # What this file does NOT own
//
// Nothing here checks a signature, hashes a binary, resumes a download or
// renames a directory. VerifyManifest already verifies bytes with a pinned
// keyring, DownloadFile already resumes and checks the declared size and hash,
// ComponentCache already stages, verifies and renames. This file is the ORDER
// of those four, and the order is the whole security story: signature before
// parse, compatibility before download, hash before activation, activation
// before a process starts.
//
// # Why the channel can be absent, and what absence means
//
// Where a component comes from and who signs it is the owner's decision
// (ALX-3202). Until it exists, this build has no channel and no keyring, and
// `ErrNoComponentChannel` is the honest answer — never "download from a guess".
// The tests serve a channel from httptest with a key they generate; production
// has neither until the decision lands, and that is a configuration, not a
// missing feature.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// InstallPhase is the step an install is in. A person watches three sentences
// — downloading, verifying, starting — and every one of them names work that
// is actually happening at that moment.
type InstallPhase string

const (
	// PhaseDownloading is bytes arriving.
	PhaseDownloading InstallPhase = "downloading"
	// PhaseVerifying is the checks over the bytes that already arrived:
	// signature, compatibility, SHA-256.
	PhaseVerifying InstallPhase = "verifying"
)

// InstallProgress is one report of an install in flight.
type InstallProgress struct {
	Phase InstallPhase
	Done  int64
	Total int64
}

// ErrNoComponentChannel is the refusal of a build that was compiled without a
// delivery channel or without a component keyring. It is a named error so the
// panel can say "there is nowhere to download this from" instead of offering a
// download that cannot work.
var ErrNoComponentChannel = errors.New("this build has no component delivery channel")

// ErrInstallInProgress is answered to a second install request while one is
// running. Idempotent, not parallel: two downloads writing two staging
// directories race for the same version directory, and one of them loses
// bytes the other already verified.
var ErrInstallInProgress = errors.New("a component install is already running")

// ErrLocalInstall identifies an installation that failed on the local machine.
var ErrLocalInstall = errors.New("local component installation failed")

// ErrCacheConflict means the existing verified copy differs from the download.
var ErrCacheConflict = errors.New("cached component manifest conflicts")

// ErrMarkerWrite means the installed version marker could not be written.
var ErrMarkerWrite = errors.New("component marker write failed")

const (
	// componentManifestLimit bounds the manifest body. A signed JSON document
	// of a few kilobytes; anything larger is not this document.
	componentManifestLimit = 1 << 20
	// componentSignatureLimit bounds the detached signature. ML-DSA-65 uses
	// 4412 base64 characters plus the file’s trailing newline.
	componentSignatureLimit = 8 << 10
	// componentChannelTimeout bounds the two small fetches, which are the ones
	// that can hang before a byte of the artifact arrives.
	componentChannelTimeout = 30 * time.Second
)

// ComponentInstaller installs one component into one verified cache.
type ComponentInstaller struct {
	// Cache is the verified cache the component is activated into. Its Keys and
	// Protocol are the ones the installation is checked against — there is no
	// second configuration here to disagree with it.
	Cache ComponentCache
	// BaseURL is the directory the channel serves `manifest.json` and
	// `manifest.json.sig` from. Empty means this build has no channel.
	BaseURL string
	// Client fetches the artifact. Nil means DownloadClient: phase timeouts and
	// a stall timer, never one total bound over a 20 MB body.
	Client *http.Client
	// MinVersion is the oldest component version this build accepts. Empty
	// disables the floor check.
	MinVersion string
}

// Install fetches, verifies and activates the component the channel serves. It
// answers the installed version.
//
// `progress`, when not nil, is called as the install advances. It is the
// CALLER's callback rather than a field of this value for one reason: the
// installer is shared by the process while an install belongs to one request,
// and a field written per call would hand one tab's numbers to the next tab's
// callback. It is never the source of truth — a caller that passes nil still
// gets a correct install.
//
// A FAILED INSTALL LEAVES THE PREVIOUS COPY ALONE. Every write happens in a
// staging directory the cache will not launch; only a fully verified staging
// directory is renamed into place. An interrupted download, a bad signature, an
// incompatible protocol or a hash mismatch all end with `DiscardStage` and the
// same cache a launch used a minute ago.
func (i ComponentInstaller) Install(ctx context.Context, progress func(InstallProgress)) (string, error) {
	report := func(p InstallProgress) {
		if progress != nil {
			progress(p)
		}
	}
	if err := i.configured(); err != nil {
		return "", err
	}
	if err := i.Cache.ready(); err != nil {
		return "", fmt.Errorf("%w: %w", ErrLocalInstall, err)
	}
	initial, err := i.Cache.markerSnapshot()
	if err != nil {
		return "", fmt.Errorf("%w: read current component version: %w", ErrLocalInstall, err)
	}
	body, sig, err := i.fetchManifest(ctx)
	if err != nil {
		return "", err
	}
	// Signature BEFORE parse: VerifyManifest reads no field of the document
	// until the bytes are known to come from a pinned signer.
	manifest, err := VerifyManifest(body, string(sig), i.Cache.Keys)
	if err != nil {
		return "", componentFailure("signature", err)
	}
	if manifest.ComponentProtocol != i.Cache.Protocol {
		return "", componentFailure("compatibility", fmt.Errorf("the component speaks %q, this build serves %q",
			manifest.ComponentProtocol, i.Cache.Protocol))
	}
	artifact, err := MatchArtifact(manifest.Artifacts, i.Cache.Artifact)
	if err != nil {
		return "", componentFailure("compatibility", err)
	}
	if !componentVersion.MatchString(manifest.Version) {
		return "", componentFailure("compatibility", fmt.Errorf("%q is not a version this cache can name", manifest.Version))
	}
	if ComponentTooOld(manifest.Version, i.MinVersion) {
		return "", componentFailure("compatibility", fmt.Errorf("the component version %q is older than the minimum %q",
			manifest.Version, i.MinVersion))
	}
	artifactURL, err := i.resolve(artifact.URL)
	if err != nil {
		return "", err
	}
	want, err := normaliseSHA256(artifact.SHA256)
	if err != nil {
		return "", componentFailure("sha256", err)
	}

	stage, err := i.Cache.Stage()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrLocalInstall, err)
	}
	// Nothing but the successful Activate below may keep this directory: a
	// staging directory that outlives a failed install is debris the next
	// Sweep has to guess about.
	keep := false
	defer func() {
		if !keep {
			_ = i.Cache.DiscardStage(stage)
		}
	}()

	if err := i.Cache.stageManifest(stage, body, sig); err != nil {
		return "", fmt.Errorf("%w: %w", ErrLocalInstall, err)
	}
	report(InstallProgress{Phase: PhaseDownloading, Total: artifact.Size})
	if err := DownloadFile(ctx, i.client(), artifactURL, want, artifact.Size,
		filepath.Join(stage, ComponentBinary), 0, func(done, total int64) {
			report(InstallProgress{Phase: PhaseDownloading, Done: done, Total: total})
		}); err != nil {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			return "", fmt.Errorf("%w: %w", ErrLocalInstall, err)
		}
		return "", err
	}
	// THE BINARY IS LAUNCHED, so it carries the executable bit; the two
	// documents beside it stay owner-read-only. DownloadFile opens its
	// destination 0600 because it cannot know what the bytes are for, and a
	// component without the execute bit is a panel that starts and dies.
	if err := os.Chmod(filepath.Join(stage, ComponentBinary), 0o700); err != nil { //nolint:gosec // an executable: owner-only, nothing shared
		return "", fmt.Errorf("%w: %w", ErrLocalInstall, err)
	}
	// The download above already checked the hash; this is the same check the
	// launch will perform, run over the directory as a whole, so activation
	// cannot accept something a launch would refuse.
	report(InstallProgress{Phase: PhaseVerifying, Done: artifact.Size, Total: artifact.Size})
	if err := i.Cache.activate(stage, manifest.Version, &initial); err != nil {
		return "", fmt.Errorf("%w: %w", ErrLocalInstall, err)
	}
	keep = true
	return manifest.Version, nil
}

// configured refuses an install this build cannot perform, before a request is
// made: a channel without keys would verify a manifest against nothing.
func (i ComponentInstaller) configured() error {
	if strings.TrimSpace(i.BaseURL) == "" {
		return ErrNoComponentChannel
	}
	if _, err := url.Parse(i.BaseURL); err != nil {
		return fmt.Errorf("component channel %q: %w", i.BaseURL, err)
	}
	if len(i.Cache.Keys) == 0 {
		return ErrNoComponentChannel
	}
	return nil
}

func (i ComponentInstaller) client() *http.Client {
	if i.Client != nil {
		return i.Client
	}
	return DownloadClient()
}

// fetchManifest reads the signed document and its detached signature from the
// channel. Two bounded fetches, neither resumed: a manifest is a few kilobytes,
// and a resumed manifest would be a way to splice two versions of a document.
func (i ComponentInstaller) fetchManifest(ctx context.Context) (body, sig []byte, err error) {
	manifestURL, err := i.resolve(ComponentManifest)
	if err != nil {
		return nil, nil, err
	}
	sigURL, err := i.resolve(ComponentSignature)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, componentChannelTimeout)
	defer cancel()
	body, err = i.fetch(ctx, manifestURL, componentManifestLimit)
	if err != nil {
		return nil, nil, err
	}
	sig, err = i.fetch(ctx, sigURL, componentSignatureLimit)
	if err != nil {
		return nil, nil, err
	}
	return body, sig, nil
}

func (i ComponentInstaller) fetch(ctx context.Context, address string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, fmt.Errorf("component channel %s: %w", address, err)
	}
	resp, err := i.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("component channel %s: %w", address, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("component channel %s: unexpected status %d", address, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, fmt.Errorf("component channel %s: %w", address, err)
	}
	return body, nil
}

// resolve turns a manifest's URL into one this build may fetch. An absolute URL
// is taken as it stands (the channel decides where the artifact lives); a bare
// file name is resolved against the channel, which is how a release page serves
// its three files side by side.
func (i ComponentInstaller) resolve(ref string) (string, error) {
	base, err := url.Parse(strings.TrimSpace(i.BaseURL))
	if err != nil {
		return "", fmt.Errorf("component channel %q: %w", i.BaseURL, err)
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("component channel: the manifest names no URL")
	}
	parsed, err := url.Parse(ref)
	if err != nil {
		return "", fmt.Errorf("component channel %s: %w", ref, err)
	}
	if parsed.IsAbs() {
		return parsed.String(), nil
	}
	return base.JoinPath(parsed.Path).String(), nil
}

// stageManifest writes the two verified documents into the staging directory,
// so an activated version directory is self-describing: a launch re-verifies
// the same two files the install verified.
func (c ComponentCache) stageManifest(stage string, body, sig []byte) error {
	if err := os.WriteFile(filepath.Join(stage, ComponentManifest), body, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stage, ComponentSignature), sig, 0o600)
}
