package update

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/operation/catalog"

	"github.com/shady2k/nocx/internal/log"

	"github.com/shady2k/nocx/internal/version"
)

// ---------------------------------------------------------------------------
// Check
// ---------------------------------------------------------------------------

// Check implements [Updater.Check].
func (u *updater) Check(ctx context.Context) (*UpdateInfo, error) {
	scope := catalog.BeginInternal(ctx, catalog.OpInternalUpdateCheck)
	defer scope.Complete()
	// Refuse dev builds — wails dev must never offer an update.
	if u.currentVersion == "dev" {
		u.log.Debug("update check: dev build, skipping")
		return nil, nil
	}

	// Fetch manifest + signature.
	fetched, err := u.fetcher.Fetch(ctx)
	if err != nil {
		return nil, fmt.Errorf("update check: fetch manifest: %w", err)
	}

	// Verify signature before parsing.
	m, err := VerifyManifest(fetched.Body, string(fetched.Signature), u.keyring)
	if err != nil {
		return nil, fmt.Errorf("update check: manifest verification: %w", err)
	}

	// Stable stays semver-only. Nightly also admits a later distinct build
	// within the same valid version; it never admits a downgrade.
	if !IsNewer(u.currentVersion, m.Version) && !u.newerNightly(fetched.Channel, m) {
		u.log.Debug("update check: already current",
			"current", u.currentVersion, "remote", m.Version)
		return nil, nil
	}

	// Artefact matching for this platform.
	id := u.platform.ArtifactID()
	art, err := MatchArtifact(m.Artifacts, id)
	if err != nil {
		return nil, fmt.Errorf("update check: no artefact for %s/%s/%s: %w", id.OS, id.Arch, id.Format, err)
	}

	return &UpdateInfo{
		Version:              m.Version,
		NotesURL:             offerLink(fetched.Channel, m, u.currentBuild),
		Channel:              fetched.Channel.String(),
		Commit:               m.Build.Commit,
		BuiltAt:              m.Build.BuiltAt,
		BuildNumber:          version.BuildNumberOf(m.Build.BuiltAt),
		URL:                  art.URL,
		SHA256:               art.SHA256,
		Size:                 art.Size,
		OfferID:              fmt.Sprintf("%x", sha256.Sum256(fetched.Body)),
		HelperProtocolImpact: helperProtocolImpact(m.HelperProtocol),
	}, nil
}

func helperProtocolImpact(protocol string) string {
	switch protocol {
	case "":
		return "unknown"
	case proto.Version:
		return "matches"
	default:
		return "changes"
	}
}

// buildNumberOf is one build's number as the update's log states it: the
// signed instant's UTC minute (YYYYMMDDHHMM), or "unknown" for a build that
// carries none.
//
// THE VERSION ALONE CANNOT TELL TWO NIGHTLIES APART (ADR-79b6cy61): both sides
// of an update during a nightly run carry the same marketing version, so a line
// reading `from=0.8.1 to=0.8.1` says nothing about which builds changed. Every
// update line that names a from/to pair names the build beside it
// (nocx-vh2hr.1.25). The number comes from version.BuildNumberOf, the one
// derivation the pipeline's stamp and the manifest agree on.
func buildNumberOf(identity version.BuildIdentity) string {
	return version.OrUnknown(version.BuildNumberOf(identity.BuiltAt))
}

// ---------------------------------------------------------------------------
// Apply — §7.4
// ---------------------------------------------------------------------------

