package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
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
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/version"
)

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

// stampedTestBuild stands for a release binary; dev defaults cannot certify
// a signed update. Tests that simulate a restart restore these process stamps.
func stampedTestBuild() version.BuildIdentity {
	return version.BuildIdentity{Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", BuiltAt: "2026-10-28T10:00:00Z"}
}

func useStampedTestBuild(t *testing.T) {
	t.Helper()
	old := version.Identity()
	build := stampedTestBuild()
	version.Commit, version.Date = build.Commit, build.BuiltAt
	t.Cleanup(func() { version.Commit, version.Date = old.Commit, old.BuiltAt })
}

// mockFetcher returns a ManifestFetcher that serves the given body and
// signature, both base64-decoded from their string representations
// (for use with raw bytes).
type mockFetcher struct {
	body []byte
	sig  []byte
}

func (f *mockFetcher) Fetch(_ context.Context) (FetchedManifest, error) {
	return FetchedManifest{Body: f.body, Signature: f.sig}, nil
}

// makeTestKeyring generates n ed25519 keypairs and returns the public
// keys as a keyring plus one private key (the last one) for signing.
func makeTestKeyring(n int) ([]ManifestKey, ed25519.PrivateKey) {
	pubs := make([]ManifestKey, n)
	var lastPriv ed25519.PrivateKey
	for i := 0; i < n; i++ {
		pub, priv, _ := ed25519.GenerateKey(rand.Reader)
		pubs[i] = ManifestKey{Algorithm: Ed25519, Bytes: pub}
		if i == n-1 {
			lastPriv = priv
		}
	}
	return pubs, lastPriv
}

// newTestManifest creates a signed manifest JSON with the given version
// and artifact entries, signed by priv. The signature is base64-encoded
// to match the wire format (manifest.json.sig).
func newTestManifest(version string, artifacts []Artifact, priv ed25519.PrivateKey) ([]byte, []byte) {
	m := Manifest{
		Version:   version,
		Build:     stampedTestBuild(),
		Released:  "2026-07-22T10:00:00Z",
		NotesURL:  "https://example.com/releases/v" + version,
		Artifacts: artifacts,
	}
	body, _ := json.Marshal(m)
	rawSig := ed25519.Sign(priv, body)
	sig := []byte(base64.StdEncoding.EncodeToString(rawSig))
	return body, sig
}

// makeMinimalAppImage creates an executable file with ELF + AppImage
// type-2 magic headers (the minimal plausible AppImage shape).
func makeMinimalAppImage(t *testing.T, path string) {
	t.Helper()
	header := []byte{
		0x7f, 0x45, 0x4c, 0x46, // ELF magic
		0x02,             // 64-bit
		0x01,             // little-endian
		0x01,             // ELF version
		0x00,             // SYSV
		0x41, 0x49, 0x02, // AppImage type-2
	}
	payload := make([]byte, 256)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	content := append(header, payload...)
	if err := os.WriteFile(path, content, 0o755); err != nil { //nolint:gosec // test fixture must be executable
		t.Fatal(err)
	}
}

// fakePlatform is a host-independent [Platform] test double. The
// transaction core (Check/Apply/Reconcile/ReportHealthy) is
// platform-agnostic, so its tests must NOT depend on the host's real
// platform: the backend CI job runs on macOS, where newFakePlatform() would
// return the darwin impl (zip artefact, dev-build preflight refusal) and
// diverge from Linux. Real OS behaviour (ditto/renameat2/codesign) is
// covered by the platform_*_roundtrip tests.
type fakePlatform struct {
	id           ArtifactID
	preflightErr error
	verifyErr    error
	// bundles answers InspectBundle per path. An unlisted path is a nocx
	// artefact of unknown version, which is the shape of the Linux AppImage
	// the core's tests install.
	bundles map[string]BundleReport
}

// newFakePlatform returns a fake with a fixed linux/amd64/AppImage
// identity and permissive preflight/verify, so the core's behaviour is
// identical on every host.
func newFakePlatform() *fakePlatform {
	return &fakePlatform{id: ArtifactID{OS: "linux", Arch: "amd64", Format: "AppImage"}}
}

func (f *fakePlatform) ArtifactID() ArtifactID { return f.id }

func (f *fakePlatform) Preflight(context.Context, string) error { return f.preflightErr }

func (f *fakePlatform) VerifyExtracted(context.Context, string) error { return f.verifyErr }

// InspectBundle answers from bundles, and treats an unlisted path as a nocx
// artefact of unknown version — a minimal AppImage, which is what these tests
// install.
func (f *fakePlatform) InspectBundle(_ context.Context, path string) (BundleReport, error) {
	if report, ok := f.bundles[path]; ok {
		return report, nil
	}
	return BundleReport{Nocx: true}, nil
}

// Extract copies the downloaded archive into destDir under its own name
// — the single-file behaviour the linux impl has, sufficient to exercise
// the transaction core.
func (f *fakePlatform) Extract(_ context.Context, archivePath, destDir string) error {
	data, err := os.ReadFile(archivePath) //nolint:gosec // test-controlled path
	if err != nil {
		return err
	}
	staged := filepath.Join(destDir, filepath.Base(archivePath))
	return os.WriteFile(staged, data, 0o755) //nolint:gosec // staged fixture must be executable
}

// Exchange swaps two same-filesystem paths via a 3-way rename. os.Rename
// preserves inodes, so the core's device+inode journal behaves exactly
// as it does with the real renameat2(RENAME_EXCHANGE)/RENAME_SWAP.
func (f *fakePlatform) Exchange(_ context.Context, a, b string) error {
	tmp := a + ".fakeswap"
	if err := os.Rename(a, tmp); err != nil {
		return err
	}
	if err := os.Rename(b, a); err != nil {
		return err
	}
	return os.Rename(tmp, b)
}

// newTestUpdater creates an Updater wired for testing against a
// temp directory's synthetic AppImage "install".
func newTestUpdater(t *testing.T, installDir string, fetcherBody, fetcherSig []byte, keyring []ManifestKey) Updater {
	t.Helper()
	installPath := filepath.Join(installDir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)

	return NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{body: fetcherBody, sig: fetcherSig},
		Keyring:        keyring,
		CurrentVersion: "0.1.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"),
	})
}

