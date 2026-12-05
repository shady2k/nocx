package session

import (
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestAttachAndSweepArbitrateAtTheAbsenceDeadline(t *testing.T) {
	for _, order := range []string{"attachment first", "sweep first"} {
		t.Run(order, func(t *testing.T) {
			var clock atomic.Int64
			const ttl = time.Hour
			drained := make(chan struct{})
			logger := logtest.Slog(t)
			svc := New(Options{
				Generation:    "generation",
				Spawner:       &lcSpawner{},
				Log:           logger,
				Now:           func() time.Time { return time.Unix(0, clock.Load()) },
				Limits:        Limits{UnclaimedSessionTTL: ttl},
				SweepInterval: time.Hour,
				OnDrained:     func() { close(drained) },
			})
			t.Cleanup(svc.Close)

			h := host.New(strings.NewReader(""), io.Discard, "generation", "instance", logger)
			release := svc.Bind(h)
			t.Cleanup(release)
			ctx := host.WithConnection(t.Context(), h)
			spawned, err := svc.spawn(ctx, proto.SpawnParams{Cols: 80, Rows: 24})
			if err != nil {
				t.Fatal(err)
			}
			hs, err := svc.find(spawned.Entry.Session)
			if err != nil {
				t.Fatal(err)
			}
			params := proto.AttachParams{Session: spawned.Entry.Session, Subscriber: "0123456789abcdef0123456789abcdef"}
			clock.Store(int64(ttl))

			if order == "attachment first" {
				if _, err := svc.attach(ctx, params); err != nil {
					t.Fatalf("attach at the deadline: %v", err)
				}
				svc.sweepExpired()
				if got, err := svc.find(params.Session); err != nil || got != hs {
					t.Fatalf("sweep lost the attached session: %v", err)
				}
				select {
				case <-hs.proc.Done():
					t.Fatal("sweep stopped the attached session")
				default:
				}
				return
			}

			// Stop the real closer after the sweep reserves expiry under
			// hs.mu. The entry must still exist when the late attach arrives.
			hs.terminationMu.Lock()
			unblock := sync.OnceFunc(hs.terminationMu.Unlock)
			swept := make(chan struct{})
			go func() {
				defer close(swept)
				svc.sweepExpired()
			}()
			t.Cleanup(func() {
				unblock()
				<-swept
			})
			waittest.WaitFor(t, "expiry reservation", func() bool {
				hs.mu.Lock()
				defer hs.mu.Unlock()
				return hs.expiring
			})
			if _, err := svc.attach(ctx, params); !errors.Is(err, ErrNoSuchSession) {
				t.Fatalf("attach after expiry reservation = %v, want ErrNoSuchSession", err)
			}
			release()
			unblock()
			waittest.WaitFor(t, "the helper drain after expiry", func() bool {
				select {
				case <-drained:
					return true
				default:
					return false
				}
			})
			if _, err := svc.find(params.Session); !errors.Is(err, ErrNoSuchSession) {
				t.Fatalf("session after drain = %v, want ErrNoSuchSession", err)
			}
		})
	}
}