// Apply implements [Updater.Apply].
func (u *updater) Apply(ctx context.Context, info *UpdateInfo) error {
	scope := catalog.BeginInternal(ctx, catalog.OpInternalUpdateApply)
	defer scope.Complete()
	// Refusals must not leave even a lock or journal behind.
	if err := u.platform.Preflight(ctx, u.installPath); err != nil {
		return fmt.Errorf("update apply: preflight refused: %w", err)
	}
	if u.stateDir == "" {
		return errors.New("update apply: state directory is not configured")
	}
	if err := os.MkdirAll(u.stateDir, 0o750); err != nil {
		return fmt.Errorf("update apply: create state directory: %w", err)
	}
	// Step 1: acquire lock.
	lk, err := acquireLock(ctx, u.lockPath)
	if err != nil {
		return fmt.Errorf("update apply: %w", err)
	}
	defer func() { _ = lk.release() }()

	// Step 2: reconcile; refuse if transaction already in flight.
	if err = u.reconcileLocked(ctx); err != nil {
		return fmt.Errorf("update apply: reconcile before apply: %w", err)
	}

	// Abort if there is still a journal — a transaction is in flight.
	jp := journalPath(u.stateDir)
	if rec, _ := readJournal(jp); rec != nil {
		return fmt.Errorf("update apply: a previous transaction is still in flight — run Reconcile first")
	}

	// Step 4: write the journal record BEFORE touching the disk.
	// This explains every file this transaction creates so
	// reconciliation can classify debris after a crash.
	oldID, err := statBundleID(u.installPath)
	if err != nil {
		return fmt.Errorf("update apply: stat install bundle: %w", err)
	}

	txID := rand.Text()
	rec := &journalRecord{
		TxID:           txID,
		InstallPath:    u.installPath,
		OldBundleID:    oldID,
		FromVersion:    u.currentVersion,
		ToVersion:      info.Version,
		ToBuild:        info.buildIdentity(),
		FromBuild:      u.currentBuild,
		ArtifactSHA256: info.SHA256,
	}
	if u.helperRollback != nil {
		fromHelper, snapshotErr := u.helperRollback.Snapshot(ctx, rec.FromBuild)
		if snapshotErr != nil {
			return fmt.Errorf("update apply: identify the previous helper: %w", snapshotErr)
		}
		rec.FromHelper = &fromHelper
	}
	if err = writeJournal(jp, rec); err != nil {
		return fmt.Errorf("update apply: write journal: %w", err)
	}

	u.log.Info("update apply: journal written, starting download",
		"from", u.currentVersion, "fromBuild", buildNumberOf(u.currentBuild),
		"to", info.Version, "toBuild", buildNumberOf(info.buildIdentity()))

	// Step 5: create extraction directory.
	extractDir := extractionDir(u.installPath, txID)
	if err = os.MkdirAll(extractDir, 0o750); err != nil {
		return fmt.Errorf("update apply: create extraction dir: %w", err)
	}

	// Step 6: download the artefact.
	archivePath := filepath.Join(extractDir, "download")
	if err = u.downloadVerified(ctx, info.URL, info.SHA256, info.Size, archivePath); err != nil {
		// Cleanup on download failure — the journal remains so
		// reconciliation cleans up the extraction dir.
		return fmt.Errorf("update apply: download artefact: %w", err)
	}

	// Step 7: platform extract into a SUBDIR so the archive file
	// (archivePath) is never inside the destination directory.
	// On Linux, Extract copies archivePath → destDir/<basename>;
	// if destDir == filepath.Dir(archivePath) the source and
	// destination are the SAME path — the file is truncated to
	// zero before io.Copy reads it. The subdir prevents that.
	stageDir := filepath.Join(extractDir, "stage")
	if err = os.MkdirAll(stageDir, 0o750); err != nil {
		return fmt.Errorf("update apply: create stage dir: %w", err)
	}
	if err = u.platform.Extract(ctx, archivePath, stageDir); err != nil {
		return fmt.Errorf("update apply: extract: %w", err)
	}

	// Step 8: platform verify.
	extractedBundle := u.extractedBundlePath(stageDir)
	if err = u.platform.VerifyExtracted(ctx, extractedBundle); err != nil {
		return fmt.Errorf("update apply: verify extracted: %w", err)
	}

	// Step 9: rename staged bundle to swap peer, record newBundleID.
	swap := swapPath(u.installPath)
	// Remove any leftover swap from a previous crashed transaction.
	_ = os.RemoveAll(swap)
	if err = os.Rename(extractedBundle, swap); err != nil {
		return fmt.Errorf("update apply: rename staged → swap: %w", err)
	}

	newID, err := statBundleID(swap)
	if err != nil {
		return fmt.Errorf("update apply: stat swap bundle: %w", err)
	}
	rec.NewBundleID = newID
	if err = writeJournal(jp, rec); err != nil {
		return fmt.Errorf("update apply: update journal with newBundleID: %w", err)
	}

	// Step 10: re-verify the installed bundle identity immediately
	// before the exchange.
	currentID, err := statBundleID(u.installPath)
	if err != nil {
		return fmt.Errorf("update apply: pre-exchange identity check: %w", err)
	}
	if !currentID.equal(oldID) {
		return fmt.Errorf("update apply: install bundle changed during update (was %v, now %v) — refusing to exchange", oldID, currentID)
	}

	// A first installation has no exchange peer. Rename is still atomic
	// because staging is on the target filesystem.
	if oldID.isZero() {
		err = os.Rename(swap, u.installPath)
	} else {
		err = u.platform.Exchange(ctx, u.installPath, swap)
	}
	if err != nil {
		return fmt.Errorf("update apply: exchange failed: %w", err)
	}

	u.log.Info("update apply: exchange complete — restart to apply",
		"from", u.currentVersion, "fromBuild", buildNumberOf(u.currentBuild),
		"to", info.Version, "toBuild", buildNumberOf(info.buildIdentity()))

	// No journal write follows the exchange — after step 11 the
	// identities on disk say unambiguously that it happened.

	// Cleanup the extraction directory (the archive was already
	// consumed; the bundle was moved to swap which is now the old
	// install at swapPath).
	_ = os.RemoveAll(extractDir)

	return nil
}