func testJournalPath(t *testing.T, installPath string) string {
	t.Helper()
	state := filepath.Join(filepath.Dir(installPath), "state")
	if err := os.MkdirAll(state, 0o750); err != nil {
		t.Fatal(err)
	}
	return journalPath(state)
}

// ---------------------------------------------------------------------------
// Happy path: Check → Apply → Reconcile
// ---------------------------------------------------------------------------

func TestUpdater_Check_FindsUpdate(t *testing.T) {
	dir := t.TempDir()
	pubs, priv := makeTestKeyring(1)
	arch := newFakePlatform().ArtifactID()

	artifacts := []Artifact{
		{
			OS: arch.OS, Arch: arch.Arch, Format: arch.Format,
			URL:    "https://example.com/nocx-0.2.0.AppImage",
			SHA256: "abc123",
			Size:   12345,
		},
	}
	body, sig := newTestManifest("0.2.0", artifacts, priv)

	u := newTestUpdater(t, dir, body, sig, pubs)
	info, err := u.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if info == nil {
		t.Fatal("expected update info, got nil")
	}
	if info.Version != "0.2.0" {
		t.Errorf("version: got %q, want 0.2.0", info.Version)
	}
}

// Test that Check returns nil when already current.
func TestUpdater_Check_AlreadyCurrent(t *testing.T) {
	dir := t.TempDir()
	pubs, priv := makeTestKeyring(1)
	arch := newFakePlatform().ArtifactID()

	artifacts := []Artifact{
		{
			OS: arch.OS, Arch: arch.Arch, Format: arch.Format,
			URL:    "https://example.com/nocx-0.1.0.AppImage",
			SHA256: "abc",
			Size:   123,
		},
	}
	body, sig := newTestManifest("0.1.0", artifacts, priv) // same version

	u := newTestUpdater(t, dir, body, sig, pubs)
	info, err := u.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if info != nil {
		t.Fatal("expected nil when already current, got info")
	}
}

