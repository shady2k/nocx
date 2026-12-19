package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/downloadsave"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/settings"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/storage/storagetest"
	"github.com/shady2k/nocx/internal/update"
	"github.com/shady2k/nocx/internal/version"
)

func TestDesktopAssetMiddleware(t *testing.T) {
	options := desktopAssetOptions()
	for _, tc := range []struct {
		method string
		path   string
		probe  bool
		// document marks the two spellings of the app document: the response
		// that carries the frame-ancestors policy no <meta> element may carry.
		document bool
	}{
		{method: http.MethodHead, path: "/wails/custom.js", probe: true},
		{method: http.MethodGet, path: "/wails/custom.js"},
		{method: http.MethodGet, path: "/wails/runtime.js"},
		{method: http.MethodHead, path: "/wails/runtime.js"},
		{method: http.MethodPost, path: "/wails/runtime"},
		{method: http.MethodGet, path: "/", document: true},
		{method: http.MethodHead, path: "/", document: true},
		{method: http.MethodGet, path: "/index.html", document: true},
		{method: http.MethodHead, path: "/index.html", document: true},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, tc.path, nil)
			response := httptest.NewRecorder()
			calls := 0
			var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r != request || r.Method != tc.method || r.URL.RequestURI() != tc.path {
					t.Errorf("downstream did not receive the original request: %s %s", r.Method, r.URL.RequestURI())
				}
				w.Header().Set("X-Downstream", "called")
				w.WriteHeader(http.StatusNotFound)
			})
			if options.Middleware != nil {
				handler = options.Middleware(handler)
			}
			handler.ServeHTTP(response, request)

			if tc.probe {
				if response.Code != http.StatusNoContent || calls != 0 {
					t.Errorf("status = %d, downstream calls = %d; want 204 and 0", response.Code, calls)
				}
				if contentType := response.Header().Get("Content-Type"); contentType != "text/plain; charset=utf-8" {
					t.Errorf("Content-Type = %q, want text/plain; charset=utf-8", contentType)
				}
				if response.Body.Len() != 0 {
					t.Errorf("body = %q, want empty", response.Body.String())
				}
				return
			}

			// The app document is the only response allowed to claim frames:
			// WebKit ignores frame-ancestors in a <meta> element and reports it
			// as an error on every load, so the policy has to arrive as a
			// header. Nothing else may be framed, and no other response is
			// touched: the handler's own Content-Security-Policy would be
			// overwritten by a blanket Set.
			wantPolicy := ""
			if tc.document {
				wantPolicy = "frame-ancestors 'none'"
			}
			if got := response.Header().Get("Content-Security-Policy"); got != wantPolicy {
				t.Errorf("Content-Security-Policy = %q, want %q", got, wantPolicy)
			}

			if calls != 1 || response.Code != http.StatusNotFound || response.Header().Get("X-Downstream") != "called" {
				t.Errorf("downstream calls = %d, response = %d %v; want one call and its response",
					calls, response.Code, response.Header())
			}
		})
	}
}

func TestRestartWindowStartsInstalledPathBeforeQuitting(t *testing.T) {
	started := ""
	quit := 0
	order := []string{}
	app := &WailsApp{
		updateInstallPath: "/chosen/nocx.AppImage",
		restartWindowFn:   func(path string) error { started = path; order = append(order, "start"); return nil },
		quit: &quitSeam{
			logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			quit:   func() { quit++; order = append(order, "quit") },
		},
	}
	if err := app.RestartWindow(); err != nil {
		t.Fatalf("RestartWindow: %v", err)
	}
	if started != "/chosen/nocx.AppImage" {
		t.Fatalf("started %q, want selected install target", started)
	}
	if quit != 1 {
		t.Fatalf("quit called %d times, want once after successful start", quit)
	}
	if got, want := strings.Join(order, ","), "start,quit"; got != want {
		t.Fatalf("restart order = %q, want %q", got, want)
	}
}

func TestRestartWindowKeepsCurrentWindowWhenStartFails(t *testing.T) {
	quit := 0
	app := &WailsApp{
		updateInstallPath: "/chosen/nocx.AppImage",
		restartWindowFn:   func(string) error { return errors.New("launch refused") },
		quit:              &quitSeam{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), quit: func() { quit++ }},
	}
	err := app.RestartWindow()
	if err == nil || !strings.Contains(err.Error(), "launch refused") {
		t.Fatalf("RestartWindow error = %v, want launch failure", err)
	}
	if quit != 0 {
		t.Fatalf("quit called %d times after launch failure, want 0", quit)
	}
}

func TestResolveBackendReportsSuccessAndFailure(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		w := &WailsApp{
			logger: slog.Default(),
			launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
				return coordinator.Launch{Hello: coordinator.Hello{
					WSAddress: "127.0.0.1:4321",
					WSToken:   "capability-token",
				}}, nil
			},
		}

		got := w.ResolveBackend()
		want := BackendResolution{
			OK:    true,
			Host:  "127.0.0.1",
			Port:  4321,
			Token: "capability-token",
		}
		if got != want {
			t.Fatalf("ResolveBackend() = %#v, want %#v", got, want)
		}
	})

	t.Run("held update reports the window build", func(t *testing.T) {
		w := &WailsApp{
			launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
				return coordinator.Launch{Held: true, Hello: coordinator.Hello{
					WSAddress: "127.0.0.1:4321", WSToken: "capability-token",
				}}, nil
			},
		}
		got := w.ResolveBackend()
		info := version.Info()
		if !got.OK || !strings.Contains(got.WindowBuild, info.Commit) ||
			!strings.Contains(got.WindowBuild, info.Build) || !strings.Contains(got.WindowBuild, info.Date) {
			t.Fatalf("held launch did not expose its window build: %#v", got)
		}
	})

	t.Run("failure", func(t *testing.T) {
		cause := errors.New("server could not start")
		failure := coordinator.NewLaunchFailure(
			coordinator.FailureNotReady,
			"The backend is not ready.",
			"Retry the launch.",
			cause,
		)
		w := &WailsApp{
			logger: slog.Default(),
			launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
				return coordinator.Launch{}, failure
			},
		}

		got := w.ResolveBackend()
		want := BackendResolution{
			Kind:    string(coordinator.FailureNotReady),
			Message: failure.Message,
			Remedy:  failure.Remedy,
		}
		if got != want {
			t.Fatalf("ResolveBackend() = %#v, want %#v", got, want)
		}
	})
}