// extractedBundlePath returns the path to the extracted bundle inside
// the stage directory (a subdirectory of the extraction directory).
// The platform determines the layout.
func (u *updater) extractedBundlePath(stageDir string) string {
	id := u.platform.ArtifactID()
	switch id.OS {
	case "darwin":
		// ditto --keepParent extracts nocx.app into stageDir.
		return filepath.Join(stageDir, "nocx.app")
	case "linux":
		// Extract places the staged file in stageDir with its original
		// name (derived from the archive, which was named "download").
		entries, _ := os.ReadDir(stageDir)
		for _, e := range entries {
			if !e.IsDir() {
				return filepath.Join(stageDir, e.Name())
			}
		}
		return filepath.Join(stageDir, "nocx.AppImage") // fallback
	default:
		return stageDir
	}
}

// ---------------------------------------------------------------------------
// Reconcile — §7.3
// ---------------------------------------------------------------------------

// Reconcile implements [Updater.Reconcile].
func (u *updater) Reconcile(ctx context.Context) error {
	if u.stateDir == "" {
		return errors.New("reconcile: state directory is not configured")
	}
	if err := os.MkdirAll(u.stateDir, 0o750); err != nil {
		return fmt.Errorf("reconcile: create state directory: %w", err)
	}
	// Try-lock at startup so the terminal never blocks on an
	// in-progress download from another process.
	lk, err := tryLock(ctx, u.lockPath)
	if err != nil {
		return fmt.Errorf("reconcile: lock error: %w", err)
	}
	if lk == nil {
		rec, readErr := readJournal(journalPath(u.stateDir))
		if readErr != nil || (rec != nil && rec.Rollback != nil) {
			return errors.Join(ErrRollbackPending, readErr)
		}
		u.log.Debug("reconcile: another process holds the lock, skipping this launch")
		return nil
	}
	defer func() { _ = lk.release() }()

	return u.reconcileLocked(ctx)
}

