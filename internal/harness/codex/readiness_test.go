package codex

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/shady2k/nocx/internal/harness"
)

func staticCodexEnvironment(env ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) {
		return append([]string(nil), env...), nil
	}
}

func newCodexTestConnector(t *testing.T, overrides []string, baseEnv ...string) *Connector {
	t.Helper()
	dataDir := filepath.Join(codexTestRoot(t), "data")
	c := NewWithBase(dataDir, overrides, harness.Base{
		Environment: staticCodexEnvironment(baseEnv...),
	})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func TestCodexReadinessNotInstalledWithoutBinary(t *testing.T) {
	empty := t.TempDir()
	c := newCodexTestConnector(t, []string{"PATH=" + empty, "HOME=" + t.TempDir()}, "PATH=/usr/bin:/bin")
	ready, err := c.CheckModel(context.Background(), "")
	if err != nil {
		t.Fatalf("CheckModel: %v", err)
	}
	if ready.State != harness.NotInstalled || !strings.Contains(ready.Message, "Install Codex") {
		t.Fatalf("readiness = %+v, want NotInstalled with install guidance", ready)
	}
}

func TestCodexReadinessRefusesUnsupportedVersion(t *testing.T) {
	root := codexTestRoot(t)
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho 'codex-cli 0.179.0'\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o700); err != nil { //nolint:gosec // executable fixture in private test directory
		t.Fatal(err)
	}
	c := newCodexTestConnector(t, []string{"PATH=" + bin, "HOME=" + t.TempDir()}, "PATH=/usr/bin:/bin")
	ready, err := c.CheckModel(context.Background(), "")
	if err != nil {
		t.Fatalf("CheckModel: %v", err)
	}
	if ready.State != harness.NotConfigured || !strings.Contains(ready.Message, "unsupported Codex version") || !strings.Contains(ready.Message, "0.179.0") {
		t.Fatalf("readiness = %+v, want explicit unsupported version reason", ready)
	}
}

func realCodexForTest(t *testing.T) string {
	t.Helper()
	real, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("real codex binary is not installed on PATH")
	}
	info, err := os.Stat(real)
	if err != nil || info.IsDir() {
		t.Skip("real codex binary is not executable on PATH")
	}
	return real
}

func TestCodexReadinessRequiresLoginWithoutTouchingProvider(t *testing.T) {
	real := realCodexForTest(t)
	root := codexTestRoot(t)
	bin := filepath.Join(root, "bin")
	obs := filepath.Join(root, "obs")
	if err := os.MkdirAll(obs, 0o700); err != nil {
		t.Fatal(err)
	}
	writeCodexWrapper(t, real, bin)
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	c := newCodexTestConnector(t,
		[]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "NOCX_CODEX_OBSERVATIONS=" + obs},
		"HOME="+home, "PATH=/usr/bin:/bin")
	ready, err := c.CheckModel(context.Background(), "")
	if err != nil {
		t.Fatalf("CheckModel: %v", err)
	}
	if ready.State != harness.NotConfigured || !strings.Contains(ready.Message, "Sign in to Codex") {
		t.Fatalf("readiness without login = %+v, want NotConfigured sign-in guidance", ready)
	}
}

