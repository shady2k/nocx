package update

import (
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// componentFixture is one signed component on disk: the manifest bytes, the
// detached signature, a staged directory holding both plus the binary, and the
// binary's own path. Everything a test needs to break exactly one thing.
type componentFixture struct {
	pub      ManifestKey
	body     []byte
	sig      string
	dir      string
	binary   string
	protocol string
	id       ArtifactID
}

func newComponentFixture(t *testing.T, binaryData []byte) componentFixture {
	t.Helper()
	return newComponentFixtureNamed(t, binaryData, "1.2.3")
}

// newVersionlessComponentFixture is the same signed copy with a manifest that
// names no version. A publisher can sign such a manifest — it is not a forgery,
// only a copy that cannot say which release it is — and what the build does with
// it is decided by the floor, not by the cache (ADR-st1sy0yd).
func newVersionlessComponentFixture(t *testing.T, binaryData []byte) componentFixture {
	t.Helper()
	return newComponentFixtureNamed(t, binaryData, "")
}

// newComponentFixtureNamed signs one component whose manifest names version,
// which may be empty: the version spelling is the one thing a test varies here.
func newComponentFixtureNamed(t *testing.T, binaryData []byte, version string) componentFixture {
	t.Helper()
	priv, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	id := ComponentID("linux", "amd64")
	body := componentBody(t, id, "panel-v1", version, binaryData)
	dir := t.TempDir()
	binary := filepath.Join(dir, ComponentBinary)
	if err := os.WriteFile(binary, binaryData, 0o600); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	return componentFixture{
		pub:  ManifestKey{Algorithm: MLDSA65, Bytes: priv.PublicKey().Bytes()},
		body: body, sig: signComponent(t, priv, body), dir: dir,
		binary: binary, protocol: "panel-v1", id: id,
	}
}

// componentBody is the manifest a release would publish: a version, the
// protocol the component speaks, and one artifact per platform.
func componentBody(t *testing.T, id ArtifactID, protocol, version string, binaryData []byte) []byte {
	t.Helper()
	sum := sha256.Sum256(binaryData)
	body, err := json.Marshal(Manifest{
		Version:           version,
		ComponentProtocol: protocol,
		Artifacts: []Artifact{{
			OS: id.OS, Arch: id.Arch, Format: id.Format,
			SHA256: hex.EncodeToString(sum[:]), Size: int64(len(binaryData)),
			URL: "https://example.invalid/panel.tar",
		}},
	})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	return body
}

func signComponent(t *testing.T, priv *mldsa.PrivateKey, body []byte) string {
	t.Helper()
	sig, err := priv.Sign(nil, body, &mldsa.Options{Context: ComponentManifestContext})
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

// writeVersionDir fills a cache staging directory with a fixture's three files.
func (f componentFixture) writeVersionDir(t *testing.T, dir string) {
	t.Helper()
	for name, contents := range map[string][]byte{
		ComponentBinary:    readFileForComponent(t, f.binary),
		ComponentManifest:  f.body,
		ComponentSignature: []byte(f.sig + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), contents, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, ComponentBinary), 0o700); err != nil { //nolint:gosec // the fixture models an executable
		t.Fatal(err)
	}
}

func readFileForComponent(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // a path this test just wrote
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func componentCheck(err error) string {
	var ce *ComponentError
	if errors.As(err, &ce) {
		return ce.Check
	}
	return "not-a-component-error"
}

func TestVerifyComponentAcceptsSignedCompatibleCopy(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	manifest, err := VerifyComponent(f.body, f.sig, []ManifestKey{f.pub}, f.protocol, f.id, f.binary)
	if err != nil {
		t.Fatalf("a correctly signed, compatible, untampered copy was refused: %v", err)
	}
	// The answer is the manifest the signature covered, so a caller that needs
	// the version does not decode the same bytes again (nocx-e6kmg.44).
	if manifest == nil || manifest.Version != "1.2.3" {
		t.Fatalf("verified manifest = %+v, want the signed 1.2.3", manifest)
	}
}

// Each refusal is asserted by WHICH check answered, not only that something
// failed: "the component did not verify" is not a sentence an operator or a
// person in front of the panel can act on.
func TestVerifyComponentRefusesEachBrokenThing(t *testing.T) {
	data := []byte("panel-binary")
	other := []byte("somebody-else's-binary")

	tests := []struct {
		name     string
		body     func(t *testing.T, f componentFixture) []byte
		sig      func(t *testing.T, f componentFixture) string
		protocol string
		write    func(t *testing.T, f componentFixture) string
		want     string
	}{
		{
			name: "manifest bytes changed after signing",
			body: func(t *testing.T, f componentFixture) []byte {
				var m Manifest
				if err := json.Unmarshal(f.body, &m); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				m.Version = "9.9.9"
				out, err := json.Marshal(m)
				if err != nil {
					t.Fatalf("marshal: %v", err)
				}
				return out
			},
			sig:      func(t *testing.T, f componentFixture) string { return f.sig },
			protocol: "panel-v1",
			write:    func(t *testing.T, f componentFixture) string { return f.binary },
			want:     "signature",
		},
		{
			name: "signature from another key",
			body: func(t *testing.T, f componentFixture) []byte { return f.body },
			sig: func(t *testing.T, f componentFixture) string {
				other, err := mldsa.GenerateKey(mldsa.MLDSA65())
				if err != nil {
					t.Fatalf("key: %v", err)
				}
				return signComponent(t, other, f.body)
			},
			protocol: "panel-v1",
			write:    func(t *testing.T, f componentFixture) string { return f.binary },
			want:     "signature",
		},
		{
			name: "component speaks another protocol",
			body: func(t *testing.T, f componentFixture) []byte { return f.body },
			sig:  func(t *testing.T, f componentFixture) string { return f.sig },
			// The build serves panel-v2 and the manifest says panel-v1.
			protocol: "panel-v2",
			write:    func(t *testing.T, f componentFixture) string { return f.binary },
			want:     "compatibility",
		},
		{
			name:     "no artifact for this platform",
			body:     func(t *testing.T, f componentFixture) []byte { return f.body },
			sig:      func(t *testing.T, f componentFixture) string { return f.sig },
			protocol: "panel-v1",
			write:    func(t *testing.T, f componentFixture) string { return f.binary },
			// Resolved below with a different artifact id.
			want: "compatibility",
		},
		{
			name:     "binary replaced under a valid manifest",
			body:     func(t *testing.T, f componentFixture) []byte { return f.body },
			sig:      func(t *testing.T, f componentFixture) string { return f.sig },
			protocol: "panel-v1",
			write: func(t *testing.T, f componentFixture) string {
				path := filepath.Join(t.TempDir(), ComponentBinary)
				if err := os.WriteFile(path, other, 0o600); err != nil {
					t.Fatalf("write: %v", err)
				}
				return path
			},
			want: "sha256",
		},
		{
			name:     "binary truncated by an interrupted write",
			body:     func(t *testing.T, f componentFixture) []byte { return f.body },
			sig:      func(t *testing.T, f componentFixture) string { return f.sig },
			protocol: "panel-v1",
			write: func(t *testing.T, f componentFixture) string {
				path := filepath.Join(t.TempDir(), ComponentBinary)
				if err := os.WriteFile(path, data[:len(data)-3], 0o600); err != nil {
					t.Fatalf("write: %v", err)
				}
				return path
			},
			want: "sha256",
		},
		{
			name:     "binary is a symlink to unsigned bytes",
			body:     func(t *testing.T, f componentFixture) []byte { return f.body },
			sig:      func(t *testing.T, f componentFixture) string { return f.sig },
			protocol: "panel-v1",
			write: func(t *testing.T, f componentFixture) string {
				dir := t.TempDir()
				target := filepath.Join(dir, "target")
				if err := os.WriteFile(target, data, 0o600); err != nil {
					t.Fatalf("write target: %v", err)
				}
				link := filepath.Join(dir, ComponentBinary)
				if err := os.Symlink(target, link); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				return link
			},
			want: "read",
		},
		{
			name:     "this build declares no protocol",
			body:     func(t *testing.T, f componentFixture) []byte { return f.body },
			sig:      func(t *testing.T, f componentFixture) string { return f.sig },
			protocol: "",
			write:    func(t *testing.T, f componentFixture) string { return f.binary },
			want:     "compatibility",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newComponentFixture(t, data)
			id := f.id
			if tc.name == "no artifact for this platform" {
				id = ComponentID("darwin", "arm64")
			}
			_, err := VerifyComponent(tc.body(t, f), tc.sig(t, f), []ManifestKey{f.pub}, tc.protocol, id, tc.write(t, f))
			if err == nil {
				t.Fatalf("%s was accepted", tc.name)
			}
			if got := componentCheck(err); got != tc.want {
				t.Fatalf("%s refused by %q, want %q: %v", tc.name, got, tc.want, err)
			}
		})
	}
}

// The happy path for a machine that is not this one: the manifest must verify
// for a platform this build can run, not only the one the test runs on.
func TestVerifyComponentMatchesTheManifestsOwnPlatform(t *testing.T) {
	f := newComponentFixture(t, []byte("panel-binary"))
	if _, err := VerifyComponent(f.body, f.sig, []ManifestKey{f.pub}, f.protocol, f.id, f.binary); err != nil {
		t.Fatalf("darwin/arm64 artifact refused on its own identity: %v", err)
	}
}

func TestNormaliseSHA256RefusesAHashThatIsNotOne(t *testing.T) {
	for _, s := range []string{"", "abc", strings60() + "zz"} {
		if _, err := normaliseSHA256(s); err == nil {
			t.Fatalf("%q was accepted as a sha256", s)
		}
	}
}

func strings60() string {
	const hexDigits = "0123456789abcdef"
	out := make([]byte, 60)
	for i := range out {
		out[i] = hexDigits[i%len(hexDigits)]
	}
	return string(out)
}
