package update

import (
	"context"
	"errors"

	"github.com/shady2k/nocx/internal/version"
)

// ErrRollbackPending means startup must wait for rollback reconciliation
// before opening a session.
var ErrRollbackPending = errors.New("update rollback is awaiting reconciliation")

// RollbackHelper records an observed selection, including its release
// metadata. Without a selection, Build identifies the supplying bundle.
type RollbackHelper struct {
	Generation string                `json:"generation"`
	Build      version.BuildIdentity `json:"build"`
}

// HelperRollback is the durable handoff from bundle exchange to admission.
type HelperRollback struct {
	Expected RollbackHelper `json:"expected"`
	Restored RollbackHelper `json:"restored"`
	Confirm  bool           `json:"confirm,omitempty"`
}

// HelperRollbackCoordinator resolves and confirms an updater-owned transfer.
// Confirmation is replayed on recovery with the same transaction and pair.
type HelperRollbackCoordinator interface {
	Snapshot(ctx context.Context, build version.BuildIdentity) (RollbackHelper, error)
	Plan(ctx context.Context, expected version.BuildIdentity, restored RollbackHelper) (HelperRollback, error)
	Confirm(ctx context.Context, transaction string, plan HelperRollback) error
}
