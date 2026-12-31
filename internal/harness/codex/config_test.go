package codex

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareManagedHomeTracksCurrentAuthAndRemovesStaleLink(t *testing.T) {
	root := codexTestRoot(t)
	dataDir := filepath.Join(root, "data")
	managed := filepath.Join(dataDir, "codex", "home")
	c := &Connector{dataDir: dataDir}
	homeA := filepath.Join(root, "home-a")
	homeB := filepath.Join(root, "home-b")
	homeC := filepath.Join(root, "home-c")
	authA := filepath.Join(homeA, ".codex", "auth.json")
	authB := filepath.Join(homeB, ".codex", "auth.json")
	for _, path := range []string{authA, authB} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(homeC, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	authLink := filepath.Join(managed, "auth.json")
	prepare := func(home, want string) {
		t.Helper()
		if _, err := c.prepareManagedHome([]string{"HOME=" + home}); err != nil {
			t.Fatalf("prepareManagedHome(%s): %v", home, err)
		}
		got, err := os.Readlink(authLink)
		if err != nil {
			t.Fatalf("auth link after %s: %v", home, err)
		}
		if got != want {
			t.Fatalf("auth link = %q, want %q", got, want)
		}
	}
	prepare(homeA, authA)
	prepare(homeB, authB)
	if _, err := c.prepareManagedHome([]string{"HOME=" + homeC}); err != nil {
		t.Fatalf("prepareManagedHome without auth: %v", err)
	}
	if _, err := os.Lstat(authLink); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale auth link after home without login: lstat err = %v, want not exist", err)
	}
	// Switching back to a home with login recreates the link.
	prepare(homeA, authA)
}