// Test that Check returns nil when remote is older.
func TestUpdater_Check_RemoteOlder(t *testing.T) {
	dir := t.TempDir()
	pubs, priv := makeTestKeyring(1)
	arch := newFakePlatform().ArtifactID()

	artifacts := []Artifact{
		{
			OS: arch.OS, Arch: arch.Arch, Format: arch.Format,
			URL:    "https://example.com/nocx-0.0.9.AppImage",
			SHA256: "abc",
			Size:   123,
		},
	}
	body, sig := newTestManifest("0.0.9", artifacts, priv)

	u := newTestUpdater(t, dir, body, sig, pubs)
	info, err := u.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if info != nil {
		t.Fatal("expected nil for older remote, got info")
	}
}

// Test that Check fails with bad signature.
func TestUpdater_Check_BadSignature(t *testing.T) {
	dir := t.TempDir()
	pubs, _ := makeTestKeyring(1)
	_, otherPriv := makeTestKeyring(1) // different key
	arch := newFakePlatform().ArtifactID()

	artifacts := []Artifact{
		{
			OS: arch.OS, Arch: arch.Arch, Format: arch.Format,
			URL: "https://example.com/nocx.AppImage", SHA256: "abc", Size: 123,
		},
	}
	body, sig := newTestManifest("0.2.0", artifacts, otherPriv) // signed by wrong key

	u := newTestUpdater(t, dir, body, sig, pubs)
	_, err := u.Check(context.Background())
	if err == nil {
		t.Fatal("expected error for bad signature, got nil")
	}
}

// Test that Check finds no artefact when none matches.
func TestUpdater_Check_NoMatchingArtifact(t *testing.T) {
	dir := t.TempDir()
	pubs, priv := makeTestKeyring(1)

	// Only darwin artifacts — no linux.
	artifacts := []Artifact{
		{
			OS: "darwin", Arch: "universal", Format: "zip",
			URL: "https://example.com/mac.zip", SHA256: "abc", Size: 123,
		},
	}
	body, sig := newTestManifest("0.2.0", artifacts, priv)

	u := newTestUpdater(t, dir, body, sig, pubs)
	_, err := u.Check(context.Background())
	if err == nil {
		t.Fatal("expected error for no matching artefact, got nil")
	}
}

// ---------------------------------------------------------------------------
// Journal / Reconcile tests
// ---------------------------------------------------------------------------

func TestReconcile_NoRecord_NothingInFlight(t *testing.T) {
	dir := t.TempDir()
	installPath := filepath.Join(dir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)

	u := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{},
		Keyring:        nil,
		CurrentVersion: "0.1.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"),
	})

	if err := u.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile with no journal failed: %v", err)
	}
}

// TestReconcile_AdoptsLegacyJournalBesideTheInstallPath is the upgrade path the
// placement split created (review, nocx-1ebrs.66.1.1): a build from before
// ADR-0106 kept its journal beside the installed bundle, so a transaction that
// was in flight when the person upgraded must be settled by the new build
// rather than read as unmanaged debris.
func TestReconcile_AdoptsLegacyJournalBesideTheInstallPath(t *testing.T) {
	dir := t.TempDir()
	installPath := filepath.Join(dir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)

	oldID, err := statBundleID(installPath)
	if err != nil {
		t.Fatal(err)
	}

	// Where the previous layout wrote it: beside the install path.
	legacy := filepath.Join(dir, ".nocx-update-journal.json")
	rec := &journalRecord{
		TxID:        "0.2.0",
		InstallPath: installPath,
		OldBundleID: oldID, // the exchange never happened
		FromVersion: "0.1.0",
		ToVersion:   "0.2.0",
	}
	if err := writeJournal(legacy, rec); err != nil {
		t.Fatal(err)
	}

	stateDir := filepath.Join(dir, "state")
	u := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		CurrentVersion: "0.1.0",
		InstallPath:    installPath,
		StateDir:       stateDir,
	})

	if err := u.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile must adopt the journal the previous layout left: %v", err)
	}

	// Settled, not stranded: the state directory's copy is gone with the
	// transaction, and the old file does not linger beside the install path.
	if _, err := os.Stat(journalPath(stateDir)); !os.IsNotExist(err) {
		t.Fatalf("the adopted journal survived reconciliation (stat error %v)", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("the journal beside the install path was not removed after adoption (stat error %v)", err)
	}
}

