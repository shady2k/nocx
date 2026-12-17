//go:build linux || darwin

package endpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"

	"github.com/shady2k/nocx/internal/fsatomic"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/storage"
)

const activatedGenerations = "activated-generations"

// ErrSupersededGeneration is returned when a start would reselect a helper
// generation that has already given way to another one on this machine.
var ErrSupersededGeneration = errors.New("endpoint: helper generation has been superseded")

// GenerationAdmission coordinates session creation across the helpers serving
// this account. It records helper generations only. Session handles and live
// processes remain in the daemon that owns them.
type GenerationAdmission struct {
	generation proto.GenerationID
	lockPath   string
	state      storage.DocumentStore
}

func OpenGenerationAdmission(dir string, generation proto.GenerationID) (*GenerationAdmission, error) {
	if _, err := prepare(dir, generation); err != nil {
		return nil, err
	}
	lockDir, err := deploy.GenerationLockDir(dir)
	if err != nil {
		return nil, err
	}
	return &GenerationAdmission{
		generation: generation,
		lockPath:   filepath.Join(lockDir, "active.lock"),
		state:      storage.NewDocumentStore(lockDir),
	}, nil
}

// Activate binds the ready daemon's endpoint, then publishes it as the only
// generation allowed to create sessions. A failed bind leaves the previous
// selection intact. Reaching an existing socket never calls Activate.
func (a *GenerationAdmission) Activate(ctx context.Context, bind func() error) error {
	lock, err := a.lock(ctx, unix.LOCK_EX)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	var generations []proto.GenerationID
	if _, readErr := a.state.Read(activatedGenerations, &generations); readErr != nil {
		return readErr
	}
	index := slices.Index(generations, a.generation)
	if index >= 0 && index != len(generations)-1 {
		return ErrSupersededGeneration
	}
	if bindErr := bind(); bindErr != nil {
		return bindErr
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	if index >= 0 {
		return nil
	}
	err = a.state.Write(activatedGenerations, append(generations, a.generation))
	if errors.Is(err, storage.ErrPublicationUncertain) {
		// The rename committed the selection. The new daemon must serve it
		// even when persistence across a machine crash is uncertain.
		log.From(ctx).Warn("helper generation published with uncertain durability", "error", err)
		return nil
	}
	return err
}

// Reserve returns nil without an error when this generation is no longer
// current. A successful caller keeps the shared lock until the spawn has
// failed or registered its session. Activation cannot overtake that interval.
func (a *GenerationAdmission) Reserve(ctx context.Context) (release func(), err error) {
	lock, err := a.lock(ctx, unix.LOCK_SH)
	if err != nil {
		return nil, err
	}
	var generations []proto.GenerationID
	if _, err = a.state.Read(activatedGenerations, &generations); err != nil {
		_ = lock.Close()
		return nil, err
	}
	if len(generations) == 0 || generations[len(generations)-1] != a.generation {
		_ = lock.Close()
		return nil, nil
	}
	return func() { _ = lock.Close() }, nil
}

func (a *GenerationAdmission) lock(ctx context.Context, kind int) (*os.File, error) {
	for ctx.Err() == nil {
		lock, err := fsatomic.OpenFlock(a.lockPath, kind|unix.LOCK_NB)
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return lock, err
		}
		// flock does not take a context. Only contend while the request or
		// startup is live, including when an old SSH spawn is still opening.
		select {
		case <-ctx.Done():
		case <-time.After(startRetry):
		}
	}
	return nil, ctx.Err()
}