// reconcileLocked performs reconciliation under an already-held lock.
func (u *updater) reconcileLocked(ctx context.Context) error {
	if u.stateDir == "" {
		return errors.New("reconcile: state directory is not configured")
	}
	jp := journalPath(u.stateDir)
	rec, err := readJournal(jp)
	if err != nil {
		return fmt.Errorf("reconcile: journal is unreadable or corrupt at %s: %w — remove this file manually to recover", jp, err)
	}
	if rec == nil {
		// A transaction begun by a build that kept its journal beside the
		// install path is still a transaction: the placement split moved the
		// journal into the profile's data directory (ADR-0106), and an update
		// that was in flight when the person upgraded must be settled rather
		// than read as debris. Adoption is read-then-write, so a read-only
		// install directory costs nothing: the old copy is removed on a best
		// effort, and the state directory's copy is authoritative from here.
		legacy := legacyJournalPath(u.installPath)
		if lrec, lerr := readJournal(legacy); lerr == nil && lrec != nil {
			if werr := writeJournal(jp, lrec); werr != nil {
				return fmt.Errorf("reconcile: adopt the journal at %s: %w", legacy, werr)
			}
			_ = deleteJournal(legacy)
			u.log.Info("reconcile: adopted a journal left by the previous layout",
				"fromVersion", lrec.FromVersion, "toVersion", lrec.ToVersion)
			rec = lrec
		}
	}
	if rec == nil {
		return u.settleUnjournaledDebris(ctx)
	}
	if rec.Rollback != nil {
		return u.reconcileRollback(ctx, jp, rec)
	}
	currentID, err := statBundleID(rec.InstallPath)
	if err != nil {
		return fmt.Errorf("reconcile: stat install bundle %s: %w", rec.InstallPath, err)
	}
	switch {
	case currentID.isZero() && !rec.OldBundleID.isZero():
		return fmt.Errorf("reconcile: install bundle missing at %s — a transaction was in flight but the bundle is gone; remove %s and consult the README rollback procedures", rec.InstallPath, jp)
	case currentID.equal(rec.OldBundleID):
		u.log.Info("reconcile: exchange did not happen, cleaning up",
			"fromVersion", rec.FromVersion, "fromBuild", buildNumberOf(rec.FromBuild),
			"toVersion", rec.ToVersion, "toBuild", buildNumberOf(rec.ToBuild))
		_ = os.RemoveAll(swapPath(rec.InstallPath))
		_ = os.RemoveAll(extractionDir(rec.InstallPath, rec.TxID))
		if err := deleteJournal(jp); err != nil {
			return fmt.Errorf("reconcile: clear journal: %w", err)
		}
		return nil
	case currentID.equal(rec.NewBundleID):
		// Preserve the rollback copy until the installed pair runs. A
		// verified coordinator that survived takeover holds the update.
		if rec.HeldByCoordinator != "" {
			u.log.Info("reconcile: update held by the running coordinator", "heldByVersion", rec.HeldByCoordinator, "toVersion", rec.ToVersion)
			return nil
		}
		// A LAUNCH ATTEMPT IS A START OF THE INSTALLED BUILD (nocx-vh2hr.1.20).
		// The journal outlives the build that wrote it, so the process reading
		// it may be one the update is replacing — and until nocx-vh2hr.1.19
		// that build counted a launch on every state read, so one window could
		// hand the candidate a count of two with no restart at all. The
		// candidate's first start then made three and a good update was
		// exchanged back (nightly run 42183378724). Nothing here can change
		// the old binary; what it can do is refuse to act on a count that is
		// not this build's.
		if !u.runsInstalledBuild(rec) {
			u.log.Info("reconcile: this process is not the build the update installed; the launch count is the installed build's to spend",
				"runningVersion", u.currentVersion, "installedVersion", rec.ToVersion,
				"runningCommit", u.currentBuild.Commit, "installedCommit", rec.ToBuild.Commit)
			return nil
		}
		if rec.LaunchAttemptsOwnedBy != u.currentBuild {
			// The count belongs to a build that is not this one: the build
			// this update replaced, or a record old enough not to name its
			// writer. Its launches say nothing about this build, so this
			// start is the first of its own three.
			if rec.LaunchAttempts > 0 {
				u.log.Info("reconcile: discarding a launch count that another build wrote",
					"launchAttempts", rec.LaunchAttempts,
					"ownedByCommit", rec.LaunchAttemptsOwnedBy.Commit,
					"runningCommit", u.currentBuild.Commit)
			}
			rec.LaunchAttempts = 0
		}
		rec.LaunchAttempts++
		rec.LaunchAttemptsOwnedBy = u.currentBuild
		if err := writeJournal(jp, rec); err != nil {
			return fmt.Errorf("reconcile: update launch count: %w", err)
		}
		if rec.LaunchAttempts >= 3 {
			if err := u.rollback(ctx, jp, rec); err != nil {
				return errors.Join(ErrRollbackPending, err)
			}
			return nil
		}
		u.log.Info("reconcile: waiting for health confirmation", "attempt", rec.LaunchAttempts)
		return nil
	default:
		return fmt.Errorf("reconcile: install bundle at %s has unexpected identity %v — the journal recorded old=%v new=%v; the bundle was replaced by hand or by another process, so remove %s and consult the README rollback procedures", rec.InstallPath, currentID, rec.OldBundleID, rec.NewBundleID, jp)
	}
}

// runsInstalledBuild reports whether the process asking is a start of the
// build the journal installed — the only launch the rollback counter counts
// (nocx-vh2hr.1.20).
//
// The version always has to match. The build identity decides when the journal
// records a complete one, and it is what tells two nightlies of one version
// apart; that is the same fact certifyPair refuses certification on, read the
// other way round. Certification can demand proof and refuse without it; a
// launch count cannot, because a record written before identities were
// recorded (2026-10-28) would then never roll back at all, which is the failure
// §7.5's escape exists to prevent. So a journal that cannot answer the identity
// half is answered by the version alone, and a count it carries is still
// discarded unless it names this build.
func (u *updater) runsInstalledBuild(rec *journalRecord) bool {
	if u.currentVersion != rec.ToVersion {
		return false
	}
	if _, ok := buildTime(rec.ToBuild); !ok {
		return true
	}
	return u.currentBuild == rec.ToBuild
}

