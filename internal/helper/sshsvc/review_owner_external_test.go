//go:build nocx_local_ssh

package sshsvc_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestLostCoordinatorReleasesProbeLease(t *testing.T) {
	f := newFixture(t, "pw", newSigner(t))
	s := newStand(t, &coordinator{password: "pw", verdict: proto.HostKeyTrusted, fingerprint: f.hostKeyFingerprint()})
	var holds atomic.Int64
	s.service.SetAdmission(func() (func(), error) { holds.Add(1); return func() { holds.Add(-1) }, nil })
	_, err := s.client.AcquireProbeLease(context.Background(), leaseParams(t, f, true))
	if err != nil {
		t.Fatal(err)
	}
	if holds.Load() != 1 {
		t.Fatalf("holds = %d", holds.Load())
	}
	_ = s.client.Close()
	select {
	case <-s.served:
	case <-time.After(5 * time.Second):
		t.Fatal("host did not stop")
	}
	if holds.Load() != 0 {
		t.Fatalf("coordinator loss leaked %d daemon holds", holds.Load())
	}
}

func TestLostCoordinatorReleasesIdleForward(t *testing.T) {
	f, s := forwardStand(t)
	var holds atomic.Int64
	s.service.SetAdmission(func() (func(), error) { holds.Add(1); return func() { holds.Add(-1) }, nil })
	_, err := s.client.OpenForward(context.Background(), proto.ForwardParams{Destination: destination(t, f), Bind: proto.ChannelTarget{Host: "127.0.0.1", Port: 0}})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.client.Close()
	select {
	case <-s.served:
	case <-time.After(5 * time.Second):
		t.Fatal("host did not stop")
	}
	if holds.Load() != 0 {
		t.Fatalf("idle forward leaked %d daemon holds", holds.Load())
	}
}