func TestHostSaveDownloadUsesTheDiscoveredCoordinator(t *testing.T) {
	const ticket = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/download/"+ticket {
			t.Error("unexpected download request")
		}
		_, _ = io.WriteString(w, "saved bytes")
	}))
	defer server.Close()
	hello := coordinator.Hello{WSAddress: strings.TrimPrefix(server.URL, "http://")}
	w := &WailsApp{launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
		return coordinator.Launch{Hello: hello}, nil
	}}
	t.Cleanup(func() { _ = w.ServiceShutdown() })
	if got := w.ResolveBackend(); !got.OK {
		t.Fatal(got)
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "file")
	id, err := w.downloads.Prepare(target, w.downloadBackend())
	if err != nil {
		t.Fatal(err)
	}
	saved := w.HostSaveDownload(id, "transfer", ticket)
	if saved.Outcome != downloadOutcomeSaved || saved.Path != target || saved.Warning != "" {
		t.Fatalf("save = %+v", saved)
	}
	got, err := os.ReadFile(target) //nolint:gosec // fixture in t.TempDir
	if err != nil || string(got) != "saved bytes" {
		t.Fatalf("file = %q, %v", got, err)
	}

	// A destination prepared against one coordinator cannot be redeemed from
	// another: the ticket was minted by the first one, and the second never
	// saw it. The window answers the refusal instead of sending it onward.
	replacement := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a ticket travelled to the coordinator that replaced its owner")
	}))
	defer replacement.Close()
	id, err = w.downloads.Prepare(filepath.Join(dir, "other"), w.downloadBackend())
	if err != nil {
		t.Fatal(err)
	}
	hello.WSAddress = strings.TrimPrefix(replacement.URL, "http://")
	if got := w.ResolveBackend(); !got.OK {
		t.Fatal(got)
	}
	if out := w.HostSaveDownload(id, "transfer", ticket); out.Outcome != downloadOutcomeFailed ||
		out.Reason != downloadsave.CodeCoordinator {
		t.Fatalf("changed coordinator: %+v", out)
	}
}

func TestResolveBackendReturnsHeldStartupFailureBeforeRetry(t *testing.T) {
	failure := coordinator.NewLaunchFailure(
		coordinator.FailureProfileUnusable,
		"The profile directories could not be used.",
		"Check the profile directories, then retry.",
		nil,
	)
	attempts := 0
	w := &WailsApp{
		logger:        slog.Default(),
		launchFailure: failure,
		launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
			attempts++
			return coordinator.Launch{Hello: coordinator.Hello{
				WSAddress: "127.0.0.1:4322",
				WSToken:   "new-token",
			}}, nil
		},
	}

	if got := w.ResolveBackend(); got.Kind != string(coordinator.FailureProfileUnusable) {
		t.Fatalf("first ResolveBackend() = %#v, want held failure", got)
	}
	if attempts != 0 {
		t.Fatalf("first ResolveBackend launched %d times, want 0", attempts)
	}
	if got := w.ResolveBackend(); !got.OK || got.Port != 4322 || got.Token != "new-token" {
		t.Fatalf("retry ResolveBackend() = %#v, want successful retry", got)
	}
	if attempts != 1 {
		t.Fatalf("retry launched %d times, want 1", attempts)
	}
}

type pendingRollbackUpdater struct {
	update.Updater
	ready bool
}

func (u *pendingRollbackUpdater) Reconcile(context.Context) error {
	if !u.ready {
		return update.ErrRollbackPending
	}
	return nil
}

func TestResolveBackendWaitsForTheRollbackBeforeOpeningTheFirstTab(t *testing.T) {
	updater := &pendingRollbackUpdater{}
	launches := 0
	window := &WailsApp{
		updater: updater, rollbackPending: true,
		launchFailure: rollbackLaunchFailure(update.ErrRollbackPending),
		launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
			launches++
			if !updater.ready {
				t.Fatal("the startup tab could reach a coordinator before rollback confirmation")
			}
			return coordinator.Launch{Hello: coordinator.Hello{
				WSAddress: "127.0.0.1:4322", WSToken: "restored",
			}}, nil
		},
	}
	for range 2 {
		if result := window.ResolveBackend(); result.OK || result.Kind != string(coordinator.FailureNotReady) {
			t.Fatalf("ResolveBackend while rollback is pending = %+v", result)
		}
	}
	updater.ready = true
	if result := window.ResolveBackend(); !result.OK || result.Token != "restored" || launches != 1 {
		t.Fatalf("ResolveBackend after rollback = %+v, launches=%d", result, launches)
	}
}

func TestResolveBackendOffersUpdateRestartOnlyAfterTheHoldIsSaved(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		kind coordinator.FailureKind
	}{
		{"saved", nil, coordinator.FailureUpdateRestartRequired},
		{"write refused", errors.New("journal is read-only"), coordinator.FailureIncompatible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := coordinator.NewLaunchFailure(coordinator.FailureUpdateRestartRequired,
				"The installed update is waiting for the nocx server to restart.", "Close nocx.", errors.New("stop refused"))
			failure.BlockingBuild = &coordinator.Build{Version: "0.9.3", Commit: "before"}
			probe := coordinator.NewLaunchProbe()
			w := &WailsApp{
				logger: logtest.Slog(t), probe: probe,
				updater: &stubUpdater{state: update.UpdateState{Pending: true}, err: tc.err},
				launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
					return coordinator.Launch{}, failure
				},
			}
			resolution := w.ResolveBackend()
			if resolution.OK || resolution.Token != "" || resolution.Kind != string(tc.kind) {
				t.Fatalf("ResolveBackend() = %+v; want %s without a backend address", resolution, tc.kind)
			}
			if _, err := probe.AnsweringCoordinator(t.Context()); err == nil {
				t.Fatal("the incompatible coordinator became eligible for health certification")
			}
			if state := w.GetUpdateState(); state.HeldByOlderCoordinator != (tc.err == nil) {
				t.Fatalf("the recovery action and the durable hold must agree: %+v", state)
			}
		})
	}
}