// settleUnjournaledDebris resolves the managed names when no journal explains
// them (nocx-vh2hr.1.14).
//
// THE INTERVAL EACH MANAGED NAME LIVES IN. .nocx-swap.app exists from the
// instant Apply renames its staged bundle onto it (step 9) until reconcile
// removes it — the exchange never happened — or until ReportHealthy renames it
// to .nocx-backup.app after the exchange. .nocx-backup.app exists from that
// rename until a LATER update's finalisation removes it, and that interval
// deliberately outlives the journal: finalisation renames swap to backup and
// only then deletes the record, so a completed update leaves one file nothing
// names. The extraction directory .nocx-update-<txID> lives from Apply step 5
// until reconcile or ReportHealthy removes it, and it never blocks an update.
//
// THE PARTIAL FAILURES THAT LEAVE DEBRIS WITH NO JOURNAL:
//   - ReportHealthy's swap→backup rename fails (a permission, a name it cannot
//     replace). It logs a warning and deletes the journal anyway, so the swap
//     survives with nothing naming it.
//   - A crash between that rename and the journal's deletion leaves both
//     files, but the journal is still there: that is the ordinary pending
//     path, not this one.
//   - Every COMPLETED update leaves .nocx-backup.app behind with no journal.
//     This is the common case, and refusing it is what made the second update
//     of a machine permanently impossible.
//   - A build from before the placement split kept its journal beside the
//     install path; a person who removed the state directory deleted the only
//     record of debris the disk still holds.
//
// So a missing journal cannot mean "these files are not mine". It means no
// live transaction names them, and the only question left is whether nocx can
// PROVE they are its own — the fixed name says nothing by itself. Proven
// debris is removed unless it is another name for the running install or holds
// a release newer than the one running; anything else is refused with the path
// and the step to take, because deleting another application is not recovery.
func (u *updater) settleUnjournaledDebris(ctx context.Context) error {
	installID, err := statBundleID(u.installPath)
	if err != nil {
		return fmt.Errorf("reconcile: stat install bundle %s: %w", u.installPath, err)
	}
	for _, managed := range []struct{ name, path string }{
		{"swap", swapPath(u.installPath)},
		{"backup", backupPath(u.installPath)},
	} {
		if !u.pathExists(managed.path) {
			continue
		}
		id, statErr := statBundleID(managed.path)
		if statErr != nil {
			return fmt.Errorf("reconcile: stat the %s at %s: %w", managed.name, managed.path, statErr)
		}
		if !installID.isZero() && id.equal(installID) {
			u.log.Info("reconcile: a managed name is another name for the running install; leaving it",
				"path", managed.path)
			continue
		}
		report, inspectErr := u.platform.InspectBundle(ctx, managed.path)
		if inspectErr != nil {
			return fmt.Errorf("reconcile: inspect the %s at %s: %w — move it aside, then try again", managed.name, managed.path, inspectErr)
		}
		if !report.Nocx {
			return fmt.Errorf("reconcile: the %s at %s is not nocx's own bundle, and this update will not delete another application's copy — move or remove it, then try again", managed.name, managed.path)
		}
		if IsNewer(u.currentVersion, report.Version) {
			u.log.Warn("reconcile: keeping a managed copy newer than the running install",
				"path", managed.path, "version", report.Version, "running", u.currentVersion)
			continue
		}
		if removeErr := os.RemoveAll(managed.path); removeErr != nil {
			return fmt.Errorf("reconcile: remove the stale %s at %s: %w — remove it by hand, then try again", managed.name, managed.path, removeErr)
		}
		u.log.Info("reconcile: removed managed debris that no journal explains",
			"path", managed.path)
	}
	return nil
}

// State implements [Updater.State]: what a window can tell a person about
// the transaction in flight. Read-only by construction — it reads this
// process's download counters and the journal, derives, closes.
//
// The PENDING derivation is deliberately the same one reconcileLocked makes: a
// journal exists AND the install path holds the bundle the transaction staged.
// A journal whose exchange never happened is debris Reconcile is about to
// clean, not pending work a person should be told about.
//
// The DOWNLOAD part is not the journal's: it is this process's, and it is the
// only state a person can be shown for the whole first interval of an update
// (see the comment in the body, nocx-vh2hr.1.25).
func (u *updater) State(ctx context.Context) UpdateState {
	// THE DOWNLOAD IS READ FIRST, AND INDEPENDENTLY OF THE JOURNAL
	// (nocx-vh2hr.1.25). The journal is written before the body is asked for,
	// but its newBundleID stays zero until the staged bundle is renamed into
	// the swap peer — so every pending test below is false for the whole
	// download. Reading the progress only after those tests passed therefore
	// reported "nothing" for the one interval a person is waiting on: the
	// notice polled, saw Downloading false, and drew no progress at all while
	// 150 MB arrived (the owner's 73-second download with no word on screen).
	u.progressMu.Lock()
	downloading, downloaded, total := u.downloading, u.downloaded, u.downloadTotal
	u.progressMu.Unlock()
	progress := UpdateState{Downloading: downloading, Downloaded: downloaded, Total: total}

	jp := journalPath(u.stateDir)
	rec, err := readJournal(jp)
	if err != nil || rec == nil {
		// No transaction — nothing to report but the bytes, and there are
		// bytes only while an Apply in this process is downloading.
		return progress
	}
	currentID, err := statBundleID(rec.InstallPath)
	if err != nil || !currentID.equal(rec.NewBundleID) {
		// A journal whose exchange has not happened is not PENDING work a
		// person is told about (reconcile owns it), but a download in flight
		// is still the truth about this update.
		return progress
	}
	return UpdateState{
		Pending:                true,
		Version:                rec.ToVersion,
		HeldByOlderCoordinator: rec.HeldByCoordinator != "",
		Downloading:            downloading,
		Downloaded:             downloaded,
		Total:                  total,
	}
}

