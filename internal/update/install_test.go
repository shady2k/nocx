package update

import (
	"context"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/log/logtest"
)

// The install path, from the channel down to an activated directory.
//
// Every test here answers a question a person's panel asks: did the bytes
// arrive, were they the signed ones, is the previous copy still launchable, and
// did a cancelled install leave anything behind.

// channel is a release page: the two signed documents and one artifact,
// served from one directory. `body` and `sig` are mutable so a test can serve a
// manifest that does not match what was signed.
type channel struct {
	*httptest.Server
	mu      sync.Mutex
	body    []byte
	sig     []byte
	binary  []byte
	version string
	priv    *mldsa.PrivateKey
}

func newChannel(t *testing.T, binaryData []byte) (*channel, ManifestKey) {
	t.Helper()
	priv, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	c := &channel{binary: binaryData, version: "1.2.3", priv: priv}
	mux := http.NewServeMux()
	c.Server = httptest.NewServer(mux)
	t.Cleanup(c.Server.Close)
	body := c.manifest(t, ComponentID("linux", "amd64"), "panel-v1", binaryData)
	c.body = body
	signChannelBody(t, c)
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, _ *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, _ = w.Write(c.body)
	})
	mux.HandleFunc("/manifest.json.sig", func(w http.ResponseWriter, _ *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, _ = w.Write(c.sig)
	})
	mux.HandleFunc("/davish", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		http.ServeContent(w, r, "davish", time.Time{}, strings.NewReader(string(c.binary)))
	})
	return c, ManifestKey{Algorithm: MLDSA65, Bytes: priv.PublicKey().Bytes()}
}

func (c *channel) manifest(t *testing.T, id ArtifactID, protocol string, binaryData []byte) []byte {
	t.Helper()
	sum := sha256.Sum256(binaryData)
	body, err := json.Marshal(Manifest{
		Version:           c.version,
		ComponentProtocol: protocol,
		Artifacts: []Artifact{{
			OS: id.OS, Arch: id.Arch, Format: id.Format,
			SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binaryData)),
			URL: "davish",
		}},
	})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	return body
}

func (c *channel) installer(t *testing.T, pub ManifestKey) ComponentInstaller {
	t.Helper()
	return ComponentInstaller{
		Cache: ComponentCache{
			Dir:      filepath.Join(t.TempDir(), "panel"),
			Keys:     []ManifestKey{pub},
			Protocol: "panel-v1",
			Artifact: ComponentID("linux", "amd64"),
		},
		BaseURL: c.URL + "/",
	}
}

func TestInstallRefusesVersionBelowMinimumAndKeepsCurrent(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	in.MinVersion = "1.16.2-panel.10"

	// Install a valid copy first.
	c.version = "1.16.2-panel.10"
	c.body = c.manifest(t, ComponentID("linux", "amd64"), "panel-v1", c.binary)
	signChannelBody(t, c)
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatalf("install floor version: %v", err)
	}

	// Serve an older version with the matching protocol; install must refuse
	// with compatibility and leave the current copy untouched.
	c.version = "1.16.2-panel.9"
	c.body = c.manifest(t, ComponentID("linux", "amd64"), "panel-v1", []byte("older binary"))
	signChannelBody(t, c)
	_, err := in.Install(ctx, nil)
	var componentErr *ComponentError
	if !errors.As(err, &componentErr) || componentErr.Check != "compatibility" {
		t.Fatalf("err = %v, want ComponentError with check=compatibility", err)
	}
	if current, curErr := in.Cache.Current(); curErr != nil || current != "1.16.2-panel.10" {
		t.Fatalf("current = %q (%v), want 1.16.2-panel.10 unchanged", current, curErr)
	}
}

func TestInstallAcceptsAComponentSignedWithThePinnedMLDSA65Key(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary"))
	private, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}

	original := componentKeys
	t.Cleanup(func() { componentKeys = original })
	componentKeys = []string{base64.StdEncoding.EncodeToString(private.PublicKey().Bytes())}
	keys, err := ComponentKeyring()
	if err != nil {
		t.Fatalf("decode the pinned ML-DSA-65 key: %v", err)
	}
	signature, err := private.Sign(nil, c.body, &mldsa.Options{Context: "nocx-component-manifest-v1"})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.sig = []byte(base64.StdEncoding.EncodeToString(signature) + "\n")
	c.mu.Unlock()

	in := c.installer(t, pub)
	in.Cache.Keys = keys
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatalf("install a component with a full-size ML-DSA-65 signature: %v", err)
	}
	c.Close()
	if _, _, err := in.Cache.ResolveCurrent(); err != nil {
		t.Fatalf("resolve the verified component offline: %v", err)
	}
}