// A notice is only a notice once somebody has seen it.
//
// The launcher announces what it did BEFORE it can show anything: a dialog
// needs a window, and at that moment in startup there is none (Wails creates
// the window after the services start). showNotices therefore has to survive
// having nowhere to put the notice — and it did not: it drained the recorder
// first and then returned early, so the one message an upgrade depends on was
// dropped on exactly the launch that has to deliver it (nocx-1ebrs.6).
func TestShowNoticesKeepsWhatItCannotShow(t *testing.T) {
	w := &WailsApp{logger: logtest.Slog(t)}
	w.notices.Announce(coordinator.Notice{
		Kind: coordinator.NoticeSessionsLost,
		Message: "The running nocx backend needs to restart because it speaks discovery protocol 64 and " +
			"this build speaks 65. Some sessions may end during the restart.",
	})

	// No Wails application in this process: this is the startup case, and it
	// is also the only way to see the difference between "shown" and "thrown
	// away".
	w.showNotices()

	if held := w.notices.drain(); len(held) != 1 {
		t.Fatalf("after a show with no window, %d notice(s) are still waiting; want 1 — "+
			"a notice that is neither shown nor kept is a notice nobody will ever see", len(held))
	}
}

// recordingShell is a shellWindow that remembers what it was asked to do, in
// order. The order is the point: a dialog raised before the window is the
// defect, so "which call came first" is the assertion.
//
// Present runs on its own goroutine (nocx-vh2hr.1.19), so the memory it keeps
// is behind a mutex and each presentation signals a channel the test waits on
// rather than sleeping.
type recordingShell struct {
	mu        sync.Mutex
	calls     []string
	notices   []coordinator.Notice
	presented chan coordinator.Notice
}

func newRecordingShell() *recordingShell {
	return &recordingShell{presented: make(chan coordinator.Notice, 8)}
}

func (s *recordingShell) Show() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "show")
}

func (s *recordingShell) Present(n coordinator.Notice) {
	s.mu.Lock()
	s.calls = append(s.calls, "present")
	s.notices = append(s.notices, n)
	s.mu.Unlock()
	s.presented <- n
}

func (s *recordingShell) snapshot() ([]string, []coordinator.Notice) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...), append([]coordinator.Notice(nil), s.notices...)
}

// The bead's regression test, at the seam the launch resolves on.
//
// A launch that replaced an incompatible coordinator has to end with a window —
// that is what the person was left without, on the one launch every existing
// user takes — and the one sentence explaining what happened has to reach it,
// after the window and not before.
func TestAReplacementEndsWithAWindowAndThenTheNotice(t *testing.T) {
	shell := newRecordingShell()
	w := &WailsApp{
		logger: logtest.Slog(t),
		shell:  shell,
		launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
			return coordinator.Launch{
				Hello:    coordinator.Hello{WSAddress: "127.0.0.1:4323", WSToken: "token"},
				Spawned:  true,
				Replaced: true,
			}, nil
		},
	}
	w.notices.Announce(coordinator.Notice{
		Kind: coordinator.NoticeSessionsLost,
		Message: "The running nocx backend needs to restart because it speaks discovery protocol 64 and " +
			"this build speaks 65. Some sessions may end during the restart.",
	})

	if got := w.ResolveBackend(); !got.OK {
		t.Fatalf("ResolveBackend() = %#v, want a resolved backend after a replacement", got)
	}

	// The notice is presented off the caller's goroutine, so wait for the
	// presentation rather than reading the shell at the instant of return
	// (nocx-vh2hr.1.19). The ORDER is still the contract.
	select {
	case <-shell.presented:
	case <-time.After(5 * time.Second):
		t.Fatal("the notice was never presented")
	}
	calls, notices := shell.snapshot()
	if len(calls) != 2 || calls[0] != "show" || calls[1] != "present" {
		t.Fatalf("the shell was asked for %v; want [show present] — the window first, then "+
			"what the launcher did", calls)
	}
	if len(notices) != 1 || notices[0].Kind != coordinator.NoticeSessionsLost {
		t.Fatalf("the shell was given %#v; want the sessions-lost notice", notices)
	}
	if left := w.notices.drain(); len(left) != 0 {
		t.Fatalf("%d notice(s) still recorded after they were shown; want 0", len(left))
	}
}

// blockingShell presents the way GTK3 does: Present does not return until the
// person presses the dialog. It is the defect's shape, not a mock convenience.
type blockingShell struct {
	presented chan coordinator.Notice
	release   chan struct{}
}

func (s *blockingShell) Show() {}

func (s *blockingShell) Present(n coordinator.Notice) {
	s.presented <- n
	<-s.release
}

// AN UNPRESSED DIALOG MUST NOT HOLD THE WINDOW SHUT (nocx-vh2hr.1.19).
//
// On GTK3 a Wails message dialog runs gtk_dialog_run from the thread that
// raises it, and a binding call runs on that thread — so a notice shown
// inline keeps ResolveBackend open until somebody presses OK. The renderer's
// first call then never settles: it never learns the backend's address, never
// connects, the first pane never opens, ReportHealthy never runs and the
// update journal is left for the next launch to count. Measured on the real
// Wails v3 beta.9 GTK3 path, 2026-11-05: the goroutine dump sat in
// gtk_dialog_run under ResolveBackend while the renderer showed "Cannot reach
// the nocx backend / Reconnecting".
//
// So the resolution must return while the dialog is still up, AND the person
// must still be told. Both ends are asserted here.
func TestAnUnpressedNoticeDoesNotHoldTheLaunchOpen(t *testing.T) {
	shell := &blockingShell{presented: make(chan coordinator.Notice, 1), release: make(chan struct{})}
	t.Cleanup(func() { close(shell.release) })
	w := &WailsApp{
		logger: logtest.Slog(t),
		shell:  shell,
		launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
			return coordinator.Launch{
				Hello:    coordinator.Hello{WSAddress: "127.0.0.1:4323", WSToken: "token"},
				Spawned:  true,
				Replaced: true,
			}, nil
		},
	}
	w.notices.Announce(coordinator.Notice{
		Kind: coordinator.NoticeSessionsLost,
		Message: "The running nocx backend needs to restart because it speaks discovery protocol 64 and " +
			"this build speaks 65. Some sessions may end during the restart.",
	})

	resolved := make(chan BackendResolution, 1)
	go func() { resolved <- w.ResolveBackend() }()

	select {
	case got := <-resolved:
		if !got.OK {
			t.Fatalf("ResolveBackend() = %#v, want a resolved backend", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ResolveBackend never returned while the notice was unpressed: the dialog is " +
			"running its own loop on the caller's goroutine, so the renderer never receives an " +
			"endpoint and the update can never be reported healthy")
	}

	select {
	case notice := <-shell.presented:
		if notice.Kind != coordinator.NoticeSessionsLost {
			t.Fatalf("the person was shown %#v; want the sessions-lost notice", notice)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the notice was never presented: a resolution that returns by dropping the " +
			"sentence is the other half of the same defect")
	}
}