func TestReconcile_ExchangeDidNotHappen_OldIDMatches(t *testing.T) {
	dir := t.TempDir()
	installPath := filepath.Join(dir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)

	oldID, err := statBundleID(installPath)
	if err != nil {
		t.Fatal(err)
	}

	// Write a journal that says oldBundleID = current identity
	// (exchange didn't happen after journal was written).
	jp := testJournalPath(t, installPath)
	rec := &journalRecord{
		TxID:        "0.2.0",
		InstallPath: installPath,
		OldBundleID: oldID,
		FromVersion: "0.1.0",
		ToVersion:   "0.2.0",
	}
	if err := writeJournal(jp, rec); err != nil {
		t.Fatal(err)
	}

	// Create a swap file (like the staged bundle was renamed).
	swap := swapPath(installPath)
	_ = os.WriteFile(swap, []byte("staged"), 0o600)

	// Create extraction dir debris.
	extractDir := extractionDir(installPath, "0.2.0")
	_ = os.MkdirAll(extractDir, 0o750)

	u := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{},
		Keyring:        nil,
		CurrentVersion: "0.1.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"),
	})

	if err := u.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}

	// Journal should be deleted.
	if _, err := os.Stat(jp); !os.IsNotExist(err) {
		t.Error("journal not deleted after reconcile when exchange didn't happen")
	}
	// Swap should be deleted.
	if _, err := os.Stat(swap); !os.IsNotExist(err) {
		t.Error("swap not deleted after reconcile")
	}
	// Extraction dir should be deleted.
	if _, err := os.Stat(extractDir); !os.IsNotExist(err) {
		t.Error("extraction dir not deleted after reconcile")
	}
}

func TestReconcile_ExchangeHappened_PendingRestart(t *testing.T) {
	useStampedTestBuild(t)
	dir := t.TempDir()
	installPath := filepath.Join(dir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)

	// Simulate: exchange happened. installPath now holds the new
	// AppImage (we'll write the journal with newBundleID = current ID).
	currentID, err := statBundleID(installPath)
	if err != nil {
		t.Fatal(err)
	}

	jp := testJournalPath(t, installPath)
	rec := &journalRecord{
		TxID:           "0.2.0",
		InstallPath:    installPath,
		OldBundleID:    bundleID{Dev: 999, Ino: 999}, // arbitrary old
		NewBundleID:    currentID,
		FromVersion:    "0.1.0",
		ToVersion:      "0.2.0",
		ToBuild:        version.Identity(),
		ArtifactSHA256: "abc",
	}
	if err := writeJournal(jp, rec); err != nil {
		t.Fatal(err)
	}

	// The RESTARTED build: the exchange happened, and this process is the one
	// that was installed (nocx-vh2hr.1.20). The applying build's reconcile is
	// not a launch of it and is covered by
	// TestReconcile_AProcessRunningAnotherBuildSpendsNothing.
	u := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{},
		Keyring:        nil,
		CurrentVersion: "0.2.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"),
	})

	if err := u.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}

	// Journal should still exist (pending health).
	if _, err := os.Stat(jp); os.IsNotExist(err) {
		t.Error("journal deleted — should persist for health confirmation")
	}

	// Launch counter should be incremented.
	reread, _ := readJournal(jp)
	if reread == nil || reread.LaunchAttempts != 1 {
		t.Errorf("launch attempts: got %d, want 1", reread.LaunchAttempts)
	}
}

