package contentkey

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/shady2k/nocx/internal/fsatomic"
)

// errNoMachineID reports that this host exposes no identifier of its own.
// Every platform's readMachineID returns it rather than a bespoke error, so
// the fallback below can recognise the case without matching on strings.
var errNoMachineID = errors.New("this host exposes no machine identifier")

// MachineIDOrMinted returns the host's own identifier, or — when the host
// has none — one we mint once and keep in dir.
//
// Not every machine has an identity to borrow. A container usually has no
// /etc/machine-id at all, and our own `go test -race` runs in one, which is
// how this was found: the acceptance test passed on the developer's host and
// failed in the gate, reporting that history simply does not work there.
// That is not a test-environment quirk to worker away — containers, minimal
// images and several BSDs are machines a user runs a terminal on, and
// failing closed would silently cost them the feature.
//
// IT IS THE ANSWER FOR ANY CALLER THAT NEEDS A MACHINE-SCOPED NAME, not only
// for the key: the helper's generation hold names its lock directory this way
// too (cmd/nocx-helper/generation_hold.go), because a helper that refuses to
// start where a container cannot name itself is the same failure — measured
// 2026-12-11 (nocx-8y0f5): the AppImage gate's Arch image has no
// /etc/machine-id, and the helper the app installed there exited 1 before it
// served, so every nightly candidate from that commit on had no terminal.
//
// There is deliberately no strict sibling: the two answers differ only on the
// host that has no identity, and a caller that took the strict one is how this
// began. A caller that must KNOW which machine it is on has to say so in its
// own terms rather than rely on a second export whose only difference is a
// refusal this codebase has decided is never the right answer.
//
// What is lost when we mint it ourselves is worth naming precisely, because
// it is less than it appears. The salt already carries the guarantee that
// matters: it lives in the CONFIG directory, so a copy of the data directory
// — content.db and its WAL — carries nothing that opens it. The machine id
// adds only that a copy of the whole home directory fails to open on a
// DIFFERENT machine. With a minted id that property weakens: the id travels
// in the same directory as the salt. Migration is backup-and-restore's job
// anyway (nocx-u0rv), so this trades away the weaker half of the design to
// keep the feature working, rather than the reverse.
func MachineIDOrMinted(dir string) (string, error) {
	id, err := readMachineID()
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, errNoMachineID) {
		return "", err
	}
	return loadOrMintMachineID(filepath.Join(dir, "machine.id"))
}

// loadOrMintMachineID reads the id we minted on a previous start, or mints
// one. Same discipline as the salt: 0600 inside a 0700 directory, and a
// minted id that is published ONCE — an id that changed between starts would
// strand the database exactly as a lost salt does.
//
// THE FILE APPEARS IN ONE STEP OR NOT AT ALL. An earlier version created it
// with O_EXCL and then wrote into it, so between those two calls the file
// existed with zero length and a racing start read nothing there: the second
// reader went on to create, was refused with EEXIST, re-read the same empty
// file, and either failed outright or took a different id than the winner.
// Two starts that disagree about this name are two locks and two derived keys
// (nocx-8y0f5 review), so the id is written to a temporary in the same
// directory and installed with fsatomic.RenameNoReplace: the check and the
// install are one system call, and a reader sees the absence or the whole id.
//
// A zero-length file is not an identity either. Only the O_EXCL version could
// leave one (a start killed between create and write), it carries nothing to
// preserve, and refusing it would be the same refusal to serve this bead is
// about — so it is retired and the publication is tried again. Under the
// publication rule above a zero-length file can never be a live winner, but
// RETIRING IS NOT THE SAME AS REPLACING: the entry is removed only while it is
// still the one that was read (openDamagedMachineID and removeUnchanged), so a
// second start that repaired first can never have its published id deleted by
// the one that lost (nocx-8y0f5 review).
func loadOrMintMachineID(path string) (string, error) {
	switch id, err := readMintedID(path); {
	case err == nil:
		return id, nil
	case errors.Is(err, errMachineIDDamaged), errors.Is(err, fs.ErrNotExist):
		// Nothing usable is published: mint below.
	default:
		// "I could not read it" is not "it is not there", and minting a
		// second name over an unreadable one is how two locks appear.
		return "", fmt.Errorf("read machine-id: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create machine-id dir: %w", err)
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate machine-id: %w", err)
	}
	id := hex.EncodeToString(raw[:])
	for attempt := 0; attempt < machineIDAttempts; attempt++ {
		published, err := publishMachineID(path, id)
		if err == nil {
			return published, nil
		}
		if !errors.Is(err, errMachineIDDamaged) {
			// A read that failed for any reason but emptiness is the answer:
			// repairing it would be guessing that the entry holds nothing.
			return "", err
		}
		removed, err := removeDamagedMachineID(path)
		if err != nil {
			return "", err
		}
		if removed {
			continue
		}
		// The entry changed under us, so it is somebody else's now — theirs is
		// the answer, and it is read rather than guessed.
		if repaired, readErr := readMintedID(path); readErr == nil {
			return repaired, nil
		}
	}
	return "", fmt.Errorf("machine-id: %d attempts, and every publication was refused", machineIDAttempts)
}

