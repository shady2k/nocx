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

// PlanRemove snapshots the entries named by a delete confirmation.
func (r *BoundFiles) PlanRemove(ctx context.Context, name string) (proto.FSRemovePlan, error) {
	var plan proto.FSRemovePlan
	err := r.provider.call(ctx, proto.OpPlanRemove, name, proto.FSPathParams{Path: name}, &plan)
	return plan, err
}

// Remove deletes only the entries in the expected snapshot.
func (r *BoundFiles) Remove(ctx context.Context, params proto.FSRemoveParams) error {
	return r.mutateEntry(ctx, proto.OpRemove, params.Path, params)
}