func TestReconcile_AutoRollback_AfterThreeLaunches(t *testing.T) {
	useStampedTestBuild(t)
	dir := t.TempDir()
	installPath := filepath.Join(dir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)

	// Create a "previous" AppImage at the swap path — this is what
	// rollback will exchange back in.
	swap := swapPath(installPath)
	makeMinimalAppImage(t, swap)
	swapID, err := statBundleID(swap)
	if err != nil {
		t.Fatal(err)
	}

	currentID, _ := statBundleID(installPath)

	jp := testJournalPath(t, installPath)
	rec := &journalRecord{
		TxID:           "0.2.0",
		InstallPath:    installPath,
		OldBundleID:    swapID, // old = the swap peer content
		NewBundleID:    currentID,
		FromVersion:    "0.1.0",
		ToVersion:      "0.2.0",
		ToBuild:        version.Identity(),
		ArtifactSHA256: "abc",
		// Two starts of the installed build already spent, and the record
		// names it: one more start rolls back (nocx-vh2hr.1.20).
		LaunchAttempts:        2,
		LaunchAttemptsOwnedBy: version.Identity(),
	}
	if err = writeJournal(jp, rec); err != nil {
		t.Fatal(err)
	}

	u := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{},
		Keyring:        nil,
		CurrentVersion: "0.2.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"),
	})

	if err = u.Reconcile(context.Background()); err != nil {
		t.Fatalf("Reconcile (auto-rollback) failed: %v", err)
	}

	// Journal should be deleted.
	_, statErr := os.Stat(jp)
	if !os.IsNotExist(statErr) {
		t.Error("journal not deleted after auto-rollback")
	}

	// After rollback, installPath should hold the OLD bundle
	// (which was at swapPath, now exchanged back).
	rolledBackID, err := statBundleID(installPath)
	if err != nil {
		t.Fatal(err)
	}
	if !rolledBackID.equal(swapID) {
		t.Errorf("after rollback, install should hold swapID — got %v, want %v", rolledBackID, swapID)
	}
}

func TestReportHealthy_FinalisesUpdate(t *testing.T) {
	useStampedTestBuild(t)
	dir := t.TempDir()
	installPath := filepath.Join(dir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)

	currentID, _ := statBundleID(installPath)

	// Simulate: exchange happened, health unconfirmed.
	jp := testJournalPath(t, installPath)
	rec := &journalRecord{
		TxID:           "0.2.0",
		InstallPath:    installPath,
		OldBundleID:    bundleID{Dev: 999, Ino: 999},
		NewBundleID:    currentID,
		FromVersion:    "0.1.0",
		ToVersion:      "0.2.0",
		ToBuild:        version.Identity(),
		ArtifactSHA256: "abc",
		LaunchAttempts: 1,
	}
	if err := writeJournal(jp, rec); err != nil {
		t.Fatal(err)
	}

	// Create a swap that holds the "old" bundle content.
	swap := swapPath(installPath)
	makeMinimalAppImage(t, swap)

	// This updater is the RESTARTED app: its own version is the installed
	// one and the backend answering it is the same build. Both halves of
	// the pair have to be stated for finalisation to be reachable at all
	// — see pair_test.go for what each half refuses.
	u := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{},
		Keyring:        nil,
		CurrentVersion: "0.2.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"), Coordinator: &stubProbe{build: matchingCoordinatorBuild("0.2.0", version.Identity())},
	})

	if err := u.ReportHealthy(context.Background()); err != nil {
		t.Fatalf("ReportHealthy failed: %v", err)
	}

	// Journal must be deleted.
	if _, err := os.Stat(jp); !os.IsNotExist(err) {
		t.Error("journal not deleted after health confirmation")
	}

	// Swap should be moved to backup.
	backup := backupPath(installPath)
	if _, err := os.Stat(backup); os.IsNotExist(err) {
		t.Error("backup does not exist after health confirmation")
	}
	if _, err := os.Stat(swap); !os.IsNotExist(err) {
		t.Error("swap still exists after health confirmation")
	}
}