// THE SHELL RAISES A WINDOW, IT DOES NOT BUILD ONE (ADR-0095).
//
// v0.6.1's Linux AppImage crashed on every launch, before WebKit's helper
// processes were spawned, with a Go register dump and `signal arrived during
// cgo execution` inside gtk_application_window_new. The path was the one this
// test stands on: afterLaunch asked the shell to raise the window during
// startup, and `WebviewWindow.Show` — which shows only what exists — CREATES
// the platform window when there is none, on the GTK3 main thread, before
// `g_application_run` has registered the application.
//
// So the rule is stated where it can be checked: a window the platform has not
// built is not raised, and one it has, is.
func TestTheShellRaisesOnlyAWindowThePlatformHasBuilt(t *testing.T) {
	t.Run("not built yet: nothing is created", func(t *testing.T) {
		window := &raisableDouble{built: false}
		shell := &wailsShell{window: window, logger: logtest.Slog(t)}

		shell.Show()

		if window.shows != 0 {
			t.Fatalf("the shell asked Wails for a window %d time(s) before the platform built one; "+
				"want 0 — Wails' Show CREATES the window at that moment, and on GTK3 that is "+
				"gtk_application_window_new before g_application_run, which segfaults", window.shows)
		}
	})

	t.Run("built and on screen: raised", func(t *testing.T) {
		window := &raisableDouble{built: true}
		shell := &wailsShell{window: window, logger: logtest.Slog(t)}

		shell.Show()

		if window.shows != 1 {
			t.Fatalf("the shell raised the window %d time(s); want 1 — a launch that has a window "+
				"on screen must end with it in front", window.shows)
		}
	})
}

// raisableDouble is the window Wails owns, reduced to the two questions
// [wailsShell.Show] asks it.
type raisableDouble struct {
	built bool
	shows int
}

func (w *raisableDouble) IsVisible() bool { return w.built }

func (w *raisableDouble) Show() application.Window {
	w.shows++
	return nil
}

// ── the quit chord and the quit item (nocx-1ebrs.13) ─────────────────────
//
// THE OWNER'S REGRESSION IS "Cmd+Q with the command editor focused quits". A
// Go test cannot press a key on a Mac, so it drives the callback AppKit itself
// invokes for that chord — the window's binding for it — and stops at the
// DECISION rather than at the process: [quitSeam.quit] is the seam, and a test
// records the decision instead of ending the run.
//
// What it does not simulate is focus, and that is the point rather than a gap:
// a window key equivalent is claimed before the responder chain runs, so the
// answer cannot depend on which surface holds the keyboard. A test that
// pretended to focus a DOM element here would assert a state this process has
// no access to and would pass through the defect the bead describes.

// quittingApp returns a seam whose decision a test can read, plus the number
// of times that decision was taken.
func quittingApp(t *testing.T) (*quitSeam, *int) {
	t.Helper()
	asked := 0
	return &quitSeam{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		quit:   func() { asked++ },
	}, &asked
}

func TestQuitChordQuitsTheApplication(t *testing.T) {
	quit, asked := quittingApp(t)

	bindings := quit.keyBindings("darwin")
	if bindings == nil {
		t.Fatal("darwin window claims no key bindings, so Cmd+Q reaches the webview")
	}
	// THE SPELLING IS PART OF THE TEST. "cmd+q" is what the window builds out
	// of the NSEvent it receives, and an entry under any other spelling is an
	// entry Wails will not match against that event.
	chord, ok := bindings["cmd+q"]
	if !ok {
		t.Fatalf("darwin window claims %v, want the quit chord under its event spelling \"cmd+q\"", bindingKeys(bindings))
	}

	chord(nil)

	if *asked != 1 {
		t.Fatalf("Cmd+Q took the quit decision %d times, want 1", *asked)
	}
}

func TestQuitChordStaysTheShellsKey(t *testing.T) {
	quit, asked := quittingApp(t)

	// Ctrl+Q is XON: a person sends it to the program in the pane to resume
	// output it paused. Claiming it on a platform whose menu bar does not
	// advertise the chord would take that key away from the terminal.
	if bindings := quit.keyBindings("linux"); bindings != nil {
		t.Fatalf("linux claims %v, want no claim on a key that belongs to the program", bindingKeys(bindings))
	}
	if *asked != 0 {
		t.Fatalf("no chord was pressed, but the quit decision was taken %d times", *asked)
	}
}

func TestQuitMenuItemIsOursAndCarriesTheChord(t *testing.T) {
	quit, _ := quittingApp(t)

	// A menu with no items is enough: the item is built here and added to the
	// application menu by [quitSeam.menu]. What this pins is that the item a
	// person reads in the menu bar is OUR item, labelled and accelerated by the
	// same constants the chord uses — the platform's role item carries AppKit's
	// own label and action, which is the item that worked while the chord did
	// not.
	item := quit.addQuitItem(application.NewMenu(), "nocx")

	if got, want := item.Label(), "Quit nocx"; got != want {
		t.Fatalf("menu item label = %q, want %q", got, want)
	}
	accelerator := item.GetAccelerator()
	if !strings.HasSuffix(accelerator, "+Q") {
		t.Fatalf("menu item accelerator = %q, want a command-or-control modifier and Q", accelerator)
	}
}