// rollback exchanges the swap bundle back into the install path,
// deleting the journal afterward.
func (u *updater) rollback(ctx context.Context, jp string, rec *journalRecord) error {
	if rec.OldBundleID.isZero() {
		return errors.New("rollback: this was a first installation, with no previous target to restore; launch the original copy or install a known-good release")
	}
	if err := verifyRollbackBundles(rec, rec.NewBundleID, rec.OldBundleID); err != nil {
		return err
	}
	plan := HelperRollback{
		Expected: RollbackHelper{Build: rec.ToBuild},
		Restored: RollbackHelper{Build: rec.FromBuild},
	}
	if u.helperRollback != nil {
		var err error
		restored := plan.Restored
		if rec.FromHelper != nil {
			restored = *rec.FromHelper
		}
		plan, err = u.helperRollback.Plan(ctx, rec.ToBuild, restored)
		if err != nil {
			return fmt.Errorf("rollback: plan helper selection: %w", err)
		}
		plan.Confirm = true
	}
	rec.Rollback = &plan
	if err := writeJournal(jp, rec); err != nil {
		return fmt.Errorf("rollback: record reverse exchange: %w", err)
	}
	return u.finishRollback(ctx, jp, rec)
}

func (u *updater) reconcileRollback(ctx context.Context, jp string, rec *journalRecord) error {
	if err := u.finishRollback(ctx, jp, rec); err != nil {
		return errors.Join(ErrRollbackPending, err)
	}
	return nil
}

func (u *updater) finishRollback(ctx context.Context, jp string, rec *journalRecord) error {
	currentID, err := statBundleID(rec.InstallPath)
	if err != nil {
		return fmt.Errorf("rollback: stat install bundle: %w", err)
	}
	if currentID.equal(rec.NewBundleID) {
		if err := verifyRollbackBundles(rec, rec.NewBundleID, rec.OldBundleID); err != nil {
			return err
		}
		if err := u.platform.Exchange(context.Background(), rec.InstallPath, swapPath(rec.InstallPath)); err != nil {
			return fmt.Errorf("rollback: exchange back failed: %w", err)
		}
	}
	if err := verifyRollbackBundles(rec, rec.OldBundleID, rec.NewBundleID); err != nil {
		return err
	}
	if rec.Rollback.Confirm {
		if u.helperRollback == nil {
			return errors.New("rollback: helper selection coordinator is unavailable")
		}
		if err := u.helperRollback.Confirm(ctx, rec.TxID, *rec.Rollback); err != nil {
			return fmt.Errorf("rollback: confirm restored helper: %w", err)
		}
	}
	log.From(ctx).Warn("rollback: reverted to previous version",
		"from", rec.ToVersion, "fromBuild", buildNumberOf(rec.ToBuild),
		"to", rec.FromVersion, "toBuild", buildNumberOf(rec.FromBuild),
		"fromCommit", rec.ToBuild.Commit, "fromBuiltAt", rec.ToBuild.BuiltAt)

	// Clean up journal and extraction debris.
	if err := deleteJournal(jp); err != nil {
		return fmt.Errorf("rollback: clear journal: %w", err)
	}
	extractDir := extractionDir(rec.InstallPath, rec.TxID)
	_ = os.RemoveAll(extractDir)

	return nil
}

func verifyRollbackBundles(rec *journalRecord, wantInstall, wantSwap bundleID) error {
	install, err := statBundleID(rec.InstallPath)
	if err != nil {
		return fmt.Errorf("rollback: stat install bundle: %w", err)
	}
	swap, err := statBundleID(swapPath(rec.InstallPath))
	if err != nil {
		return fmt.Errorf("rollback: stat swap bundle: %w", err)
	}
	if wantInstall.isZero() || wantSwap.isZero() || wantInstall.equal(wantSwap) ||
		!install.equal(wantInstall) || !swap.equal(wantSwap) {
		return fmt.Errorf("rollback: bundle identities differ: install=%v swap=%v, expected install=%v swap=%v",
			install, swap, wantInstall, wantSwap)
	}
	return nil
}

// ---------------------------------------------------------------------------
// ReportHealthy — §7.5
// ---------------------------------------------------------------------------