func TestReportHealthy_Idempotent_NoRecord(t *testing.T) {
	dir := t.TempDir()
	installPath := filepath.Join(dir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)

	u := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{},
		Keyring:        nil,
		CurrentVersion: "0.1.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"),
	})

	// Calling ReportHealthy with no record should be harmless.
	if err := u.ReportHealthy(context.Background()); err != nil {
		t.Fatalf("ReportHealthy with no record failed: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Lock tests
// ---------------------------------------------------------------------------

func TestFlock_AcquireAndRelease(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "lock")

	lk, err := acquireLock(context.Background(), lockPath)
	if err != nil {
		t.Fatalf("acquireLock failed: %v", err)
	}
	if err := lk.release(); err != nil {
		t.Fatalf("release failed: %v", err)
	}
}

func TestFlock_TryLockBlocks(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "lock")

	// Hold the lock.
	holder, err := acquireLock(context.Background(), lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.release() }()

	// Try to get it with a short timeout — must time out.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	lk, err := tryLock(ctx, lockPath)
	if err != nil {
		t.Fatalf("tryLock returned error: %v", err)
	}
	if lk != nil {
		_ = lk.release()
		t.Fatal("tryLock acquired lock while holder still had it")
	}
}

// THE LOCK IS AN OPERATION, NOT AN INDEFINITE WAIT (nocx-vh2hr.1.11).
//
// Apply used to call a blocking flock with no deadline. On the macOS proof's
// headless runner that is exactly the shape of the failure it produced: the
// command sat for thirty minutes with not one line, and the proof could only
// say "the updater logged nothing". The wait now ends when the caller's
// context does, so the same contention is an error naming the lock.
func TestFlock_AcquireGivesUpWhenTheContextDeadlinePasses(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "lock")

	holder, err := acquireLock(context.Background(), lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.release() }()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	started := time.Now()
	lk, err := acquireLock(ctx, lockPath)
	elapsed := time.Since(started)
	if err == nil {
		if lk != nil {
			_ = lk.release()
		}
		t.Fatal("acquired a lock another process held")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error does not name the deadline: %v", err)
	}
	if !strings.Contains(err.Error(), "another process holds the update lock") {
		t.Fatalf("error does not say what blocked: %v", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("waited %s after the deadline; the wait is not bounded", elapsed)
	}
}

// The lock is still taken when it is free, on the same path the deadline case
// uses — a bounded wait must not turn every acquisition into a refusal.
func TestFlock_AcquireStillTakesAFreeLockWithinTheDeadline(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "lock")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lk, err := acquireLock(ctx, lockPath)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	if err := lk.release(); err != nil {
		t.Fatalf("release: %v", err)
	}
}

func TestFlock_TryLockSucceedsAfterRelease(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "lock")

	holder, err := acquireLock(context.Background(), lockPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = holder.release()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	lk, err := tryLock(ctx, lockPath)
	if err != nil {
		t.Fatalf("tryLock returned error: %v", err)
	}
	if lk == nil {
		t.Fatal("tryLock failed to acquire lock after release")
	}
	_ = lk.release()
}

// ---------------------------------------------------------------------------
// Apply end-to-end tests (Issue 3 coverage)
// ---------------------------------------------------------------------------

