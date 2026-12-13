package serverpanel

import (
	"context"
	"encoding/hex"
	"path"

	"github.com/shady2k/nocx/internal/helper/proto"
)

type fileRemover interface {
	PlanRemove(context.Context, string) (proto.FSRemovePlan, error)
	Remove(context.Context, uint32, proto.FSRemoveParams) error
}

type fileRemovePlan struct {
	File     fileMetadata `json:"file"`
	Version  string       `json:"version"`
	NonEmpty bool         `json:"nonEmpty"`
}

func runFileRemoval(ctx context.Context, bridge Bridge, req fileCall) (any, Failure) {
	remover, ok := bridge.(fileRemover)
	if !ok {
		return nil, FailureUnsupported
	}
	if req.Op == "file.planRemove" {
		var args mkdirArgs
		if !decodeFrame(req.Args, &args, "path") || !validRemovePath(args.Path) {
			return nil, FailureUnsupported
		}
		plan, err := remover.PlanRemove(ctx, args.Path)
		return fileValue(fileRemovePlan{
			File:    panelMetadata(args.Path, plan.Mode, 0, 0, 0, 0),
			Version: plan.Version, NonEmpty: len(plan.Paths) > 1,
		}, err)
	}
	var args proto.FSRemoveParams
	if !decodeFrame(req.Args, &args, "path", "version") || !validRemovePath(args.Path) || len(args.Version) != 64 {
		return nil, FailureUnsupported
	}
	if _, err := hex.DecodeString(args.Version); err != nil {
		return nil, FailureUnsupported
	}
	return fileValue(true, remover.Remove(ctx, req.ID, args))
}

func validRemovePath(name string) bool {
	return validPanelPath(name) && path.Clean(name) == name && name != "/"
}
