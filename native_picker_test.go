package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/version"
)

type selectionReceiver func([]string, map[string]string) error

func (f selectionReceiver) Dropped(_ context.Context, paths []string, attrs map[string]string) error {
	return f(paths, attrs)
}

func TestUploadSelectionTravelsOnlyOverDiscovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file with spaces.txt")
	seen := make(chan string, 2)
	startWindowTestCoordinator(t, version.Version, version.Commit, selectionReceiver(func(paths []string, attrs map[string]string) error {
		if len(paths) != 1 || paths[0] != path || len(attrs) != 1 {
			return errors.New("unexpected selection")
		}
		seen <- attrs["uploadRequest"]
		return nil
	}))
	w := &WailsApp{logger: logtest.Slog(t)}
	pick := func() (string, error) { return path, nil }
	ok, err := pickForUpload(t.Context(), "request", pick, w.nativeSender())
	if err != nil || !ok || len(seen) != 1 || <-seen != "request" {
		t.Fatalf("selection: %v, %v", ok, err)
	}
	cancel := func() (string, error) { return "", nil }
	if ok, err := pickForUpload(t.Context(), "cancel", cancel, w.nativeSender()); err != nil || ok || len(seen) != 0 {
		t.Fatalf("dismissal: %v, %v", ok, err)
	}
	fail := func() (string, error) { return "", errors.New(path) }
	failedSend := dropFunc(func(context.Context, []string, map[string]string) error { return errors.New(path) })
	for _, choose := range []func() (string, error){pick, fail} {
		if ok, err := pickForUpload(t.Context(), "failed", choose, failedSend); ok || err == nil || strings.Contains(err.Error(), path) {
			t.Fatalf("unsafe error: %v, %v", ok, err)
		}
	}
}
