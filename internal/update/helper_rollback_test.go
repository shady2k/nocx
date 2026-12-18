package update

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/version"
)

type rollbackCoordinator struct {
	plan    func(version.BuildIdentity, version.BuildIdentity) (HelperRollback, error)
	confirm func(string, HelperRollback) error
}

func (r rollbackCoordinator) Snapshot(_ context.Context, build version.BuildIdentity) (RollbackHelper, error) {
	return RollbackHelper{Build: build}, nil
}

func (r rollbackCoordinator) Plan(_ context.Context, expected version.BuildIdentity, restored RollbackHelper) (HelperRollback, error) {
	return r.plan(expected, restored.Build)
}

func (r rollbackCoordinator) Confirm(_ context.Context, transaction string, plan HelperRollback) error {
	return r.confirm(transaction, plan)
}

func TestReconcileResumesHelperConfirmationAfterBundleRollback(t *testing.T) {
	previous, candidate := twoNightlyBuilds()
	applied := applyNightlyAcrossBuilds(t, previous, candidate)
	setProcessBuild(t, candidate)

	expected := HelperRollback{
		Expected: RollbackHelper{Build: candidate, Generation: strings.Repeat("c", 64)},
		Restored: RollbackHelper{Build: previous, Generation: strings.Repeat("a", 64)},
		Confirm:  true,
	}
	checks := 0
	interrupted := errors.New("interrupted after helper selection was published")
	coordinator := rollbackCoordinator{
		plan: func(from, to version.BuildIdentity) (HelperRollback, error) {
			if from != candidate || to != previous {
				t.Fatalf("rollback planned for %v → %v", from, to)
			}
			return expected, nil
		},
		confirm: func(txID string, plan HelperRollback) error {
			journal, err := readJournal(applied.journal)
			if err != nil || journal == nil || journal.Rollback == nil ||
				journal.TxID != txID || plan != expected || *journal.Rollback != expected {
				t.Fatalf("confirmation did not use the persisted transfer: journal=%+v plan=%+v err=%v", journal, plan, err)
			}
			if err := verifyRollbackBundles(journal, journal.OldBundleID, journal.NewBundleID); err != nil {
				t.Fatal(err)
			}
			checks++
			if checks == 1 {
				return interrupted
			}
			return nil
		},
	}
	cfg := UpdaterConfig{
		Platform:       newFakePlatform(),
		CurrentVersion: "0.8.1",
		InstallPath:    applied.installPath,
		StateDir:       applied.stateDir,
		HelperRollback: coordinator,
	}
	for range 2 {
		if err := NewUpdater(cfg).Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := NewUpdater(cfg).Reconcile(t.Context()); !errors.Is(err, interrupted) || !errors.Is(err, ErrRollbackPending) {
		t.Fatalf("interrupted rollback = %v", err)
	}
	if err := NewUpdater(cfg).ReportHealthy(t.Context()); !errors.Is(err, ErrRollbackPending) {
		t.Fatalf("health report during rollback = %v", err)
	}
	setProcessBuild(t, previous)
	if err := NewUpdater(cfg).Reconcile(t.Context()); err != nil {
		t.Fatalf("resume rollback: %v", err)
	}
	if checks != 2 {
		t.Fatalf("readiness confirmations = %d, want 2", checks)
	}
	if _, err := os.Stat(applied.journal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal after confirmed rollback: %v", err)
	}
}
