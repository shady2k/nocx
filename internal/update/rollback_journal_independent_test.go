package update

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
)

type rollbackSpyPlatform struct {
	Platform
	onExchange func(ctx context.Context, a, b string) error
	exchanges  int
}

func (p *rollbackSpyPlatform) Exchange(ctx context.Context, a, b string) error {
	p.exchanges++
	if p.onExchange != nil {
		return p.onExchange(ctx, a, b)
	}
	return p.Platform.Exchange(ctx, a, b)
}

func journalKeysSnapshot(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // test-owned state dir
	if err != nil {
		t.Fatalf("read journal %s: %v", path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode journal %s: %v", path, err)
	}
	return doc
}

func TestRollbackJournalPersistsPhaseAndHelperIdentitiesBeforeReverseExchange(t *testing.T) {
	ctx := context.Background()
	applier, installed := twoNightlyBuilds()
	w := applyNightlyAcrossBuilds(t, applier, installed)

	// Record the journal shape right before the 3rd launch triggers rollback.
	docBefore := journalKeysSnapshot(t, w.journal)
	docBefore["launchAttempts"] = 2
	docBefore["launchAttemptsOwnedBy"] = map[string]any{
		"commit":  installed.Commit,
		"builtAt": installed.BuiltAt,
	}
	writeJournalDocument(t, w.journal, docBefore)

	var docAtExchange map[string]any
	base := newFakePlatform()
	spy := &rollbackSpyPlatform{
		Platform: base,
		onExchange: func(ctx context.Context, a, b string) error {
			docAtExchange = journalKeysSnapshot(t, w.journal)
			return base.Exchange(ctx, a, b)
		},
	}

	setProcessBuild(t, installed)
	u := NewUpdater(UpdaterConfig{
		Platform:       spy,
		CurrentVersion: "0.8.1",
		InstallPath:    w.installPath,
		StateDir:       w.stateDir,
	})
	if err := u.Reconcile(ctx); err != nil {
		t.Fatalf("3rd Reconcile (rollback): %v", err)
	}
	if spy.exchanges != 1 {
		t.Fatalf("reverse exchanges = %d, want 1", spy.exchanges)
	}

	// ADR 8dj14q1a requires persisting the rollback phase and both helper identities
	// into the journal BEFORE calling Platform.Exchange.
	// Compare keys added/changed beyond launchAttempts=3.
	docBefore["launchAttempts"] = float64(3)
	if reflect.DeepEqual(docBefore, docAtExchange) {
		t.Fatalf("journal at Platform.Exchange had no rollback phase or helper identities written before reverse exchange: %v", docAtExchange)
	}
}

func TestRollbackVerifiesBundleIDsBeforeAndAfterReverseExchange(t *testing.T) {
	t.Run("rejects-wrong-swap-bundle-id-before-exchange", func(t *testing.T) {
		ctx := context.Background()
		applier, installed := twoNightlyBuilds()
		w := applyNightlyAcrossBuilds(t, applier, installed)

		doc := journalKeysSnapshot(t, w.journal)
		doc["launchAttempts"] = 2
		doc["launchAttemptsOwnedBy"] = map[string]any{
			"commit":  installed.Commit,
			"builtAt": installed.BuiltAt,
		}
		writeJournalDocument(t, w.journal, doc)

		// Replace swapPath via write+rename so ext4 cannot reuse the unlinked inode for OldBundleID.
		swap := swapPath(w.installPath)
		foreign := swap + ".foreign"
		if err := os.WriteFile(foreign, []byte("foreign-swap-bytes"), 0o700); err != nil { //nolint:gosec // test fixture
			t.Fatal(err)
		}
		if err := os.Rename(foreign, swap); err != nil {
			t.Fatal(err)
		}

		spy := &rollbackSpyPlatform{Platform: newFakePlatform()}
		setProcessBuild(t, installed)
		u := NewUpdater(UpdaterConfig{
			Platform:       spy,
			CurrentVersion: "0.8.1",
			InstallPath:    w.installPath,
			StateDir:       w.stateDir,
		})
		err := u.Reconcile(ctx)
		if err == nil {
			t.Fatalf("Reconcile rolled back a swap peer whose bundle ID did not match OldBundleID (exchanges=%d)", spy.exchanges)
		}
		if spy.exchanges != 0 {
			t.Fatalf("Platform.Exchange was called %d times despite swap bundle ID mismatch, want 0", spy.exchanges)
		}
		if _, statErr := os.Stat(w.journal); statErr != nil {
			t.Fatalf("journal was deleted after pre-exchange bundle ID mismatch: %v", statErr)
		}
	})

	t.Run("rejects-unswapped-bundle-ids-after-exchange", func(t *testing.T) {
		ctx := context.Background()
		applier, installed := twoNightlyBuilds()
		w := applyNightlyAcrossBuilds(t, applier, installed)

		doc := journalKeysSnapshot(t, w.journal)
		doc["launchAttempts"] = 2
		doc["launchAttemptsOwnedBy"] = map[string]any{
			"commit":  installed.Commit,
			"builtAt": installed.BuiltAt,
		}
		writeJournalDocument(t, w.journal, doc)

		// Platform.Exchange claims nil without actually swapping install/swap bundle IDs.
		spy := &rollbackSpyPlatform{
			Platform: newFakePlatform(),
			onExchange: func(context.Context, string, string) error {
				return nil
			},
		}
		setProcessBuild(t, installed)
		u := NewUpdater(UpdaterConfig{
			Platform:       spy,
			CurrentVersion: "0.8.1",
			InstallPath:    w.installPath,
			StateDir:       w.stateDir,
		})
		err := u.Reconcile(ctx)
		if err == nil {
			t.Fatal("Reconcile returned nil even though install/swap bundle IDs were not Old/New after reverse exchange")
		}
		if _, statErr := os.Stat(w.journal); statErr != nil {
			t.Fatalf("journal was deleted even though post-exchange bundle ID check should have failed: %v", statErr)
		}
	})
}

func TestReconcileAfterCrashPostReverseExchangeHandlesRollbackBeforeOldBundleCleanup(t *testing.T) {
	ctx := context.Background()
	applier, installed := twoNightlyBuilds()
	w := applyNightlyAcrossBuilds(t, applier, installed)

	doc := journalKeysSnapshot(t, w.journal)
	doc["launchAttempts"] = 2
	doc["launchAttemptsOwnedBy"] = map[string]any{
		"commit":  installed.Commit,
		"builtAt": installed.BuiltAt,
	}
	writeJournalDocument(t, w.journal, doc)

	// Simulate a crash right after reverse Exchange swapped install (OldBundleID) and
	// swap (NewBundleID), before journal cleanup.
	base := newFakePlatform()
	crashErr := errors.New("simulated crash after reverse exchange")
	var journalAtCrash []byte
	firstSpy := &rollbackSpyPlatform{
		Platform: base,
		onExchange: func(ctx context.Context, a, b string) error {
			if err := base.Exchange(ctx, a, b); err != nil {
				return err
			}
			var readErr error
			journalAtCrash, readErr = os.ReadFile(w.journal) //nolint:gosec // test-owned state dir
			if readErr != nil {
				return readErr
			}
			return crashErr
		},
	}

	setProcessBuild(t, installed)
	u1 := NewUpdater(UpdaterConfig{
		Platform:       firstSpy,
		CurrentVersion: "0.8.1",
		InstallPath:    w.installPath,
		StateDir:       w.stateDir,
	})
	if err := u1.Reconcile(ctx); !errors.Is(err, crashErr) {
		t.Fatalf("first Reconcile = %v, want simulated crash error", err)
	}
	if len(journalAtCrash) == 0 {
		t.Fatal("journal was missing at crash point after reverse exchange")
	}

	// Verify disk state after the simulated crash: install holds OldBundleID, swap holds NewBundleID.
	rec, err := readJournal(w.journal)
	if err != nil || rec == nil {
		t.Fatalf("journal missing after crash: %+v, %v", rec, err)
	}
	installID, err := statBundleID(w.installPath)
	if err != nil || !installID.equal(rec.OldBundleID) {
		t.Fatalf("install bundle ID after reverse exchange = %v, want OldBundleID %v (err=%v)", installID, rec.OldBundleID, err)
	}
	swapID, err := statBundleID(swapPath(w.installPath))
	if err != nil || !swapID.equal(rec.NewBundleID) {
		t.Fatalf("swap bundle ID after reverse exchange = %v, want NewBundleID %v (err=%v)", swapID, rec.NewBundleID, err)
	}

	// Next launch Reconcile must process the rollback phase BEFORE the OldBundleID cleanup branch,
	// must NOT call Exchange a second time, and must NOT silently delete the journal without
	// helper-admission confirmation (which cannot succeed when no rollback phase was recorded).
	secondSpy := &rollbackSpyPlatform{
		Platform: base,
		onExchange: func(context.Context, string, string) error {
			t.Error("Reconcile after post-exchange crash called Platform.Exchange a second time")
			return errors.New("unexpected second exchange")
		},
	}
	setProcessBuild(t, applier)
	u2 := NewUpdater(UpdaterConfig{
		Platform:       secondSpy,
		CurrentVersion: "0.8.1",
		InstallPath:    w.installPath,
		StateDir:       w.stateDir,
	})
	_ = u2.Reconcile(ctx)

	// On a6c7f6df2, because no rollback phase exists in the journal, u2.Reconcile hits
	// `case currentID.equal(rec.OldBundleID):` ("exchange did not happen") and deletes swap + journal
	// without verifying helper readiness or restoring generation admission.
	var persisted map[string]any
	if err := json.Unmarshal(journalAtCrash, &persisted); err != nil {
		t.Fatal(err)
	}
	hasRollbackPhase := false
	for k := range persisted {
		switch k {
		case "schemaVersion", "txID", "installPath", "oldBundleID", "newBundleID",
			"fromVersion", "toVersion", "toBuild", "fromBuild", "artifactSHA256",
			"launchAttempts", "launchAttemptsOwnedBy", "heldByCoordinator", "heldAt":
		default:
			hasRollbackPhase = true
		}
	}
	if !hasRollbackPhase {
		t.Fatalf("post-exchange crash journal had no rollback phase field; second Reconcile fell into OldBundleID 'exchange did not happen' cleanup instead of rollback reconciliation")
	}
}
