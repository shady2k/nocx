//go:build linux || darwin

package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log"
)

// RetireStale checks managed generations that have a local socket for this
// helper protocol. A live peer decides whether it is empty and closes
// admission itself. Only a published current generation can request this of
// a live peer. Dead sockets still use the same generation lock Serve takes.
func RetireStale(ctx context.Context, home string, current Installed) {
	dir := endpoint.Dir(home)
	root := filepath.Dir(filepath.Dir(current.Binary))
	entries, err := os.ReadDir(root)
	if err != nil {
		log.From(ctx).Debug("could not list installations for local helper retirement", "error", err)
		return
	}
	bySocket := make(map[string][]Installed)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		hash, genErr := deploy.GenerationOf(entry.Name())
		if genErr != nil {
			continue
		}
		gen := proto.GenerationID(hash)
		binary := deploy.InstalledPath(home, Platform(), hash)
		if filepath.Dir(binary) != filepath.Join(root, entry.Name()) {
			continue
		}
		socket, pathErr := endpoint.Path(dir, gen)
		if pathErr != nil {
			continue
		}
		bySocket[socket] = append(bySocket[socket], Installed{Binary: binary, Generation: gen})
	}
	sockets, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range sockets {
		if ctx.Err() != nil {
			return
		}
		candidates := bySocket[filepath.Join(dir, entry.Name())]
		if entry.Type()&os.ModeSocket == 0 || len(candidates) != 1 || candidates[0].Generation == current.Generation {
			continue
		}
		retireStale(ctx, dir, current.Generation, candidates[0])
	}
}

func retireStale(ctx context.Context, dir string, current proto.GenerationID, candidate Installed) {
	ctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()

	c, err := Open(ctx, Config{Dir: dir, Generation: candidate.Generation})
	if errors.Is(err, endpoint.ErrNoEndpoint) {
		lock, lockErr := deploy.LockGeneration(dir, filepath.Dir(candidate.Binary), unix.LOCK_EX)
		if lockErr != nil {
			return
		}
		defer func() { _ = lock.Close() }()
		if removeErr := endpoint.RemoveDeadSocket(ctx, dir, candidate.Generation); removeErr != nil && !errors.Is(removeErr, endpoint.ErrAlreadyServing) {
			log.From(ctx).Debug("could not remove an old local helper socket", "error", removeErr)
		}
		return
	}
	if err != nil {
		return
	}
	defer func() { _ = c.Close() }()
	admission, err := endpoint.OpenGenerationAdmission(dir, current)
	if err != nil {
		log.From(ctx).Debug("could not open local helper generation admission", "error", err)
		return
	}
	release, err := admission.Reserve(ctx)
	if err != nil {
		log.From(ctx).Debug("could not verify current local helper generation", "error", err)
		return
	}
	if release == nil {
		return
	}
	defer release()
	if err := c.StopDaemon(ctx); err != nil {
		var refused *client.RefusalError
		if !errors.As(err, &refused) || refused.Code != proto.ErrCodeSessionsActive {
			log.From(ctx).Debug("old local helper did not agree to stop", "error", err)
		}
	}
}
