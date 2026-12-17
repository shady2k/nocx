//go:build linux || darwin

package endpoint_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestGenerationPublicationWaitsForAnAdmittedSpawn(t *testing.T) {
	ctx := t.Context()
	dir := endpoint.Dir(helperHome(t))
	a, err := endpoint.OpenGenerationAdmission(dir, proto.GenerationID(strings.Repeat("a", 64)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := endpoint.OpenGenerationAdmission(dir, proto.GenerationID(strings.Repeat("b", 64)))
	if err != nil {
		t.Fatal(err)
	}
	ready := func() error { return nil }
	if activateErr := a.Activate(ctx, ready); activateErr != nil {
		t.Fatal(activateErr)
	}
	finish, err := a.Reserve(ctx)
	if err != nil || finish == nil {
		t.Fatalf("current generation could not admit a spawn: %v", err)
	}
	defer finish()

	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	err = b.Activate(wait, func() error {
		t.Error("replacement reached its bind while the old spawn still held admission")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startup with an outstanding admission: %v, want cancellation while waiting", err)
	}
	finish()
	if activateErr := b.Activate(ctx, ready); activateErr != nil {
		t.Fatalf("publish after completion of the old spawn: %v", activateErr)
	}
	release, err := a.Reserve(ctx)
	if release != nil {
		release()
		t.Fatal("old generation admitted a new spawn after publication")
	}
	if err != nil {
		t.Fatalf("old generation should be refused cleanly: %v", err)
	}
	release, err = b.Reserve(ctx)
	if err != nil || release == nil {
		t.Fatalf("new generation failed to admit a spawn: %v", err)
	}
	release()
}