// serveAppImageFixture starts an httptest server that serves a synthetic
// AppImage fixture. Returns the server URL and the fixture's sha256 + size.
func serveAppImageFixture(t *testing.T) (url string, sha256Hex string, size int64, srv *httptest.Server) {
	t.Helper()

	// Build the AppImage fixture in memory.
	header := []byte{
		0x7f, 0x45, 0x4c, 0x46, // ELF magic
		0x02,             // 64-bit
		0x01,             // little-endian
		0x01,             // ELF version
		0x00,             // SYSV
		0x41, 0x49, 0x02, // AppImage type-2
	}
	payload := make([]byte, 512)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	fixture := append(header, payload...)

	h := sha256.Sum256(fixture)
	sha256Hex = hex.EncodeToString(h[:])
	size = int64(len(fixture))

	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(fixture)
	}))

	return srv.URL, sha256Hex, size, srv
}

// TestUpdater_Apply_HappyPath tests the full Check→Apply→Reconcile→ReportHealthy
// flow end-to-end against the linux Platform using a synthetic AppImage served
// over httptest.
func TestUpdater_Apply_HappyPath(t *testing.T) {
	useStampedTestBuild(t)
	dir := t.TempDir()
	ctx := context.Background()

	// Start a server that serves the AppImage fixture.
	fixtureURL, fixtureSHA256, fixtureSize, srv := serveAppImageFixture(t)
	defer srv.Close()

	// Generate signing keys.
	pubs, priv := makeTestKeyring(1)
	arch := newFakePlatform().ArtifactID()

	// Build a signed manifest pointing at the fixture.
	artifacts := []Artifact{
		{
			OS: arch.OS, Arch: arch.Arch, Format: arch.Format,
			URL:    fixtureURL,
			SHA256: fixtureSHA256,
			Size:   fixtureSize,
		},
	}
	manifestBody, manifestSig := newTestManifest("0.2.0", artifacts, priv)

	// Create the "installed" AppImage at installPath.
	installPath := filepath.Join(dir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)

	// Wire the updater. Set APPIMAGE so linux Preflight permits the update.
	t.Setenv("APPIMAGE", installPath)

	u := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{body: manifestBody, sig: manifestSig},
		Keyring:        pubs,
		CurrentVersion: "0.1.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"),
	})

	// 1. Check must return the update.
	info, err := u.Check(ctx)
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if info == nil {
		t.Fatal("expected update info from Check, got nil")
	}
	if info.Version != "0.2.0" {
		t.Errorf("version: got %q, want 0.2.0", info.Version)
	}

	oldID, err := statBundleID(installPath)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Apply must succeed.
	if err = u.Apply(ctx, info); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}

	// 3. After Apply, journal must exist with newBundleID recorded.
	jp := testJournalPath(t, installPath)
	rec, err := readJournal(jp)
	if err != nil {
		t.Fatalf("read journal after Apply: %v", err)
	}
	if rec == nil {
		t.Fatal("journal missing after Apply")
	}
	if rec.NewBundleID.isZero() {
		t.Error("newBundleID not recorded after Apply")
	}

	// The install path should now hold the new identity (exchange happened).
	newID, err := statBundleID(installPath)
	if err != nil {
		t.Fatal(err)
	}
	if newID.equal(oldID) {
		t.Error("install identity unchanged after Apply — exchange did not happen")
	}

	// The swap peer should hold the old bundle.
	swap := swapPath(installPath)
	swapID, err := statBundleID(swap)
	if err != nil {
		t.Fatal(err)
	}
	if swapID.isZero() {
		t.Error("swap peer missing after Apply")
	}
	if !swapID.equal(oldID) {
		t.Error("swap peer does not hold the old bundle identity")
	}

	// 4. The applying build's own reconcile is not a launch of the build it
	// just installed, so it spends nothing (nocx-vh2hr.1.20). It is still the
	// 0.1.0 binary, running from the bundle it swapped out.
	if err := u.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile after Apply failed: %v", err)
	}
	reread, _ := readJournal(jp)
	if reread == nil {
		t.Fatal("journal missing after Reconcile")
	}
	if reread.LaunchAttempts != 0 {
		t.Errorf("the applier's reconcile spent %d launch attempts; it is not the installed build", reread.LaunchAttempts)
	}

	// 5. The RESTARTED application: the new binary, and a backend that is
	// also the new binary. Its first start is the launch the counter counts,
	// and ReportHealthy then finalises (journal deleted, backup created).
	// Health certifies a pair, so `u` above cannot do this however healthy it
	// feels.
	restarted := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{body: manifestBody, sig: manifestSig},
		Keyring:        pubs,
		CurrentVersion: "0.2.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"), Coordinator: &stubProbe{build: matchingCoordinatorBuild("0.2.0", version.Identity())},
	})
	if err := restarted.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile on the restarted build: %v", err)
	}
	if reread, _ := readJournal(jp); reread == nil || reread.LaunchAttempts != 1 {
		t.Fatalf("the restarted build's first start did not count one launch: %+v", reread)
	}
	if err := restarted.ReportHealthy(ctx); err != nil {
		t.Fatalf("ReportHealthy failed: %v", err)
	}
	if _, err := os.Stat(jp); !os.IsNotExist(err) {
		t.Error("journal not deleted after ReportHealthy")
	}
	backup := backupPath(installPath)
	if _, err := os.Stat(backup); os.IsNotExist(err) {
		t.Error("backup not created after ReportHealthy")
	}

	// Extraction directory should have been cleaned up.
	extractDir := extractionDir(installPath, rec.TxID)
	if _, err := os.Stat(extractDir); !os.IsNotExist(err) {
		t.Error("extraction directory not cleaned up after Apply")
	}

	t.Log("Apply happy path: Check→Apply→Reconcile→ReportHealthy all passed ✓")
}