// TestQuitAsksNothingOfTheBackend is the stuck-session clause of the bead's
// DONE WHEN. A pane whose shell integration never reached its hello lives in
// nocx-server; this window holds no session state, and the only thing a quit
// runs in this process is [WailsApp.shutdown], which logs. So no session,
// stuck or otherwise, can hold a quit open — asserted by making the launcher
// fail the test if a quit touches it.
func TestApplicationMenuUsesProductHelpAndFunctionalShowAll(t *testing.T) {
	application.New(application.Options{Name: "nocx"})
	quit, _ := quittingApp(t)
	var opened string
	menu, openDocumentation, restartItem, processesItem := quit.menu("nocx", func(url string) error {
		opened = url
		return nil
	}, func(*application.Context) {}, func(*application.Context) {})

	if menu.FindByRole(application.ShowAll) == nil {
		t.Fatal("Window menu has no functional Show All item")
	}
	help := menu.ItemAt(5)
	if help == nil || help.Label() != "Help" || !help.IsSubmenu() {
		t.Fatalf("Help entry = %v, want Help submenu", help)
	}
	learnMore := help.GetSubmenu().ItemAt(0)
	if learnMore == nil || learnMore.Label() != "Learn More" {
		t.Fatal("Help menu is missing Learn More")
	}
	restart := help.GetSubmenu().ItemAt(1)
	if restart == nil || restart != restartItem || restart.Label() != "Restart server" {
		t.Fatal("Help menu is missing Restart server")
	}
	if processes := help.GetSubmenu().ItemAt(2); processes == nil || processes != processesItem || processes.Label() != "Processes" {
		t.Fatal("Help menu is missing Processes")
	}
	openDocumentation(nil)
	if opened != "https://shady2k.github.io/nocx/" {
		t.Fatalf("Learn More opened %q, want product documentation", opened)
	}
}

func TestQuitAsksNothingOfTheBackend(t *testing.T) {
	w := &WailsApp{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		launchCoordinatorFn: func(context.Context, string) (coordinator.Launch, error) {
			t.Error("the quit path asked the launcher for a backend")
			return coordinator.Launch{}, errors.New("unreachable")
		},
	}
	quit, asked := quittingApp(t)
	quit.quit = func() { w.shutdown(); *asked++ }

	quit.keyBindings("darwin")["cmd+q"](nil)

	if *asked != 1 {
		t.Fatalf("quit decision taken %d times, want 1", *asked)
	}
}