// machineIDAttempts bounds the repair loop. Each pass removes at most one
// empty entry this call read and then publishes; a second pass is for a
// repair that lost the race to another start, and a third would mean the name
// is being rewritten under us faster than it can be read.
const machineIDAttempts = 3

// removeDamagedMachineID retires a zero-length machine.id, and only while the
// name still refers to the file this call opened. It answers whether it
// removed anything: false means the entry changed under it — somebody else's
// publication is there now — and the caller goes back to reading rather than
// deleting what it did not read.
func removeDamagedMachineID(path string) (bool, error) {
	held, err := os.OpenFile(path, os.O_RDONLY, 0) //nolint:gosec // app-owned config path, never caller input
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("open the damaged machine-id: %w", err)
	}
	defer func() { _ = held.Close() }()
	return removeUnchanged(path, held)
}

// removeUnchanged removes path only while it still names the open file, is a
// regular file, and holds nothing. The comparison is the whole point: an
// unlink is by NAME, so a repair that checked only the name would delete the
// id another start had just published under it — two names, two locks, and a
// second derived key (nocx-8y0f5 review). The size is read twice, before and
// after the name is compared, because the version that could leave an empty
// file here writes into the inode it created: a writer that got to it between
// the two reads has made it an identity, and it is no longer ours to retire.
func removeUnchanged(path string, held *os.File) (bool, error) {
	info, err := held.Stat()
	if err != nil {
		return false, fmt.Errorf("stat the damaged machine-id: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		return false, nil
	}
	named, err := os.Lstat(path) //nolint:gosec // app-owned config path, never caller input
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat the machine-id name: %w", err)
	}
	if !os.SameFile(info, named) {
		return false, nil
	}
	if again, err := held.Stat(); err != nil || again.Size() != 0 {
		return false, nil
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("remove the damaged machine-id: %w", err)
	}
	return true, nil
}

// errMachineIDDamaged reports a machine.id that was READ and holds nothing.
// It is never the answer to a read that failed for another reason: a repair
// driven by a permission or I/O error would delete an id it could not see
// (nocx-8y0f5 review). It is not fs.ErrNotExist either — the name is taken,
// so a rename-no-replace will not install over it.
var errMachineIDDamaged = errors.New("machine-id exists but is empty")

// readMintedID reads a published id. An empty file is reported as damaged
// rather than as an answer, because an id is never empty and returning ""
// would mint a lock namespace out of nothing.
func readMintedID(path string) (string, error) {
	b, err := os.ReadFile(path) //nolint:gosec // app-owned config path, never caller input
	if err != nil {
		return "", err
	}
	if len(b) == 0 {
		return "", errMachineIDDamaged
	}
	return string(b), nil
}

// publishMachineID writes id to a temporary in the file's own directory and
// installs it under path only while that name is free. It answers the id that
// is in place: our own when the install won, and the winner's when it did
// not — the loser re-reads rather than overwriting, which is what keeps every
// start on one name.
//
// AN ERROR THAT IS NOT EMPTINESS IS NOT AN INVITATION TO REPAIR. A published
// id that cannot be read (a permission, an I/O error, a name that turned into
// a directory) is reported as it is: calling it damaged is what would let a
// repair delete a live id and cost the database its key (nocx-8y0f5 review).
func publishMachineID(path, id string) (string, error) {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".machine-id-*")
	if err != nil {
		return "", fmt.Errorf("create machine-id temporary: %w", err)
	}
	name := temp.Name()
	// Whatever happens below, the temporary is not what anybody reads: the
	// published file carries the same inode after the install, so removing the
	// name is only about leaving work behind on a failure path.
	defer func() { _ = os.Remove(name) }()
	if _, err := temp.WriteString(id); err != nil {
		_ = temp.Close()
		return "", fmt.Errorf("write machine-id: %w", err)
	}
	// Durable BEFORE it is visible: a name that outlives a crash while its
	// content does not is exactly the empty file the repair above has to
	// retire.
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return "", fmt.Errorf("sync machine-id: %w", err)
	}
	if err := temp.Close(); err != nil {
		return "", fmt.Errorf("close machine-id: %w", err)
	}
	if err := fsatomic.RenameNoReplace(name, path); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("publish machine-id: %w", err)
		}
		// Somebody published first, and a published file is one that was
		// written whole: theirs is the answer — when it can be read as one.
		switch published, readErr := readMintedID(path); {
		case readErr == nil:
			return published, nil
		case errors.Is(readErr, errMachineIDDamaged):
			return "", errMachineIDDamaged
		default:
			return "", fmt.Errorf("read the published machine-id: %w", readErr)
		}
	}
	// The directory's own sync is what carries the NAME through a power loss,
	// the file's is only what carries its content. A filesystem that refuses
	// it costs durability after a crash, not agreement now, and refusing to
	// start over it would be the wrong trade — so it is not an error.
	_ = syncDir(dir)
	return id, nil
}

// syncDir flushes a directory's entries. It is best-effort by design; see the
// call site for why a refusal is not the caller's answer.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // app-owned config directory, never caller input
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