// TestUpdater_Apply_SHA256Mismatch proves that a download whose sha256
// does not match the manifest declaration fails Apply and leaves the
// install untouched.
func TestUpdater_Apply_SHA256Mismatch(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	_, _, _, srv := serveAppImageFixture(t)
	defer srv.Close()

	pubs, priv := makeTestKeyring(1)
	arch := newFakePlatform().ArtifactID()

	// Manifest declares an sha256 that does NOT match the served fixture.
	artifacts := []Artifact{
		{
			OS: arch.OS, Arch: arch.Arch, Format: arch.Format,
			URL:    srv.URL,
			SHA256: "0000000000000000000000000000000000000000000000000000000000000000", // deliberately wrong
			Size:   523,                                                                // matches the fixture size (11 header + 512 payload)
		},
	}
	manifestBody, manifestSig := newTestManifest("0.2.0", artifacts, priv)

	installPath := filepath.Join(dir, "nocx.AppImage")
	makeMinimalAppImage(t, installPath)
	t.Setenv("APPIMAGE", installPath)

	oldID, err := statBundleID(installPath)
	if err != nil {
		t.Fatal(err)
	}

	u := NewUpdater(UpdaterConfig{
		Platform:       newFakePlatform(),
		Fetcher:        &mockFetcher{body: manifestBody, sig: manifestSig},
		Keyring:        pubs,
		CurrentVersion: "0.1.0", InstallPath: installPath, StateDir: filepath.Join(filepath.Dir(installPath), "state"),
	})

	info, err := u.Check(ctx)
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if info == nil {
		t.Fatal("expected update info from Check")
	}

	// Apply must fail because sha256 doesn't match.
	err = u.Apply(ctx, info)
	if err == nil {
		t.Fatal("expected Apply to fail with sha256 mismatch, got nil")
	}
	if !strings.Contains(err.Error(), "sha256") {
		t.Errorf("error should mention sha256: %v", err)
	}

	// Install must be untouched (same identity).
	currentID, err := statBundleID(installPath)
	if err != nil {
		t.Fatal(err)
	}
	if !currentID.equal(oldID) {
		t.Error("install changed identity despite failed Apply — should be untouched")
	}

	// No swap peer should exist (exchange never happened).
	swap := swapPath(installPath)
	if _, err := os.Stat(swap); !os.IsNotExist(err) {
		t.Error("swap peer created despite failed Apply")
	}

	t.Log("Apply sha256 mismatch: correctly refused and install untouched ✓")
}
