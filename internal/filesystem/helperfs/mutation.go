package helperfs

import (
	"context"
	"errors"

	"github.com/shady2k/nocx/internal/helper/proto"
)

func (r *BoundFiles) Mkdir(ctx context.Context, name string) error {
	return r.mutateEntry(ctx, proto.OpMkdir, name, proto.FSPathParams{Path: name})
}

func (r *BoundFiles) Rename(ctx context.Context, from, to string) error {
	return r.mutateEntry(ctx, proto.OpRename, to, proto.FSRenameParams{From: from, To: to})
}

func (r *BoundFiles) mutateEntry(ctx context.Context, op, name string, params any) error {
	var applied bool
	if err := r.provider.call(ctx, op, name, params, &applied); err != nil {
		return err
	}
	if !applied {
		return errors.New("filesystem: helper did not acknowledge the directory-entry change")
	}
	return nil
}
