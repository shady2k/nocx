package update

import (
	"crypto/ed25519"
	"crypto/rand"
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
	pub      ed25519.PublicKey
	body     []byte
	sig      string
	dir      string
	binary   string
	protocol string
	id       ArtifactID
}

func newComponentFixture(t *testing.T, binaryData []byte) componentFixture {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	id := ComponentID("linux", "amd64")
	body := signedComponentBody(t, priv, id, "panel-v1", binaryData)
	dir := t.TempDir()
	binary := filepath.Join(dir, ComponentBinary)
	if err := os.WriteFile(binary, binaryData, 0o700); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	return componentFixture{
		pub: pub, body: body, sig: signComponent(priv, body), dir: dir,
		binary: binary, protocol: "panel-v1", id: id,
	}
}

// signedComponentBody is the manifest a release would publish: a version, the
// protocol the component speaks, and one artifact per platform.
func signedComponentBody(t *testing.T, priv ed25519.PrivateKey, id ArtifactID, protocol string, binaryData []byte) []byte {
	t.Helper()
	sum := sha256.Sum256(binaryData)
	body, err := json.Marshal(Manifest{
		Version:           "1.2.3",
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

func signComponent(priv ed25519.PrivateKey, body []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body))
}

// writeVersionDir fills a cache staging directory with a fixture's three files.
func (f componentFixture) writeVersionDir(t *testing.T, dir string) {
	t.Helper()
	for name, contents := range map[string][]byte{
		ComponentBinary:    readFileForComponent(t, f.binary),
		ComponentManifest:  f.body,
		ComponentSignature: []byte(f.sig + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), contents, 0o700); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func readFileForComponent(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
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
	if err := VerifyComponent(f.body, f.sig, []ed25519.PublicKey{f.pub}, f.protocol, f.id, f.binary); err != nil {
		t.Fatalf("a correctly signed, compatible, untampered copy was refused: %v", err)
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
				_, other, err := ed25519.GenerateKey(rand.Reader)
				if err != nil {
					t.Fatalf("key: %v", err)
				}
				return signComponent(other, f.body)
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
				if err := os.WriteFile(path, other, 0o700); err != nil {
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
				if err := os.WriteFile(path, data[:len(data)-3], 0o700); err != nil {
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
				if err := os.WriteFile(target, data, 0o700); err != nil {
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
			err := VerifyComponent(tc.body(t, f), tc.sig(t, f), []ed25519.PublicKey{f.pub}, tc.protocol, id, tc.write(t, f))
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
	if err := VerifyComponent(f.body, f.sig, []ed25519.PublicKey{f.pub}, f.protocol, f.id, f.binary); err != nil {
		t.Fatalf("darwin/arm64 artifact refused on its own identity: %v", err)
	}
}

func TestVerifyComponentManifestRefusesAVersionThatIsNotOne(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	id := ComponentID("linux", "amd64")
	body, err := json.Marshal(Manifest{
		Version:           "..",
		ComponentProtocol: "panel-v1",
		Artifacts:         []Artifact{{OS: id.OS, Arch: id.Arch, Format: id.Format, SHA256: hex.EncodeToString(make([]byte, 32))}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, _, err := VerifyComponentManifest(body, signComponent(priv, body), []ed25519.PublicKey(keysOf(priv)), id); err == nil {
		t.Fatal("a manifest declaring version \"..\" was accepted")
	}
}

func keysOf(priv ed25519.PrivateKey) []ed25519.PublicKey {
	return []ed25519.PublicKey{priv.Public().(ed25519.PublicKey)}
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
