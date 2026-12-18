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
	admission, err := endpoint.OpenGenerationAdmission(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := endpoint.GenerationSelection{Generation: proto.GenerationID(strings.Repeat("a", 64))}
	b := endpoint.GenerationSelection{Generation: proto.GenerationID(strings.Repeat("b", 64))}
	ready := func() error { return nil }
	if activateErr := admission.Activate(ctx, a, ready); activateErr != nil {
		t.Fatal(activateErr)
	}
	finish, err := admission.Reserve(ctx, a.Generation)
	if err != nil || finish == nil {
		t.Fatalf("current generation could not admit a spawn: %v", err)
	}
	defer finish()

	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	err = admission.Activate(wait, b, func() error {
		t.Error("replacement reached its bind while the old spawn still held admission")
		return nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startup with an outstanding admission: %v, want cancellation while waiting", err)
	}
	finish()
	if activateErr := admission.Activate(ctx, b, ready); activateErr != nil {
		t.Fatalf("publish after completion of the old spawn: %v", activateErr)
	}
	release, err := admission.Reserve(ctx, a.Generation)
	if release != nil {
		release()
		t.Fatal("old generation admitted a new spawn after publication")
	}
	if err != nil {
		t.Fatalf("old generation should be refused cleanly: %v", err)
	}
	release, err = admission.Reserve(ctx, b.Generation)
	if err != nil || release == nil {
		t.Fatalf("new generation failed to admit a spawn: %v", err)
	}
	release()
}
