package hostsvc

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/shady2k/nocx/internal/fsatomic"
	"github.com/shady2k/nocx/internal/helper/proto"
)

func (s *Service) renameEntry(ctx context.Context, raw json.RawMessage) (any, error) {
	var p proto.FSRenameParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	fromParent, fromName, err := s.openEntryParent(ctx, p.From)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fromParent.Close() }()
	toParent, toName, err := s.openEntryParent(ctx, p.To)
	if err != nil {
		return nil, err
	}
	defer func() { _ = toParent.Close() }()
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	// The opened directories anchor both names. Neither the source nor the
	// destination's last component is resolved, so dangling links count as
	// entries and symlinks can be moved without touching their targets.
	err = fsatomic.RenameNoReplaceAt(int(fromParent.Fd()), fromName, int(toParent.Fd()), toName) //nolint:gosec // file descriptors are kernel ints
	if errors.Is(err, fs.ErrExist) {
		return nil, &targetExists{path: p.To}
	}
	return err == nil, err
}

func (s *Service) openEntryParent(ctx context.Context, path string) (*os.File, string, error) {
	dir, name := filepath.Split(path)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || name == "" || name == "." || name == ".." || strings.ContainsRune(name, 0) {
		return nil, "", &badParams{reason: "expected an absolute directory entry"}
	}
	parent, err := s.provider.Canonical(ctx, filepath.Clean(dir))
	if err != nil {
		return nil, "", err
	}
	f, err := os.OpenFile(parent, os.O_RDONLY|syscall.O_DIRECTORY, 0) //nolint:gosec // a parent supplied to a host-owned filesystem operation
	if err != nil {
		return nil, "", err
	}

	return f, name, nil
}
