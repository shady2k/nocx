package hostsvc

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/shady2k/nocx/internal/helper/proto"
	"golang.org/x/sys/unix"
)

func (s *Service) mkdirEntry(ctx context.Context, raw json.RawMessage) (any, error) {
	var p proto.FSPathParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	parent, name, err := s.openEntryParent(ctx, p.Path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	err = unix.Mkdirat(int(parent.Fd()), name, 0o777) //nolint:gosec // kernel descriptor; the host user's umask applies
	if errors.Is(err, fs.ErrExist) {
		return nil, &targetExists{path: p.Path}
	}
	return err == nil, err
}