func TestInstallRecoversAnExistingVerifiedVersion(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(in.Cache.Dir, "1.2.3")
	before, statErr := os.Stat(target)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if err := in.Cache.writeCurrent("1.2.2"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(in.Cache.Dir, "1.2.2"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatalf("recover interrupted activation: %v", err)
	}
	if version, err := in.Cache.Current(); err != nil || version != "1.2.3" {
		t.Fatalf("current = %q, %v; want 1.2.3", version, err)
	}
	if _, _, err := in.Cache.ResolveCurrent(); err != nil {
		t.Fatalf("resolve recovered component: %v", err)
	}
	after, err := os.Stat(target)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("recovery replaced the cached directory: %v", err)
	}
}

func TestInstallRefusesUnreadableCachedManifest(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := in.Cache.writeCurrent("1.2.2"); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(in.Cache.Dir, "1.2.3", ComponentManifest)
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(manifest, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Install(ctx, nil); err == nil {
		t.Fatal("accepted unreadable cached manifest")
	}
	if got, err := in.Cache.Current(); err != nil || got != "1.2.2" {
		t.Fatalf("current = %q: %v", got, err)
	}
}

func TestInstallRepairsMalformedCurrentMarker(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if err := os.MkdirAll(in.Cache.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in.Cache.Dir, currentName), []byte("invalid/version\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatalf("repair malformed marker: %v", err)
	}
	if got, err := in.Cache.Current(); err != nil || got != "1.2.3" {
		t.Fatalf("current = %q: %v", got, err)
	}
}

func TestInstallRejectsChangedMalformedMarker(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if err := os.MkdirAll(in.Cache.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(in.Cache.Dir, currentName)
	if err := os.WriteFile(marker, []byte("bad/version"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := in.Install(ctx, func(p InstallProgress) {
		if p.Phase == PhaseVerifying {
			if writeErr := os.WriteFile(marker, []byte("other/bad"), 0o600); writeErr != nil {
				t.Fatal(writeErr)
			}
		}
	})
	if err == nil || !strings.Contains(err.Error(), "superseded") {
		t.Fatalf("changed marker: %v", err)
	}
	if raw, readErr := os.ReadFile(marker); readErr != nil || string(raw) != "other/bad" {
		t.Fatalf("marker = %q: %v", raw, readErr)
	}
}

func TestInstallRefusesUnreadableCacheRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not restrict root")
	}
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if err := os.MkdirAll(in.Cache.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(in.Cache.Dir, 0o000); err != nil {
		t.Fatal(err)
	}
	_, installErr := in.Install(ctx, nil)
	if err := os.Chmod(in.Cache.Dir, 0o700); err != nil { //nolint:gosec // restore directory traversal
		t.Fatal(err)
	}
	if !errors.Is(installErr, ErrLocalInstall) {
		t.Fatalf("cache root: %v", installErr)
	}
}

func TestInstallRefusesUnreadableCurrentMarker(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if err := os.MkdirAll(in.Cache.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(in.Cache.Dir, currentName), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Install(ctx, nil); !errors.Is(err, ErrLocalInstall) {
		t.Fatalf("unreadable marker: got %v, want local installation failure", err)
	}
}

func TestInstallRecoversAfterMarkerWriteFailure(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := in.Cache.writeCurrent("1.2.2"); err != nil {
		t.Fatal(err)
	}
	block := filepath.Join(in.Cache.Dir, "current.tmp")
	if err := os.Mkdir(block, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Install(ctx, nil); err == nil {
		t.Fatal("marker write succeeded")
	}
	if got, err := in.Cache.Current(); err != nil || got != "1.2.2" {
		t.Fatalf("current = %q: %v", got, err)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestInstallKeepsCachedCopyWhenStagingRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not restrict root")
	}
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := in.Cache.writeCurrent("1.2.2"); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(in.Cache.Dir, "1.2.3")
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	_, installErr := in.Install(ctx, func(p InstallProgress) {
		if p.Phase == PhaseVerifying {
			if e := os.Chmod(in.Cache.Dir, 0o500); e != nil { //nolint:gosec // directory traversal is required
				t.Fatal(e)
			}
		}
	})
	if chmodErr := os.Chmod(in.Cache.Dir, 0o700); chmodErr != nil { //nolint:gosec // restore owner access to the directory
		t.Fatal(chmodErr)
	}
	if installErr == nil || !strings.Contains(installErr.Error(), "discard duplicate") {
		t.Fatalf("expected staging removal failure, got %v", installErr)
	}
	after, err := os.Stat(target)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("cached directory changed: %v", err)
	}
	if got, err := in.Cache.Current(); err != nil || got != "1.2.2" {
		t.Fatalf("current = %q: %v", got, err)
	}
}

func TestCurrentMarkerRenameFailureCanBeRetried(t *testing.T) {
	c := ComponentCache{Dir: t.TempDir()}
	marker := filepath.Join(c.Dir, currentName)
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := c.writeCurrent("1.2.3"); err == nil {
		t.Fatal("marker rename succeeded over a directory")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := c.writeCurrent("1.2.3"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got, err := c.Current(); err != nil || got != "1.2.3" {
		t.Fatalf("current = %q: %v", got, err)
	}
}

func TestInstallRefusesCachedSignatureAndDifferentSignedManifest(t *testing.T) {
	for _, kind := range []string{"signature", "manifest"} {
		t.Run(kind, func(t *testing.T) {
			ctx, _ := logtest.New(t)
			c, pub := newChannel(t, []byte("panel binary bytes"))
			in := c.installer(t, pub)
			if _, err := in.Install(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if err := in.Cache.writeCurrent("1.2.2"); err != nil {
				t.Fatal(err)
			}
			if kind == "signature" {
				if err := os.WriteFile(filepath.Join(in.Cache.Dir, "1.2.3", ComponentSignature), []byte("invalid"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				c.mu.Lock()
				c.body = append(c.body, ' ')
				signChannelBody(t, c)
				c.mu.Unlock()
			}
			if _, err := in.Install(ctx, nil); err == nil {
				t.Fatal("accepted inconsistent cached component")
			}
			if got, err := in.Cache.Current(); err != nil || got != "1.2.2" {
				t.Fatalf("current = %q: %v", got, err)
			}
		})
	}
}

func TestInstallRefusesNonExecutableCachedVersion(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := in.Cache.writeCurrent("1.2.2"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(in.Cache.Dir, "1.2.3", ComponentBinary), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Install(ctx, nil); err == nil {
		t.Fatal("accepted non-executable cached component")
	}
	if got, err := in.Cache.Current(); err != nil || got != "1.2.2" {
		t.Fatalf("current = %q: %v", got, err)
	}
}

func TestInstallDoesNotOverwriteAConcurrentActivation(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := in.Cache.writeCurrent("1.2.2"); err != nil {
		t.Fatal(err)
	}
	newer, newerKey := newChannel(t, []byte("newer panel binary"))
	newer.version = "1.2.4"
	newer.body = newer.manifest(t, ComponentID("linux", "amd64"), "panel-v1", newer.binary)
	signChannelBody(t, newer)
	other := newer.installer(t, newerKey)
	other.Cache.Dir = in.Cache.Dir
	other.Cache.Keys = append(other.Cache.Keys, pub)
	changed := false
	_, err := in.Install(ctx, func(p InstallProgress) {
		if p.Phase == PhaseDownloading && !changed {
			changed = true
			if _, e := other.Install(ctx, nil); e != nil {
				t.Fatalf("concurrent install: %v", e)
			}
		}
	})
	if err == nil {
		t.Fatal("accepted a stale installation")
	}
	if got, e := in.Cache.Current(); e != nil || got != "1.2.4" {
		t.Fatalf("current = %q: %v", got, e)
	}
}

func TestInstallDoesNotRecoverATamperedExistingVersion(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary bytes"))
	in := c.installer(t, pub)
	if _, err := in.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := in.Cache.writeCurrent("1.2.2"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in.Cache.Dir, "1.2.3", ComponentBinary), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Install(ctx, nil); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("install should report the existing binary's sha256 failure: %v", err)
	}
	if version, err := in.Cache.Current(); err != nil || version != "1.2.2" {
		t.Fatalf("current = %q, %v; want unchanged 1.2.2", version, err)
	}
}

func TestInstallActivatesTheSignedComponent(t *testing.T) {
	ctx, _ := logtest.New(t)
	data := []byte("panel binary bytes")
	c, pub := newChannel(t, data)
	in := c.installer(t, pub)

	version, err := in.Install(ctx, nil)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if version != "1.2.3" {
		t.Fatalf("installed version %q, want 1.2.3", version)
	}

	// The person's panel asks this exact question a moment later: which file do
	// I launch, and are its bytes still the signed ones?
	path, _, err := in.Cache.ResolveCurrent()
	if err != nil {
		t.Fatalf("resolve after install: %v", err)
	}
	got, err := os.ReadFile(path) //nolint:gosec // the cache path the install just activated
	if err != nil {
		t.Fatalf("read installed binary: %v", err)
	}
	if string(got) != string(data) {
		t.Fatalf("installed binary is %q, want %q", got, data)
	}
	// A staging directory that outlived the install would be debris the next
	// sweep has to guess about.
	entries, err := os.ReadDir(in.Cache.Dir)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), stagingPrefix) {
			t.Fatalf("install left a staging directory %s", e.Name())
		}
	}
}

// The install reports what it is doing, and the report is the ONLY thing a
// progress bar may be drawn from: the callback arrives before the bytes move
// (the size is named at zero), once per read while they arrive, and again for
// the verification read that counts nothing. A callback that was never called
// would leave the panel with an invented fraction, which is the defect this
// test exists to keep out.
func TestInstallReportsItsPhasesToTheRequestThatAsked(t *testing.T) {
	ctx, _ := logtest.New(t)
	data := []byte(strings.Repeat("x", 256<<10))
	c, pub := newChannel(t, data)
	in := c.installer(t, pub)

	var frames []InstallProgress
	if _, err := in.Install(ctx, func(p InstallProgress) { frames = append(frames, p) }); err != nil {
		t.Fatalf("install: %v", err)
	}
	if len(frames) < 2 {
		t.Fatalf("install reported %d frames, want at least the download and the verification", len(frames))
	}

	first := frames[0]
	if first.Phase != PhaseDownloading || first.Done != 0 || first.Total != int64(len(data)) {
		t.Fatalf("first report is %+v, want downloading 0/%d", first, len(data))
	}
	last := frames[len(frames)-1]
	if last.Phase != PhaseVerifying {
		t.Fatalf("last report is %+v, want the verification phase", last)
	}
	if last.Done != int64(len(data)) || last.Total != int64(len(data)) {
		t.Fatalf("verification report is %+v, want the whole artifact behind it", last)
	}
	previous := int64(-1)
	for _, f := range frames {
		if f.Total != int64(len(data)) {
			t.Fatalf("a report names total %d, want the declared %d", f.Total, len(data))
		}
		if f.Phase == PhaseDownloading && f.Done < previous {
			t.Fatalf("downloading went backwards: %d after %d", f.Done, previous)
		}
		previous = f.Done
	}
}

func TestInstallRefusesAnInvalidUpdateAndKeepsTheWorkingCopy(t *testing.T) {
	for _, scenario := range []struct {
		name, check string
		change      func(*testing.T, *channel)
	}{
		{"tampered manifest", "signature", func(t *testing.T, c *channel) {
			c.body = c.manifest(t, ComponentID("linux", "amd64"), "panel-v1", c.binary)
		}},
		{"signature for another use", "signature", func(t *testing.T, c *channel) {
			signature, err := c.priv.Sign(nil, c.body, &mldsa.Options{Context: "other-signing-purpose"})
			if err != nil {
				t.Fatal(err)
			}
			c.sig = []byte(base64.StdEncoding.EncodeToString(signature))
		}},
		{"incompatible protocol", "compatibility", func(t *testing.T, c *channel) {
			c.body = c.manifest(t, ComponentID("linux", "amd64"), "panel-v9", c.binary)
			signChannelBody(t, c)
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, _ := logtest.New(t)
			first := []byte("first panel binary")
			c, pub := newChannel(t, first)
			in := c.installer(t, pub)
			version, err := in.Install(ctx, nil)
			if err != nil {
				t.Fatalf("first install: %v", err)
			}

			func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.version = "1.2.4"
				c.binary = []byte("second panel binary")
				scenario.change(t, c)
			}()

			_, err = in.Install(ctx, nil)
			var comp *ComponentError
			if !errors.As(err, &comp) || comp.Check != scenario.check {
				t.Fatalf("install refused with %v, want a %s refusal", err, scenario.check)
			}
			if _, statErr := os.Stat(filepath.Join(in.Cache.Dir, "1.2.4")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("the refused replacement entered the cache: %v", statErr)
			}
			c.Close()
			path, _, err := in.Cache.ResolveCurrent()
			if err != nil {
				t.Fatalf("resolve the working copy offline: %v", err)
			}
			got, err := os.ReadFile(path) //nolint:gosec // the cache resolved and verified this path
			if err != nil || string(got) != string(first) || filepath.Base(filepath.Dir(path)) != version {
				t.Fatalf("the working copy changed: %q at %q: %v", got, path, err)
			}
		})
	}
}

func TestInstallRefusesAnIncompatibleComponent(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary"))
	// Same signer, same bytes, a protocol this build does not serve.
	body := c.manifest(t, ComponentID("linux", "amd64"), "panel-v9", c.binary)
	c.mu.Lock()
	c.body = body
	c.mu.Unlock()
	// Re-sign the new body with the channel's key so compatibility is the only
	// thing left that can refuse it.
	signChannelBody(t, c)

	in := c.installer(t, pub)
	_, err := in.Install(ctx, nil)
	if err == nil {
		t.Fatal("install accepted a component speaking another protocol")
	}
	var comp *ComponentError
	if !errors.As(err, &comp) || comp.Check != "compatibility" {
		t.Fatalf("install refused with %v, want a compatibility refusal", err)
	}
	if _, _, resolveErr := in.Cache.ResolveCurrent(); !errors.Is(resolveErr, ErrNoComponent) {
		t.Fatalf("a refused install left something launchable: %v", resolveErr)
	}
}

func TestInstallRefusesBytesThatDoNotMatchTheManifest(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("the signed bytes"))
	in := c.installer(t, pub)
	// The artifact served is not the artifact the manifest describes.
	c.mu.Lock()
	c.binary = []byte("somebody else's bytes")
	c.mu.Unlock()

	_, err := in.Install(ctx, nil)
	if err == nil {
		t.Fatal("install accepted bytes the manifest does not describe")
	}
	if _, _, resolveErr := in.Cache.ResolveCurrent(); !errors.Is(resolveErr, ErrNoComponent) {
		t.Fatalf("a refused install left something launchable: %v", resolveErr)
	}
	entries, _ := os.ReadDir(in.Cache.Dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), stagingPrefix) {
			t.Fatalf("refused install left a staging directory %s", e.Name())
		}
	}
}

func TestInstallWithoutAChannelNamesThatInsteadOfDownloading(t *testing.T) {
	ctx, _ := logtest.New(t)
	t.Setenv("NOCX_PANEL_COMPONENT_URL", "")
	in := ComponentInstaller{BaseURL: "", Cache: ComponentCache{Dir: t.TempDir(), Keys: []ManifestKey{{Algorithm: MLDSA65}}, Protocol: "panel-v1"}}
	if _, err := in.Install(ctx, nil); !errors.Is(err, ErrNoComponentChannel) {
		t.Fatalf("install answered %v, want ErrNoComponentChannel", err)
	}
}

func TestInstallCancelledMidDownloadLeavesNoLaunchableCopy(t *testing.T) {
	base, _ := logtest.New(t)
	ctx, cancel := context.WithCancel(base)
	data := []byte(strings.Repeat("x", 4<<20))
	c, pub := newChannel(t, data)
	in := c.installer(t, pub)
	var once sync.Once
	progress := func(p InstallProgress) {
		if p.Phase == PhaseDownloading && p.Done > 0 {
			once.Do(cancel)
		}
	}
	if _, err := in.Install(ctx, progress); err == nil {
		t.Fatal("a cancelled install reported success")
	}
	if _, _, err := in.Cache.ResolveCurrent(); !errors.Is(err, ErrNoComponent) {
		t.Fatalf("a cancelled install left something launchable: %v", err)
	}
	entries, _ := os.ReadDir(in.Cache.Dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), stagingPrefix) {
			t.Fatalf("a cancelled install left a staging directory %s", e.Name())
		}
	}
}

func TestInstallRefusesAVersionThatIsNotADirectoryName(t *testing.T) {
	ctx, _ := logtest.New(t)
	c, pub := newChannel(t, []byte("panel binary"))
	c.mu.Lock()
	c.version = "../../etc"
	c.body = c.manifest(t, ComponentID("linux", "amd64"), "panel-v1", c.binary)
	c.mu.Unlock()
	signChannelBody(t, c)

	_, err := c.installer(t, pub).Install(ctx, nil)
	if err == nil {
		t.Fatal("install accepted a version that is a path")
	}
	var comp *ComponentError
	if !errors.As(err, &comp) || comp.Check != "compatibility" {
		t.Fatalf("install refused with %v, want a compatibility refusal", err)
	}
}

// signChannelBody re-signs the channel's current manifest with the channel's
// own key. Tests that want a specific check to be the one that refuses need the
// signature itself to be valid.
func signChannelBody(t *testing.T, c *channel) {
	t.Helper()
	c.sig = []byte(signComponent(t, c.priv, c.body) + "\n")
}