func TestCodexCatalogueUsesFakeKeyWithoutProviderRequests(t *testing.T) {
	real := realCodexForTest(t)
	root := codexTestRoot(t)
	bin := filepath.Join(root, "bin")
	obs := filepath.Join(root, "obs")
	for _, dir := range []string{obs, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeCodexWrapper(t, real, bin)
	var requests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "a catalogue check must not call the provider", http.StatusInternalServerError)
	}))
	defer provider.Close()
	home := filepath.Join(root, "home")
	dataDir := filepath.Join(root, "data")
	managed := filepath.Join(dataDir, "codex", "home")
	userConfig := filepath.Join(home, ".codex")
	for _, dir := range []string{userConfig, managed} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeCodexConfig(t, filepath.Join(managed, "config.toml"), provider.URL, "gpt-6.3-astra")
	if err := os.WriteFile(filepath.Join(userConfig, "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewWithBase(dataDir, []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"NOCX_CODEX_OBSERVATIONS=" + obs,
		"OPENAI_API_KEY=sk-fake",
	}, harness.Base{Environment: staticCodexEnvironment("HOME="+home, "PATH=/usr/bin:/bin")})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	ready, err := c.CheckModel(context.Background(), "")
	if err != nil {
		t.Fatalf("CheckModel: %v", err)
	}
	if ready.State != harness.Ready {
		link, linkErr := os.Readlink(filepath.Join(managed, "auth.json"))
		t.Fatalf("readiness with fake key = %+v, want Ready (auth link %q err %v)", ready, link, linkErr)
	}
	if strings.Contains(ready.Message, "ready to answer") || !strings.Contains(ready.Message, "unconfirmed") {
		t.Fatalf("readiness with a local fake key must not claim the right to run is confirmed: %+v", ready)
	}
	models, err := c.Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(models) == 0 {
		t.Fatal("catalogue is empty with a fake key")
	}
	foundDefault := false
	for _, model := range models {
		if model.ID == "gpt-6.3-astra" {
			foundDefault = true
		}
	}
	if !foundDefault {
		t.Fatalf("catalogue %+v does not contain the configured default model", models)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("catalogue/readiness made %d provider requests, want 0", got)
	}
}

func TestCodexCatalogueClearsStaleAuthAfterHomeChanges(t *testing.T) {
	real := realCodexForTest(t)
	root := codexTestRoot(t)
	bin := filepath.Join(root, "bin")
	obs := filepath.Join(root, "obs")
	for _, dir := range []string{obs, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeCodexWrapper(t, real, bin)
	var requests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "readiness and catalogue must not call the provider", http.StatusInternalServerError)
	}))
	defer provider.Close()
	homeA := filepath.Join(root, "home-a")
	homeB := filepath.Join(root, "home-b")
	dataDir := filepath.Join(root, "data")
	managed := filepath.Join(dataDir, "codex", "home")
	userConfigA := filepath.Join(homeA, ".codex")
	for _, dir := range []string{userConfigA, filepath.Join(homeB, ".codex"), managed} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	authA := filepath.Join(userConfigA, "auth.json")
	if err := os.WriteFile(authA, []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	currentHome := homeA
	c := NewWithBase(dataDir, []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"NOCX_CODEX_OBSERVATIONS=" + obs,
	}, harness.Base{Environment: func(context.Context) ([]string, error) {
		return []string{"HOME=" + currentHome, "PATH=/usr/bin:/bin"}, nil
	}})
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	ready, err := c.CheckModel(context.Background(), "")
	if err != nil {
		t.Fatalf("CheckModel signed in: %v", err)
	}
	if ready.State != harness.Ready {
		t.Fatalf("signed-in readiness = %+v, want Ready", ready)
	}
	authLink := filepath.Join(managed, "auth.json")
	if target, linkErr := os.Readlink(authLink); linkErr != nil || target != authA {
		t.Fatalf("auth link = %q err=%v, want %q", target, linkErr, authA)
	}
	currentHome = homeB
	c.InvalidateCatalogue()
	ready, err = c.CheckModel(context.Background(), "")
	if err != nil {
		t.Fatalf("CheckModel signed out: %v", err)
	}
	if ready.State != harness.NotConfigured || !strings.Contains(ready.Message, "Sign in to Codex") {
		t.Fatalf("readiness after home without login = %+v, want NotConfigured sign-in guidance", ready)
	}
	if _, statErr := os.Lstat(authLink); !os.IsNotExist(statErr) {
		t.Fatalf("stale auth link survived source change: lstat err = %v", statErr)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("readiness made %d provider requests, want 0", got)
	}
}
