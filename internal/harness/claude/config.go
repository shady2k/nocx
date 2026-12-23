package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/shady2k/nocx/internal/log"
)

func sessionConfigPattern() string {
	return fmt.Sprintf("session-%d-*.json", os.Getpid())
}

// Sweep only files whose backend owner PID is proven dead; live owners may
// still be starting a Claude child.
func sweepOrphanConfigs(ctx context.Context, dataDir string) {
	dir := filepath.Join(dataDir, "claude", "configs")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.From(ctx).Warn("claude orphan config scan failed", "error", err)
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() && !entry.IsDir() {
			continue
		}
		configName := entry.Name()
		if entry.IsDir() {
			var ok bool
			configName, ok = strings.CutSuffix(configName, ".d")
			if !ok {
				continue
			}
		}
		name, ok := strings.CutPrefix(configName, "session-")
		if !ok || !strings.HasSuffix(name, ".json") {
			continue
		}
		owner, _, ok := strings.Cut(name, "-")
		pid, err := strconv.Atoi(owner)
		if !ok || err != nil || pid <= 0 {
			continue
		}
		if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			continue
		}
		path := filepath.Join(dir, configName)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.From(ctx).Warn("claude orphan config removal failed", "error", err)
		}
		if err := os.RemoveAll(path + ".d"); err != nil {
			log.From(ctx).Warn("claude orphan private directory removal failed", "error", err)
		}
	}
}