// HoldForCoordinator implements [Updater.HoldForCoordinator]. It records the
// failed takeover without making a health claim about the window or server.
func (u *updater) HoldForCoordinator(ctx context.Context, runningVersion string) error {
	if u.stateDir == "" || runningVersion == "" {
		return errors.New("hold update: missing state directory or coordinator version")
	}
	lk, err := acquireLock(ctx, u.lockPath)
	if err != nil {
		return fmt.Errorf("hold update: lock: %w", err)
	}
	defer func() { _ = lk.release() }()

	jp := journalPath(u.stateDir)
	rec, err := readJournal(jp)
	if err != nil {
		return fmt.Errorf("hold update: read journal: %w", err)
	}
	if rec == nil {
		return errors.New("hold update: no pending transaction")
	}
	if rec.Rollback != nil {
		return ErrRollbackPending
	}
	if buildErr := u.checkReportingBuild(ctx, rec); buildErr != nil {
		return fmt.Errorf("hold update: %w", buildErr)
	}
	id, err := statBundleID(rec.InstallPath)
	if err != nil {
		return fmt.Errorf("hold update: stat install bundle: %w", err)
	}
	if id.isZero() || !id.equal(rec.NewBundleID) {
		return errors.New("hold update: the exchanged bundle is not installed")
	}
	u.markCoordinatorHold(rec, runningVersion)
	if err := writeJournal(jp, rec); err != nil {
		return fmt.Errorf("hold update: write journal: %w", err)
	}
	return nil
}

// ReportHealthy implements [Updater.ReportHealthy].
//
// Finalisation deletes the rollback journal, so everything that decides
// whether this build is trustworthy has to happen BEFORE the first
// destructive step below. The order is: is a transaction in flight, did
// the exchange happen, and — the pair check, D4 — is the software now
// running actually the software that was installed.
func (u *updater) ReportHealthy(ctx context.Context) error {
	if u.stateDir == "" {
		return errors.New("report healthy: state directory is not configured")
	}
	if err := os.MkdirAll(u.stateDir, 0o750); err != nil {
		return fmt.Errorf("report healthy: create state directory: %w", err)
	}
	lk, err := acquireLock(ctx, u.lockPath)
	if err != nil {
		return fmt.Errorf("report healthy: lock: %w", err)
	}
	defer func() { _ = lk.release() }()

	jp := journalPath(u.stateDir)
	rec, err := readJournal(jp)
	if err != nil {
		return fmt.Errorf("report healthy: read journal: %w", err)
	}
	if rec == nil {
		// No record — nothing to finalise, not an error.
		return nil
	}
	if rec.Rollback != nil {
		return ErrRollbackPending
	}

	currentID, err := statBundleID(rec.InstallPath)
	if err != nil {
		return fmt.Errorf("report healthy: stat install bundle: %w", err)
	}

	// Must hold newBundleID — only finalise if the exchange actually happened.
	if !currentID.equal(rec.NewBundleID) {
		// NOTHING TO FINALISE IS SAID OUT LOUD (nocx-vh2hr.1.8). This branch is
		// the one outcome that changes no file and leaves no trace, so a
		// transaction that somehow disagrees about the exchange looks exactly
		// like a completed one to the person, the log and the proof: journal
		// still there, no backup, no word. It is the state the nightly's Linux
		// proof was left in and could not describe.
		u.log.Info("report healthy: the exchanged bundle is not at the install path",
			"install", rec.InstallPath, "onDisk", currentID, "newBundleID", rec.NewBundleID,
			"fromVersion", rec.FromVersion, "fromBuild", buildNumberOf(rec.FromBuild),
			"toVersion", rec.ToVersion, "toBuild", buildNumberOf(rec.ToBuild))
		return nil // exchange not yet applied, nothing to report
	}

	// The pair check. From here on the journal is about to be deleted and
	// automatic rollback disarmed, so this is the last moment at which
	// being wrong is still recoverable.
	if err := u.certifyPair(ctx, rec); err != nil {
		if errors.Is(err, ErrPairHeld) {
			// The held pair (ADR-0101): certifyPair has recorded the hold
			// ON the record — writing is the caller's, like every other
			// write here — and the journal must now carry it, so the next
			// launches reconcile against a hold rather than a silence.
			if wErr := writeJournal(jp, rec); wErr != nil {
				return fmt.Errorf("report healthy: recording the held pair: %w", wErr)
			}
		}
		return err
	}

	// Finalisation (idempotent):
	// 1. Delete old backup (if exists and not the current newID).
	backup := backupPath(rec.InstallPath)
	backupID, _ := statBundleID(backup)
	if !backupID.isZero() && !backupID.equal(rec.NewBundleID) {
		_ = os.RemoveAll(backup)
	}

	// 2. Rename swap (which now holds old bundle) to backup.
	swap := swapPath(rec.InstallPath)
	if u.pathExists(swap) {
		_ = os.RemoveAll(backup)
		if err := os.Rename(swap, backup); err != nil {
			u.log.Warn("report healthy: rename swap→backup failed", "error", err)
		}
	}

	// 3. Delete journal — its absence marks completion.
	if err := deleteJournal(jp); err != nil {
		return fmt.Errorf("report healthy: clear journal: %w", err)
	}

	u.log.Info("report healthy: update finalised", "version", rec.ToVersion)
	return nil
}

