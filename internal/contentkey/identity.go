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
	return loadOrMintMachineID(filepath.Join(dir, "machine.id"), readMintedID)
}

// loadOrMintMachineID serializes fallback reads, repairs and publications across
// processes. The lock stays on disk so a waiter and a new caller always lock
// the same inode. Holding it from before the read through publication prevents
// one repair from unlinking the identity another just installed.
func loadOrMintMachineID(path string, readID func(string) (string, error)) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create machine-id dir: %w", err)
	}
	lock, err := fsatomic.LockExclusive(path + ".lock")
	if err != nil {
		return "", fmt.Errorf("lock machine-id: %w", err)
	}
	defer func() { _ = lock.Close() }()

	switch id, readErr := readID(path); {
	case readErr == nil:
		return id, nil
	case errors.Is(readErr, errMachineIDDamaged):
		// Only the old create-before-write path could leave an empty file.
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return "", fmt.Errorf("stat empty machine-id: %w", statErr)
		}
		if !info.Mode().IsRegular() || info.Size() != 0 {
			return "", fmt.Errorf("machine-id is not an empty regular file: %w", readErr)
		}
		if removeErr := os.Remove(path); removeErr != nil {
			return "", fmt.Errorf("remove empty machine-id: %w", removeErr)
		}
	case errors.Is(readErr, fs.ErrNotExist):
		// No identity has been published.
	default:
		return "", fmt.Errorf("read machine-id: %w", readErr)
	}

	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate machine-id: %w", err)
	}
	return publishMachineID(path, hex.EncodeToString(raw[:]))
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
