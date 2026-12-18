package main

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/update"
	"github.com/shady2k/nocx/internal/version"
)

type windowHelperRollback struct{}

func rollbackAdmission() (*endpoint.GenerationAdmission, string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, "", err
	}
	admission, err := endpoint.OpenGenerationAdmission(endpoint.Dir(home))
	return admission, home, err
}

func (windowHelperRollback) Snapshot(ctx context.Context, build version.BuildIdentity) (update.RollbackHelper, error) {
	snapshot := update.RollbackHelper{Build: build}
	admission, _, err := rollbackAdmission()
	if err != nil {
		return snapshot, err
	}
	current, err := admission.Current(ctx)
	if errors.Is(err, endpoint.ErrNoEndpoint) {
		return snapshot, nil
	}
	if err == nil {
		snapshot.Generation = string(current.Generation)
		snapshot.Build = current.Release
	}
	return snapshot, err
}

func (windowHelperRollback) Plan(ctx context.Context, expected version.BuildIdentity, restored update.RollbackHelper) (update.HelperRollback, error) {
	plan := update.HelperRollback{Expected: update.RollbackHelper{Build: expected}, Restored: restored}
	admission, _, err := rollbackAdmission()
	if err != nil {
		return plan, err
	}
	current, err := admission.Current(ctx)
	if errors.Is(err, endpoint.ErrNoEndpoint) && restored.Generation == "" {
		return plan, nil
	}
	if err != nil {
		return plan, err
	}
	if current.Release.Equal(restored.Build) && (restored.Generation == "" || restored.Generation == string(current.Generation)) {
		// The candidate never selected a helper in this account.
		plan.Restored.Generation = string(current.Generation)
		return plan, nil
	}
	if !current.Release.Equal(expected) {
		return plan, endpoint.ErrGenerationChanged
	}
	target, err := admission.RestoreTarget(ctx, current, restored.Build, proto.GenerationID(restored.Generation))
	plan.Expected.Generation = string(current.Generation)
	plan.Restored.Generation = string(target)
	return plan, err
}

func (windowHelperRollback) Confirm(ctx context.Context, txID string, plan update.HelperRollback) error {
	admission, home, err := rollbackAdmission()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	restored := proto.GenerationID(plan.Restored.Generation)
	if restored == "" && plan.Expected.Generation != "" {
		return admission.RestoreUnselected(ctx, txID, proto.GenerationID(plan.Expected.Generation), plan.Expected.Build, plan.Restored.Build)
	}
	cfg := helperlocal.Config{Dir: endpoint.Dir(home), Generation: restored}
	return retryMissingRollbackHelper(restored, func() error {
		return confirmPreparedHelper(ctx, admission, txID, plan, cfg, home)
	})
}

func retryMissingRollbackHelper(restored proto.GenerationID, confirm func() error) error {
	err := confirm()
	if restored != "" && errors.Is(err, endpoint.ErrNoEndpoint) {
		// Retirement can remove an idle target between preparation and
		// the locked readiness check. Prepare it again outside the lock.
		// The second confirmation still checks the journal's exact owner.
		return confirm()
	}
	return err
}

func confirmPreparedHelper(ctx context.Context, admission *endpoint.GenerationAdmission, txID string, plan update.HelperRollback, cfg helperlocal.Config, home string) error {
	restored := cfg.Generation
	verify := func(ctx context.Context, _ endpoint.GenerationSelection) error {
		peer, err := helperlocal.Open(ctx, cfg)
		if err != nil {
			return err
		}
		return peer.Close()
	}
	if restored != "" {
		start := cfg
		start.Binary = deploy.InstalledPath(home, helperlocal.Platform(), string(restored))
		peer, err := helperlocal.PrepareRollback(ctx, start)
		if err != nil {
			return err
		}
		defer func() { _ = peer.Close() }()
	}
	if plan.Expected.Generation == "" || plan.Expected.Generation == plan.Restored.Generation {
		expectedBuild := plan.Expected.Build
		if plan.Expected.Generation == "" {
			expectedBuild = plan.Restored.Build
		}
		return admission.ConfirmSameOwner(ctx, txID, restored, expectedBuild, plan.Restored.Build, verify)
	}
	return admission.RestoreBuilds(ctx, endpoint.GenerationRollback{
		Transaction: txID, Expected: proto.GenerationID(plan.Expected.Generation), Restored: restored,
	}, plan.Expected.Build, plan.Restored.Build, verify)
}