func bindingKeys(bindings map[string]func(application.Window)) []string {
	keys := make([]string, 0, len(bindings))
	for key := range bindings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// ---------------------------------------------------------------------------
// CheckForUpdate — the seam the renderer's startup check goes through
// (nocx-1ebrs.36)
// ---------------------------------------------------------------------------

// signedUpdateServer serves a signed manifest whose only artefact matches the
// platform this test runs on, so the check path is exercised the way the
// shipped app exercises it on every host.
func signedUpdateServer(t *testing.T, version string) (*httptest.Server, []update.ManifestKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := update.NewPlatform().ArtifactID()
	m := update.Manifest{
		Version:  version,
		Released: "2026-10-21T00:00:00Z",
		NotesURL: "https://example.com/releases/v" + version,
		Artifacts: []update.Artifact{{
			OS:     id.OS,
			Arch:   id.Arch,
			Format: id.Format,
			URL:    "https://example.com/nocx-" + version,
			SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
			Size:   1,
		}},
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(body)
		case "/manifest.json.sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, []update.ManifestKey{{Algorithm: update.Ed25519, Bytes: pub}}
}

// updaterBuiltAsMainBuildsIt wires the updater exactly as ServiceStartup does
// — GitHubManifestFetcher over a nil client — pointed at the test server.
func updaterBuiltAsMainBuildsIt(t *testing.T, srv *httptest.Server, keyring []update.ManifestKey) update.Updater {
	t.Helper()
	fetcher := update.NewGitHubManifestFetcher(nil)
	fetcher.BaseURL = srv.URL
	return update.NewUpdater(update.UpdaterConfig{
		Platform:       update.NewPlatform(),
		Fetcher:        fetcher,
		Keyring:        keyring,
		CurrentVersion: "0.0.1",
		InstallPath:    filepath.Join(t.TempDir(), "nocx"),
		StateDir:       t.TempDir(),
		Logger:         log.NewSlogAdapter(logtest.Slog(t)),
	})
}

// An update newer than the running version must be REPORTED through the seam
// the renderer calls at startup, not swallowed. On 0.6.0 this seam panicked
// inside the fetcher on every call (nocx-1ebrs.36). Red first.
func TestCheckForUpdateReportsANewerVersionThroughTheAppSeam(t *testing.T) {
	srv, keyring := signedUpdateServer(t, "9.9.9")
	w := &WailsApp{
		updater: updaterBuiltAsMainBuildsIt(t, srv, keyring),
		logger:  logtest.Slog(t),
	}

	info, err := w.CheckForUpdate()
	if err != nil {
		t.Fatalf("check through the app seam: %v", err)
	}
	if info == nil {
		t.Fatal("an update newer than the running version was swallowed — the seam returned null")
	}
	if info.Version != "9.9.9" {
		t.Errorf("reported version = %q, want 9.9.9", info.Version)
	}
}

// The paired failure path: a server that errors must come back out of the
// seam as an error the renderer can surface, not as a silent null.
func TestCheckForUpdateReportsAFailedCheckThroughTheAppSeam(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	w := &WailsApp{
		updater: updaterBuiltAsMainBuildsIt(t, srv, []update.ManifestKey{{Algorithm: update.Ed25519, Bytes: testPublicKey(t)}}),
		logger:  logtest.Slog(t),
	}

	info, err := w.CheckForUpdate()
	if err == nil {
		t.Fatal("a failed check must be reported as an error, not swallowed")
	}
	if !strings.Contains(err.Error(), "update check failed") {
		t.Errorf("error should say what failed, got: %v", err)
	}
	if info != nil {
		t.Errorf("a failed check must not report an update, got %+v", info)
	}
}

// testPublicKey mints a throwaway key so a failing check can still get past
// keyring construction — the failure happens in the fetch, before any key is
// consulted.
func testPublicKey(t *testing.T) ed25519.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// ---------------------------------------------------------------------------
// SetUpdateChannel — the window binding that makes the stored setting select
// the manifest the next check fetches (nocx-1ebrs.35.1, ADR-0097)
// ---------------------------------------------------------------------------

// signedChannelServer serves TWO signed manifests, one per channel root, with
// different versions, and records which root each request hit — so a test can
// prove the SELECTED channel was fetched, not just that a fetch happened.
func signedChannelServer(t *testing.T, stable, nightly string) (*httptest.Server, []update.ManifestKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := update.NewPlatform().ArtifactID()
	manifest := func(version string) []byte {
		m := update.Manifest{
			Version:  version,
			Released: "2026-10-21T00:00:00Z",
			NotesURL: "https://example.com/releases/v" + version,
			Artifacts: []update.Artifact{{
				OS:     id.OS,
				Arch:   id.Arch,
				Format: id.Format,
				URL:    "https://example.com/nocx-" + version,
				SHA256: "0000000000000000000000000000000000000000000000000000000000000000",
				Size:   1,
			}},
		}
		body, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	bodies := map[string][]byte{"/stable": manifest(stable), "/nightly": manifest(nightly)}
	sigs := make(map[string][]byte, len(bodies))
	for root, body := range bodies {
		sigs[root] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body)))
	}
	var mu sync.Mutex
	fetched := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		root := path.Dir(r.URL.Path)
		body, ok := bodies[root]
		if !ok {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		fetched[root]++
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, ".sig") {
			_, _ = w.Write(sigs[root])
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, []update.ManifestKey{{Algorithm: update.Ed25519, Bytes: pub}}
}

// channelUpdaterAsMainBuildsIt wires the updater the way ServiceStartup does,
// both channel roots pointed at the test server, and hands back the fetcher
// the channel binding flips.
func channelUpdaterAsMainBuildsIt(t *testing.T, srv *httptest.Server, keyring []update.ManifestKey) (update.Updater, *update.GitHubManifestFetcher) {
	t.Helper()
	fetcher := update.NewGitHubManifestFetcher(nil)
	fetcher.BaseURL = srv.URL + "/stable"
	fetcher.NightlyBaseURL = srv.URL + "/nightly"
	return update.NewUpdater(update.UpdaterConfig{
		Platform:       update.NewPlatform(),
		Fetcher:        fetcher,
		Keyring:        keyring,
		CurrentVersion: "0.0.1",
		InstallPath:    filepath.Join(t.TempDir(), "nocx"),
		StateDir:       t.TempDir(),
		Logger:         log.NewSlogAdapter(logtest.Slog(t)),
	}), fetcher
}

// The criterion the bead names: a STORED setting that does not select the
// corresponding channel disproves the feature. Here the store is represented
// by the binding the renderer calls with the setting's value, and the proof
// is which channel root the next check actually fetched.
func TestSetUpdateChannelSelectsTheManifestTheNextCheckFetches(t *testing.T) {
	srv, keyring := signedChannelServer(t, "1.1.1", "2.2.2-nightly")
	updater, fetcher := channelUpdaterAsMainBuildsIt(t, srv, keyring)
	w := &WailsApp{updater: updater, updateFetch: fetcher, logger: logtest.Slog(t)}

	// Default: stable, before anybody opts in.
	info, err := w.CheckForUpdate()
	if err != nil {
		t.Fatalf("stable check: %v", err)
	}
	if info == nil || info.Version != "1.1.1" {
		t.Fatalf("default channel fetch = %+v, want the stable 1.1.1", info)
	}

	err = w.SetUpdateChannel("nightly")
	if err != nil {
		t.Fatalf("select nightly: %v", err)
	}
	info, err = w.CheckForUpdate()
	if err != nil {
		t.Fatalf("nightly check: %v", err)
	}
	if info == nil || info.Version != "2.2.2-nightly" {
		t.Fatalf("nightly channel fetch = %+v, want 2.2.2-nightly — the stored setting did not select the channel", info)
	}

	// Back to stable, by the same road the renderer takes.
	err = w.SetUpdateChannel("stable")
	if err != nil {
		t.Fatalf("select stable: %v", err)
	}
	info, err = w.CheckForUpdate()
	if err != nil {
		t.Fatalf("second stable check: %v", err)
	}
	if info == nil || info.Version != "1.1.1" {
		t.Fatalf("stable channel fetch = %+v, want 1.1.1", info)
	}
}

// An unknown channel is refused and changes nothing: the next check keeps
// the channel it had, rather than guessing what "beta" might mean.
func TestSetUpdateChannelRefusesAnUnknownChannel(t *testing.T) {
	srv, keyring := signedChannelServer(t, "1.1.1", "2.2.2-nightly")
	updater, fetcher := channelUpdaterAsMainBuildsIt(t, srv, keyring)
	w := &WailsApp{updater: updater, updateFetch: fetcher, logger: logtest.Slog(t)}

	if err := w.SetUpdateChannel("beta"); err == nil {
		t.Fatal("an unknown channel must be refused, not silently mapped")
	}
	info, err := w.CheckForUpdate()
	if err != nil {
		t.Fatalf("check after a refused channel: %v", err)
	}
	if info == nil || info.Version != "1.1.1" {
		t.Fatalf("fetch after a refused channel = %+v, want the unchanged stable 1.1.1", info)
	}
}

// The settings declaration and the window binding are two surfaces over one
// vocabulary (ADR-0097): every value the Select offers must be a channel the
// binding accepts, or a person could pick a setting the updater refuses.
func TestUpdateChannelSettingValuesAreChannelsTheWindowAccepts(t *testing.T) {
	for _, o := range settings.UpdateChannel.Options() {
		if _, err := update.ParseChannel(o.Value); err != nil {
			t.Errorf("update.channel offers %q, but the window refuses it: %v", o.Value, err)
		}
	}
	// The default is one of the options (asserted in internal/settings),
	// so the loop above already covers it.
}

// ---------------------------------------------------------------------------
// The held update's window surface (ADR-0101)
// ---------------------------------------------------------------------------

// stubUpdater stands in for [update.Updater] where the binding's own
// behaviour is the subject: the state it is handed is the fact the window
// surface maps onto words and buttons. The updater's real semantics are
// tested in internal/update against real journals.
type stubUpdater struct {
	state update.UpdateState
	err   error
}

func (s *stubUpdater) Check(context.Context) (*update.UpdateInfo, error) { return nil, nil }
func (s *stubUpdater) Apply(context.Context, *update.UpdateInfo) error   { return nil }
func (s *stubUpdater) Reconcile(context.Context) error                   { return s.err }
func (s *stubUpdater) HoldForCoordinator(context.Context, string) error {
	if s.err != nil {
		return s.err
	}
	s.state.HeldByOlderCoordinator = true
	return nil
}
func (s *stubUpdater) ReportHealthy(context.Context) error      { return nil }
func (s *stubUpdater) State(context.Context) update.UpdateState { return s.state }

type offerBindingUpdater struct {
	stubUpdater
	offer   *update.UpdateInfo
	applied []*update.UpdateInfo
}

func (s *offerBindingUpdater) Check(context.Context) (*update.UpdateInfo, error) {
	return s.offer, nil
}

func (s *offerBindingUpdater) Apply(_ context.Context, info *update.UpdateInfo) error {
	s.applied = append(s.applied, info)
	return nil
}

func TestApplyUpdateRejectsAReplacedVerifiedOfferOfTheSameVersion(t *testing.T) {
	u := &offerBindingUpdater{offer: &update.UpdateInfo{Version: "0.8.1", OfferID: "first"}}
	w := &WailsApp{updater: u}
	first, err := w.CheckForUpdate()
	if err != nil {
		t.Fatal(err)
	}
	u.offer = &update.UpdateInfo{Version: first.Version, OfferID: "second"}
	second, err := w.CheckForUpdate()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.ApplyUpdate(first.OfferID); err == nil || len(u.applied) != 0 {
		t.Fatalf("stale offer reached updater: applied=%v err=%v", u.applied, err)
	}
	if err := w.ApplyUpdate(second.OfferID); err != nil {
		t.Fatal(err)
	}
	if len(u.applied) != 1 || u.applied[0] != second {
		t.Fatalf("applied=%v, want only %v", u.applied, second)
	}
}

// windowTestBackend answers the discovery socket with a fixed address and
// token; the WS server it stands for is not this test's subject.
type windowTestBackend struct{}

func (windowTestBackend) WSAddress() string { return "127.0.0.1:1" }
func (windowTestBackend) WSToken() string   { return "test-token" }

// startWindowTestCoordinator serves the discovery socket for the isolated
// profile this test owns, answering as the named build.
func startWindowTestCoordinator(t *testing.T, versionText, commit string, dropper coordinator.Dropper) string {
	t.Helper()
	root, err := os.MkdirTemp("", "nx")
	if err != nil {
		t.Fatalf("create short coordinator profile root: %v", err)
	}
	t.Cleanup(func() {
		if cleanupErr := os.RemoveAll(root); cleanupErr != nil {
			t.Errorf("remove coordinator profile root: %v", cleanupErr)
		}
	})
	t.Setenv(storage.TestAppDirEnv, root)
	paths, err := storage.NewAppPaths()
	if err != nil {
		t.Fatalf("NewAppPaths: %v", err)
	}
	dir := coordinator.RuntimeDir(paths)
	s, err := coordinator.NewServer(coordinator.Config{
		Dir:     dir,
		Build:   coordinator.Build{Version: versionText, Commit: commit},
		Backend: windowTestBackend{},
		Dropper: dropper,
		Peers:   coordinator.SystemPeerCredentials{},
		Owner:   coordinator.SystemPathOwner{},
		SelfUID: coordinator.SelfUID(),
		Logger:  logtest.Slog(t),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return dir
}

// TestGetUpdateStateReportsTheHeldUpdate: the binding is the strip's one
// source of truth, and the held state is the one it must never blur —
// an update is waiting, and a full restart finishes it (ADR-0101).
func TestGetUpdateStateReportsTheHeldUpdate(t *testing.T) {
	held := update.UpdateState{Pending: true, Version: "0.2.0", HeldByOlderCoordinator: true}
	w := &WailsApp{updater: &stubUpdater{state: held}, logger: logtest.Slog(t)}

	got := w.GetUpdateState()
	if !got.Pending || !got.HeldByOlderCoordinator || got.Version != "0.2.0" {
		t.Fatalf("GetUpdateState = %+v, want the held 0.2.0 update", got)
	}

	quiet := &WailsApp{updater: &stubUpdater{}, logger: logtest.Slog(t)}
	if state := quiet.GetUpdateState(); state.Pending || state.HeldByOlderCoordinator {
		t.Fatalf("GetUpdateState with nothing in flight = %+v, want silence", state)
	}
}

// TestFinishPendingUpdateStopsTheKeptCoordinatorAndQuits is the action the
// copy names: on a held update it stops exactly the kept coordinator and
// then quits, through the one seam every quit goes through.
func TestFinishPendingUpdateStopsTheKeptCoordinatorAndQuits(t *testing.T) {
	held := update.UpdateState{Pending: true, Version: "0.2.0", HeldByOlderCoordinator: true}
	var order []string
	quit := &quitSeam{logger: logtest.Slog(t)}
	quit.quit = func() { order = append(order, "quit") }
	w := &WailsApp{
		updater: &stubUpdater{state: held},
		logger:  logtest.Slog(t),
		quit:    quit,
		finishStopKeptCoordinatorFn: func(context.Context) (bool, error) {
			order = append(order, "stop")
			return true, nil
		},
	}

	if err := w.FinishPendingUpdate(); err != nil {
		t.Fatalf("FinishPendingUpdate: %v", err)
	}
	if len(order) != 2 || order[0] != "stop" || order[1] != "quit" {
		t.Fatalf("the action must stop the coordinator and then quit, in that order; recorded %v", order)
	}
}

// TestFinishPendingUpdateRefusesWhenNothingIsHeld is the never-force half:
// an ordinary pending restart, or nothing at all, answers an error, stops
// nothing and quits nothing.
func TestFinishPendingUpdateRefusesWhenNothingIsHeld(t *testing.T) {
	pendingOnly := update.UpdateState{Pending: true, Version: "0.2.0"}
	quit := &quitSeam{logger: logtest.Slog(t)}
	var acts int
	quit.quit = func() { acts++ }
	w := &WailsApp{
		logger: logtest.Slog(t),
		quit:   quit,
		finishStopKeptCoordinatorFn: func(context.Context) (bool, error) {
			acts++
			return true, nil
		},
	}

	for name, state := range map[string]update.UpdateState{
		"nothing in flight":                      {},
		"a pending restart no coordinator holds": pendingOnly,
	} {
		w.updater = &stubUpdater{state: state}
		if err := w.FinishPendingUpdate(); err == nil {
			t.Errorf("%s: FinishPendingUpdate succeeded although nothing is held", name)
		}
	}
	if acts != 0 {
		t.Fatalf("a refused finish acted %d times", acts)
	}
}

// TestStopKeptCoordinatorSparesOneThatAlreadyTurnedOver: the stop decision
// reads the sighting, and a coordinator already answering THIS build's
// version is the turnover the update was waiting for — stopping it would
// end fresh sessions for nothing, and the next ordinary start certifies.
func TestStopKeptCoordinatorSparesOneThatAlreadyTurnedOver(t *testing.T) {
	dir := startWindowTestCoordinator(t, version.Version, version.Commit, nil)
	w := &WailsApp{logger: logtest.Slog(t)}

	stopped, err := w.stopKeptCoordinator(context.Background())
	if err != nil {
		t.Fatalf("stopKeptCoordinator: %v", err)
	}
	if stopped {
		t.Error("a coordinator already answering this build's version was stopped")
	}
	client, err := coordinator.NewClient(coordinator.ClientConfig{
		Socket: coordinator.SocketPathIn(dir),
		Self: coordinator.ClientIdentity{
			Version:  version.Version,
			Commit:   version.Commit,
			Protocol: coordinator.ProtocolVersion,
		},
		Dialer: coordinator.SystemDialer{},
		Logger: logtest.Slog(t),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := client.Hello(context.Background()); err != nil {
		t.Errorf("the turned-over coordinator stopped serving: %v", err)
	}
}

// TestStopKeptCoordinatorWithNoCoordinatorRunning is turnover one step
// further on: nothing to stop, nothing to report — the next start raises
// the new build's coordinator and certifies on its own.
func TestStopKeptCoordinatorWithNoCoordinatorRunning(t *testing.T) {
	storagetest.Isolate(t)
	w := &WailsApp{logger: logtest.Slog(t)}

	stopped, err := w.stopKeptCoordinator(context.Background())
	if err != nil {
		t.Fatalf("stopKeptCoordinator: %v", err)
	}
	if stopped {
		t.Error("nothing was running, yet a stop was reported")
	}
}

// A native drop reaches the daemon with the paths the platform reported and
// the attributes of the element they landed on (nocx-4qlbd). The paths are the
// one thing this window may name and the renderer may not: they travel over
// the discovery socket, never through the page.
func TestADroppedFileReachesTheDaemonWithItsTarget(t *testing.T) {
	done := make(chan struct{})
	var gotPaths []string
	var gotAttrs map[string]string
	w := &WailsApp{
		logger: logtest.Slog(t),
		drop: dropFunc(func(_ context.Context, paths []string, attrs map[string]string) error {
			gotPaths, gotAttrs = paths, attrs
			close(done)
			return nil
		}),
	}

	w.droppedFiles(
		[]string{"/Users/somebody/Desktop/report.pdf"},
		map[string]string{"data-session-id": "0123456789abcdef0123456789abcdef", "data-file-drop-target": "terminal"},
		func(bool) { t.Error("a successful drop reported a refusal") },
	)

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the drop never reached the daemon seam")
	}
	if len(gotPaths) != 1 || gotPaths[0] != "/Users/somebody/Desktop/report.pdf" {
		t.Fatalf("the daemon was handed %v", gotPaths)
	}
	if gotAttrs["data-file-drop-target"] != "terminal" {
		t.Fatalf("the daemon was handed attrs %v", gotAttrs)
	}
}

// A drop the daemon does not take is reported by COUNT. The names are paths on
// this machine, and the window log is a file on disk that ends up attached to
// issues: a filename there is a directory tree in somebody's home.
func TestAFailedDropIsReportedByCountAndNeverByPath(t *testing.T) {
	logger := logtest.Slog(t)
	w := &WailsApp{
		logger: logger,
		drop: dropFunc(func(context.Context, []string, map[string]string) error {
			return errors.New("no renderer is attached to receive the dropped files")
		}),
	}

	reported := make(chan bool, 1)
	w.droppedFiles([]string{"/Users/somebody/secret-project/customers.csv"}, map[string]string{"data-session-id": "0123456789abcdef0123456789abcdef"}, func(partial bool) { reported <- partial })
	select {
	case partial := <-reported:
		if partial {
			t.Error("a refused drop was reported as partial")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the window was not told about the refusal")
	}

	if !logtest.WaitForSlog(logger, 10*time.Second, func(r logtest.Record) bool {
		return r.Message == "dropped files were not offered for upload"
	}) {
		t.Fatalf("a failed drop was not reported")
	}
	text := logtest.TextSlog(logger)
	if !strings.Contains(text, "count=1") {
		t.Fatalf("the report does not carry the count:\n%s", text)
	}
	if strings.Contains(text, "customers.csv") || strings.Contains(text, "/Users/somebody") {
		t.Fatalf("the report carries the path:\n%s", text)
	}
}

func TestDesktopBuildHasNativeFileDrop(t *testing.T) {
	if os.Getenv("NOCX_REQUIRE_NATIVE_DROP") != "1" {
		t.Skip("the desktop CI build supplies the pinned Wails patch")
	}
	if !nativeFileDropSupported() {
		t.Fatal("the desktop build lacks the native file drop bridge")
	}
}
