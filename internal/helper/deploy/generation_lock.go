//go:build linux || darwin

package deploy

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/shady2k/nocx/internal/contentkey"
	"github.com/shady2k/nocx/internal/fsatomic"
)

// ErrGenerationLockHeld means the requested kernel lock would block.
var ErrGenerationLockHeld = errors.New("helper generation is held")

// LockGeneration keeps a machine's lock outside the install directory. The
// pathname and inode survive retirement, so a daemon racing the rename
// cannot acquire a new lock just because the old directory has moved.
func LockGeneration(directory, generationDir string, kind int) (*os.File, error) {
	lockDir, err := GenerationLockDir(directory)
	if err != nil {
		return nil, err
	}
	lockPath := filepath.Join(lockDir, filepath.Base(generationDir)+".lock")
	lock, err := fsatomic.OpenFlock(lockPath, kind|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil, ErrGenerationLockHeld
	}
	return lock, err
}

// GenerationLockDir is the machine-specific coordination directory in the
// account's private endpoint directory, including on hosts with a shared home.
func GenerationLockDir(directory string) (string, error) {
	// THE NAME MAY BE MINTED, and on a container it always is. What this
	// directory is scoped to is "one machine as this home sees it", and the
	// host's own identifier is only one way to answer that: a container
	// reports none at all (the AppImage gate's Arch image has no
	// /etc/machine-id), and a helper that refused to serve there took every
	// nightly candidate down with it (nocx-8y0f5). Asking for the host's id
	// directly was the whole defect — the same refusal the content key had
	// already been taught to answer by minting one, so that answer is reused
	// rather than made a second time.
	machine, err := contentkey.MachineIDOrMinted(directory)
	if err != nil {
		return "", err
	}
	lockDir := filepath.Join(directory, fmt.Sprintf("hold-%x", sha256.Sum256([]byte(machine))))
	if mkdirErr := os.MkdirAll(lockDir, 0o700); mkdirErr != nil {
		return "", mkdirErr
	}
	return lockDir, nil
}