func (u *updater) checkReportingBuild(ctx context.Context, rec *journalRecord) error {
	if u.currentVersion != rec.ToVersion {
		u.log.Warn("report healthy: refused — the reporting build is not the installed version",
			"reporting", u.currentVersion, "installed", rec.ToVersion)
		return fmt.Errorf(
			"report healthy: %w: this build reports %s but the update installed %s — "+
				"health is reported by the NEW build after a restart, not by the one that applied the update; "+
				"the rollback journal is left intact",
			ErrPairMismatch, u.currentVersion, rec.ToVersion)
	}

	if _, valid := buildTime(rec.ToBuild); !valid {
		return fmt.Errorf("report healthy: %w: the journal has no complete installed build identity; "+
			"the rollback journal is left intact — restart to roll back or install a known-good release",
			ErrPairUnverifiable)
	}
	if u.currentBuild != rec.ToBuild {
		log.From(ctx).Warn("the window does not match the installed update build",
			"reportingCommit", u.currentBuild.Commit, "reportingBuiltAt", u.currentBuild.BuiltAt,
			"installedCommit", rec.ToBuild.Commit, "installedBuiltAt", rec.ToBuild.BuiltAt)
		return fmt.Errorf("report healthy: %w: this window reports %s built at %s but the update installed %s built at %s — "+
			"restart into the installed build; the rollback journal is left intact",
			ErrPairMismatch, u.currentBuild.Commit, u.currentBuild.BuiltAt, rec.ToBuild.Commit, rec.ToBuild.BuiltAt)
	}
	return nil
}

// certifyPair requires the reporting window and the serving coordinator to
// match the signed target in the journal. A compatible mixed pair holds the
// update until takeover succeeds. The caller owns all writes to the journal.
func (u *updater) certifyPair(ctx context.Context, rec *journalRecord) error {
	if err := u.checkReportingBuild(ctx, rec); err != nil {
		return err
	}

	if u.coordinator == nil {
		u.log.Warn("report healthy: refused — no coordinator probe is wired",
			"installed", rec.ToVersion)
		return fmt.Errorf(
			"report healthy: %w: no coordinator probe was wired into the updater, so the backend "+
				"answering this window cannot be identified; the rollback journal is left intact",
			ErrPairUnverifiable)
	}

	build, err := u.coordinator.AnsweringCoordinator(ctx)
	if err != nil {
		u.log.Warn("report healthy: refused — the coordinator could not be identified",
			"installed", rec.ToVersion, "error", err)
		return fmt.Errorf("report healthy: %w: %w; the rollback journal is left intact",
			ErrPairUnverifiable, err)
	}

	serving := version.BuildIdentity{Commit: build.Commit, BuiltAt: build.BuiltAt}
	if !build.Compatible {
		return fmt.Errorf("report healthy: %w: coordinator %s (%+v) speaks an incompatible protocol; the rollback journal is left intact",
			ErrPairMismatch, build.Version, serving)
	}
	if build.Version != rec.ToVersion || serving != rec.ToBuild {
		// The installed window is healthy. Keep the rollback copy and reset
		// its launch counter while the update waits for coordinator turnover.
		u.markCoordinatorHold(rec, build.Version)
		log.From(ctx).Info("report healthy: update held by a different coordinator build",
			"coordinatorVersion", build.Version, "coordinatorCommit", build.Commit, "coordinatorBuiltAt", build.BuiltAt,
			"installedVersion", rec.ToVersion, "installedCommit", rec.ToBuild.Commit, "installedBuiltAt", rec.ToBuild.BuiltAt)
		return fmt.Errorf("report healthy: %w: coordinator %s (%+v), installed %s (%+v)",
			ErrPairHeld, build.Version, serving, rec.ToVersion, rec.ToBuild)
	}

	u.log.Info("report healthy: pair certified",
		"version", rec.ToVersion, "coordinatorCommit", build.Commit)
	return nil
}

func (u *updater) markCoordinatorHold(rec *journalRecord, runningVersion string) {
	rec.HeldByCoordinator = runningVersion
	rec.HeldAt = time.Now()
	rec.LaunchAttempts = 0
	rec.LaunchAttemptsOwnedBy = u.currentBuild
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func (u *updater) pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
