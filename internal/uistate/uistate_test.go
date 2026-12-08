package uistate

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/storage"
)

// ── Fingerprint ────────────────────────────────────────────────────────

func TestFingerprintIsOrderIndependent(t *testing.T) {
	// The platform's enumeration order is not guaranteed stable across
	// launches. If it leaked into the fingerprint, every restart would report
	// "the displays changed" and no position would ever be restored.
	a := []Display{
		{Width: 1920, Height: 1080},
		{Width: 2560, Height: 1440, Primary: true},
	}
	b := []Display{
		{Width: 2560, Height: 1440, Primary: true},
		{Width: 1920, Height: 1080},
	}
	if Fingerprint(a) != Fingerprint(b) {
		t.Fatalf("order changed the fingerprint: %q vs %q", Fingerprint(a), Fingerprint(b))
	}
}

func TestFingerprintDistinguishesDisplaySets(t *testing.T) {
	two := []Display{{Width: 2560, Height: 1440, Primary: true}, {Width: 1920, Height: 1080}}
	one := []Display{{Width: 2560, Height: 1440, Primary: true}}
	if Fingerprint(two) == Fingerprint(one) {
		t.Fatal("unplugging a monitor must change the fingerprint")
	}
	// A resized (or rescaled) display is a different arrangement too.
	resized := []Display{{Width: 2560, Height: 1440, Primary: true}, {Width: 1280, Height: 720}}
	if Fingerprint(two) == Fingerprint(resized) {
		t.Fatal("a different display size must change the fingerprint")
	}
}

func TestFingerprintOfNoDisplaysIsUnknown(t *testing.T) {
	if got := Fingerprint(nil); got != "" {
		t.Fatalf("Fingerprint(nil) = %q, want the empty 'unknown' marker", got)
	}
}

func TestFingerprintIsReadable(t *testing.T) {
	// The string lands in a file a human may open; it says so in the doc
	// comment, so it is asserted rather than left as an intention.
	got := Fingerprint([]Display{{Width: 2560, Height: 1440, Primary: true}, {Width: 1920, Height: 1080}})
	want := "2:1920x1080,2560x1440p"
	if got != want {
		t.Fatalf("Fingerprint = %q, want %q", got, want)
	}
}

// ── Restore ────────────────────────────────────────────────────────────

func TestRestoreOnTheSameDisplaysKeepsSizeAndPosition(t *testing.T) {
	displays := []Display{{Width: 2560, Height: 1440, Primary: true}}
	saved := Window{Width: 1440, Height: 900, X: 120, Y: 64, Displays: Fingerprint(displays)}

	got := Restore(saved, displays)

	if !got.UsePosition {
		t.Fatal("same displays: the position must be restored")
	}
	if got.X != 120 || got.Y != 64 {
		t.Fatalf("position = (%d,%d), want (120,64)", got.X, got.Y)
	}
	if got.Width != 1440 || got.Height != 900 {
		t.Fatalf("size = %dx%d, want 1440x900", got.Width, got.Height)
	}
}

func TestRestoreOnAMissingDisplayDropsThePosition(t *testing.T) {
	// The bug this is the whole point of: geometry saved with a second
	// monitor attached, reopened without it. A window at x=3000 on a single
	// 1920px display is one the user cannot see and cannot drag.
	twoDisplays := []Display{
		{Width: 1920, Height: 1080, Primary: true},
		{Width: 1920, Height: 1080},
	}
	saved := Window{Width: 1400, Height: 900, X: 3000, Y: 40, Displays: Fingerprint(twoDisplays)}

	got := Restore(saved, []Display{{Width: 1920, Height: 1080, Primary: true}})

	if got.UsePosition {
		t.Fatal("the display set changed: the saved position must NOT be applied")
	}
	if got.Width != 1400 || got.Height != 900 {
		t.Fatalf("size = %dx%d; only the position is dropped, not the size", got.Width, got.Height)
	}
}

func TestRestoreWithoutDisplayInformationDropsThePosition(t *testing.T) {
	// When the platform cannot tell us what is attached, we open somewhere
	// visible rather than guessing.
	saved := Window{Width: 1400, Height: 900, X: 3000, Y: 40, Displays: "2:1920x1080,1920x1080p"}
	if Restore(saved, nil).UsePosition {
		t.Fatal("no display information: the saved position must not be applied")
	}
}

func TestRestoreOfANeverSavedWindowIsTheVisibleDefault(t *testing.T) {
	got := Restore(Window{}, []Display{{Width: 2560, Height: 1440, Primary: true}})

	if got.UsePosition {
		t.Fatal("nothing was ever saved: there is no position to apply")
	}
	if got.Width != DefaultWindowWidth || got.Height != DefaultWindowHeight {
		t.Fatalf("size = %dx%d, want the declared default %dx%d",
			got.Width, got.Height, DefaultWindowWidth, DefaultWindowHeight)
	}
}

func TestRestoreClampsASizeLargerThanTheDisplay(t *testing.T) {
	// Saved on a 4K display, reopened on a laptop. The fingerprint differs, so
	// the position goes; the size has to be clamped or the window opens with
	// its controls off the bottom of the screen.
	big := []Display{{Width: 3840, Height: 2160, Primary: true}}
	saved := Window{Width: 3200, Height: 2000, X: 10, Y: 10, Displays: Fingerprint(big)}

	got := Restore(saved, []Display{{Width: 1440, Height: 900, Primary: true}})

	if got.Width > 1440 || got.Height > 900 {
		t.Fatalf("size = %dx%d, want it clamped to the 1440x900 display", got.Width, got.Height)
	}
}

func TestRestoreClampsOnAMatchingFingerprintToo(t *testing.T) {
	// The clamp is not part of the mismatch path: a hand-edited document on an
	// unchanged machine must not produce an unusable window either.
	displays := []Display{{Width: 1440, Height: 900, Primary: true}}
	saved := Window{Width: 99999, Height: 99999, X: 0, Y: 0, Displays: Fingerprint(displays)}

	got := Restore(saved, displays)

	if got.Width != 1440 || got.Height != 900 {
		t.Fatalf("size = %dx%d, want it clamped to the display even when the displays match", got.Width, got.Height)
	}
}

func TestRestoreEnforcesTheMinimumSize(t *testing.T) {
	displays := []Display{{Width: 2560, Height: 1440, Primary: true}}
	saved := Window{Width: 10, Height: 10, Displays: Fingerprint(displays)}

	got := Restore(saved, displays)

	if got.Width != MinWindowWidth || got.Height != MinWindowHeight {
		t.Fatalf("size = %dx%d, want the declared minimum %dx%d",
			got.Width, got.Height, MinWindowWidth, MinWindowHeight)
	}
}

func TestRestoreCarriesMaximisedAndFullScreenAsStates(t *testing.T) {
	displays := []Display{{Width: 2560, Height: 1440, Primary: true}}
	saved := Window{
		Width: 1200, Height: 800, X: 10, Y: 10,
		Maximised: true, Displays: Fingerprint(displays),
	}

	got := Restore(saved, displays)

	if !got.Maximise {
		t.Fatal("a maximised window must be restored maximised")
	}
	if got.Width != 1200 || got.Height != 800 {
		t.Fatalf("size = %dx%d; the NORMAL geometry is what unmaximising must land on", got.Width, got.Height)
	}

	full := Restore(Window{FullScreen: true, Displays: Fingerprint(displays)}, displays)
	if !full.FullScreen {
		t.Fatal("a full-screen window must be restored full-screen")
	}
}

// ── Observe ────────────────────────────────────────────────────────────

func TestObserveKeepsNormalGeometryWhileMaximised(t *testing.T) {
	// The platform reports the MAXIMISED size as the window size. Recording it
	// would give a window that looks maximised and unmaximises to the wrong
	// place, which is the "states, not pixels" rule in ADR-0048 §6.4.
	prev := Window{Width: 1200, Height: 800, X: 40, Y: 40, Displays: "1:2560x1440p"}
	live := Window{Width: 2560, Height: 1400, X: 0, Y: 0, Maximised: true, Displays: "1:2560x1440p"}

	got := Observe(prev, live)

	if got.Width != 1200 || got.Height != 800 || got.X != 40 || got.Y != 40 {
		t.Fatalf("got %+v, want the normal geometry carried forward", got)
	}
	if !got.Maximised {
		t.Fatal("the maximised flag must be recorded")
	}
}

func TestObserveRecordsANormalWindowVerbatim(t *testing.T) {
	prev := Window{Width: 1200, Height: 800}
	live := Window{Width: 1400, Height: 900, X: 12, Y: 24, Displays: "1:2560x1440p"}
	if got := Observe(prev, live); got != live {
		t.Fatalf("got %+v, want %+v", got, live)
	}
}

func TestObserveAcceptsAWindowThatStartedMaximised(t *testing.T) {
	// Nothing normal was ever recorded, so there is nothing to carry forward
	// and the maximised size is better than zeros.
	live := Window{Width: 2560, Height: 1400, Maximised: true}
	if got := Observe(Window{}, live); got.Width != 2560 {
		t.Fatalf("got %+v, want the live size when no normal geometry exists", got)
	}
}

// ── ClampSidebarWidth ──────────────────────────────────────────────────

func TestClampSidebarWidth(t *testing.T) {
	cases := map[string]struct{ in, want int }{
		"inside the bounds": {320, 320},
		"below the minimum": {100, MinSidebarWidth},
		"above the maximum": {900, MaxSidebarWidth},
		"absent":            {0, DefaultSidebarWidth},
		"negative":          {-5, DefaultSidebarWidth},
	}
	for name, tc := range cases {
		if got := ClampSidebarWidth(tc.in); got != tc.want {
			t.Errorf("%s: ClampSidebarWidth(%d) = %d, want %d", name, tc.in, got, tc.want)
		}
	}
}

// ── Store: reading ─────────────────────────────────────────────────────

func TestNewOnAnAbsentDocumentYieldsWorkingDefaults(t *testing.T) {
	// Absence is an ordinary state, never an error path a user sees.
	s := New(storage.NewDocumentStore(t.TempDir()), quietLogger())
	defer func() { _ = s.Close() }()

	if got := s.Window(); got != (Window{}) {
		t.Fatalf("Window() = %+v, want the zero window", got)
	}
	if got := s.Layout().Sidebar.Width; got != DefaultSidebarWidth {
		t.Fatalf("sidebar width = %d, want the default %d", got, DefaultSidebarWidth)
	}
	// And the default is a value that WORKS: Restore turns it into a window.
	p := Restore(s.Window(), []Display{{Width: 1440, Height: 900, Primary: true}})
	if p.Width < MinWindowWidth || p.Height < MinWindowHeight {
		t.Fatalf("defaults do not produce a usable window: %+v", p)
	}
}

func TestNewOnAnUnparseableDocumentYieldsDefaults(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, DocumentName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(storage.NewDocumentStore(dir), quietLogger())
	defer func() { _ = s.Close() }()

	if got := s.Layout().Sidebar.Width; got != DefaultSidebarWidth {
		t.Fatalf("sidebar width = %d, want the default after a bad document", got)
	}
}

func TestNewOnAnUnreadableDocumentYieldsDefaults(t *testing.T) {
	// The failure path for every external call this code makes: the read
	// fails, and the app still starts.
	s := New(&failingDocStore{readErr: errors.New("permission denied")}, quietLogger())
	defer func() { _ = s.Close() }()

	if got := s.Layout().Sidebar.Width; got != DefaultSidebarWidth {
		t.Fatalf("sidebar width = %d, want the default after an unreadable document", got)
	}
}

func TestNewOnADocumentFromANewerBuildLeavesItAlone(t *testing.T) {
	dir := t.TempDir()
	raw := []byte(`{"schemaVersion":99,"sidebar":{"width":300}}`)
	path := filepath.Join(dir, DocumentName)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	s := New(storage.NewDocumentStore(dir), quietLogger())
	defer func() { _ = s.Close() }()

	if got := s.Layout().Sidebar.Width; got != DefaultSidebarWidth {
		t.Fatalf("sidebar width = %d, want the default: a version we cannot read is not used", got)
	}
	// And nothing was truncated: the build that understands it still can.
	after, err := os.ReadFile(path) //nolint:gosec // path is the test's own temp dir
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(raw) {
		t.Fatalf("document was rewritten: %s", after)
	}
}

func TestNewRepairsOneBadFieldWithoutDiscardingTheRest(t *testing.T) {
	// A single unknown or absurd field must not cost the user their geometry.
	dir := t.TempDir()
	body := `{"schemaVersion":1,"window":{"width":1400,"height":900,"x":10,"y":20,` +
		`"displays":"1:1440x900p"},"sidebar":{"width":99999},"activeTab":"pane-7"}`
	if err := os.WriteFile(filepath.Join(dir, DocumentName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	s := New(storage.NewDocumentStore(dir), quietLogger())
	defer func() { _ = s.Close() }()

	if got := s.Layout().Sidebar.Width; got != MaxSidebarWidth {
		t.Fatalf("sidebar width = %d, want it clamped to %d", got, MaxSidebarWidth)
	}
	if w := s.Window(); w.Width != 1400 || w.X != 10 {
		t.Fatalf("window = %+v, want the geometry kept even though a sibling field was repaired", w)
	}
	if s.Layout().ActiveTab != "pane-7" {
		t.Fatalf("layout = %+v, want the good fields kept", s.Layout())
	}
}

// ── Store: writing, and the debounce ───────────────────────────────────

func TestAChangeIsNotWrittenUntilChangesStop(t *testing.T) {
	rec := &recordingDocStore{}
	clock := &fakeTimer{}
	s := newStore(rec, quietLogger(), DefaultDebounce, clock.after)

	s.SetWindow(Window{Width: 1000, Height: 700})
	if rec.writes() != 0 {
		t.Fatalf("wrote %d times before the debounce elapsed; a drag must not hammer the disk", rec.writes())
	}

	clock.fire()
	if rec.writes() != 1 {
		t.Fatalf("wrote %d times after the debounce elapsed, want exactly 1", rec.writes())
	}
}

func TestADragOfManyEventsCostsOneWrite(t *testing.T) {
	rec := &recordingDocStore{}
	clock := &fakeTimer{}
	s := newStore(rec, quietLogger(), DefaultDebounce, clock.after)

	for w := 800; w < 900; w++ {
		s.SetWindow(Window{Width: w, Height: 700})
	}
	if got := clock.resets(); got != 99 {
		t.Fatalf("the coalescing window was restarted %d times, want one per change after the first", got)
	}
	if rec.writes() != 0 {
		t.Fatalf("wrote %d times mid-drag", rec.writes())
	}

	clock.fire()

	if rec.writes() != 1 {
		t.Fatalf("100 changes cost %d writes, want 1", rec.writes())
	}
	if got := rec.last().Window.Width; got != 899 {
		t.Fatalf("wrote width %d, want the last value of the drag (899)", got)
	}
}

func TestAnUnchangedSampleWritesNothing(t *testing.T) {
	rec := &recordingDocStore{}
	clock := &fakeTimer{}
	s := newStore(rec, quietLogger(), DefaultDebounce, clock.after)

	s.SetWindow(Window{Width: 1000, Height: 700})
	clock.fire()
	before := rec.writes()

	s.SetWindow(Window{Width: 1000, Height: 700})
	clock.fire()

	if rec.writes() != before {
		t.Fatalf("a still window produced a write: %d then %d", before, rec.writes())
	}
}

func TestCloseFlushesTheLastChange(t *testing.T) {
	// A clean quit inside the debounce window must lose nothing.
	rec := &recordingDocStore{}
	clock := &fakeTimer{}
	s := newStore(rec, quietLogger(), DefaultDebounce, clock.after)

	s.SetWindow(Window{Width: 1234, Height: 777})
	if rec.writes() != 0 {
		t.Fatal("wrote before the debounce elapsed")
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if rec.writes() != 1 {
		t.Fatalf("Close wrote %d times, want 1", rec.writes())
	}
	if got := rec.last().Window.Width; got != 1234 {
		t.Fatalf("Close wrote width %d, want 1234", got)
	}
}

func TestCloseIsIdempotentAndSilencesTheTimer(t *testing.T) {
	rec := &recordingDocStore{}
	clock := &fakeTimer{}
	s := newStore(rec, quietLogger(), DefaultDebounce, clock.after)

	s.SetWindow(Window{Width: 900, Height: 600})
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// A timer already in flight when shutdown began must not write behind it.
	clock.fire()
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if rec.writes() != 1 {
		t.Fatalf("wrote %d times across shutdown, want 1", rec.writes())
	}
}

func TestAFailedWriteIsSurvivedAndRetriedOnTheNextChange(t *testing.T) {
	// Every external call has a test where it fails. Here the value stays
	// applied in the running app; the next change tries again.
	fail := &failingDocStore{writeErr: errors.New("disk full")}
	clock := &fakeTimer{}
	s := newStore(fail, quietLogger(), DefaultDebounce, clock.after)

	s.SetWindow(Window{Width: 1000, Height: 700})
	clock.fire()
	if fail.writeCalls != 1 {
		t.Fatalf("write attempts = %d, want 1", fail.writeCalls)
	}
	if got := s.Window().Width; got != 1000 {
		t.Fatalf("a failed write reverted the in-memory value to %d", got)
	}

	fail.writeErr = nil
	s.SetWindow(Window{Width: 1100, Height: 700})
	clock.fire()
	if fail.writeCalls != 2 {
		t.Fatalf("write attempts = %d, want the next change to retry", fail.writeCalls)
	}
}

// ── The round trip a user actually performs ────────────────────────────

func TestGeometrySurvivesARestartOnTheSameDisplays(t *testing.T) {
	// Resize, move, quit, relaunch — through the real DocumentStore and a
	// real file, because "it round-trips" is the claim being made.
	dir := t.TempDir()
	displays := []Display{{Width: 2560, Height: 1440, Primary: true}}
	probe := &fakeProbe{
		window:   Window{Width: 1440, Height: 900, X: 120, Y: 64},
		displays: displays,
	}

	first := New(storage.NewDocumentStore(dir), quietLogger())
	sampleInto(first, probe)
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	second := New(storage.NewDocumentStore(dir), quietLogger())
	defer func() { _ = second.Close() }()

	got := Restore(second.Window(), displays)
	if got.Width != 1440 || got.Height != 900 || got.X != 120 || got.Y != 64 || !got.UsePosition {
		t.Fatalf("after a restart the window is %+v, want the geometry it was left at", got)
	}
}

func TestGeometryFromAVanishedDisplayFallsBackToAVisibleWindow(t *testing.T) {
	// The same round trip, with the second monitor unplugged in between.
	dir := t.TempDir()
	twoDisplays := []Display{
		{Width: 1920, Height: 1080, Primary: true},
		{Width: 1920, Height: 1080},
	}
	probe := &fakeProbe{
		window:   Window{Width: 1400, Height: 900, X: 2400, Y: 30},
		displays: twoDisplays,
	}

	first := New(storage.NewDocumentStore(dir), quietLogger())
	sampleInto(first, probe)
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	second := New(storage.NewDocumentStore(dir), quietLogger())
	defer func() { _ = second.Close() }()

	got := Restore(second.Window(), []Display{{Width: 1920, Height: 1080, Primary: true}})
	if got.UsePosition {
		t.Fatalf("restored the off-screen position %+v", got)
	}
	if got.Width > 1920 || got.Height > 1080 {
		t.Fatalf("size %dx%d does not fit the remaining display", got.Width, got.Height)
	}
}

func TestSetLayoutClampsTheWidthComingOffTheWire(t *testing.T) {
	rec := &recordingDocStore{}
	clock := &fakeTimer{}
	s := newStore(rec, quietLogger(), DefaultDebounce, clock.after)

	s.SetLayout(Layout{Sidebar: Sidebar{Width: 999999}})
	clock.fire()

	if got := s.Layout().Sidebar.Width; got != MaxSidebarWidth {
		t.Fatalf("sidebar width = %d, want it clamped to %d", got, MaxSidebarWidth)
	}
	if got := rec.last().Sidebar.Width; got != MaxSidebarWidth {
		t.Fatalf("wrote sidebar width %d, want %d", got, MaxSidebarWidth)
	}
}

func TestTheDocumentIsWrittenAsWholePixels(t *testing.T) {
	// The whole of nocx-mqie.3's second symptom: 206.3828125 px on a Settings
	// page came from storing a getBoundingClientRect() result verbatim.
	rec := &recordingDocStore{}
	clock := &fakeTimer{}
	s := newStore(rec, quietLogger(), DefaultDebounce, clock.after)

	s.SetLayout(Layout{Sidebar: Sidebar{Width: 206}})
	clock.fire()

	raw, err := json.Marshal(rec.last())
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Sidebar struct {
			Width json.Number `json:"width"`
		} `json:"sidebar"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatal(err)
	}
	if _, err := probe.Sidebar.Width.Int64(); err != nil {
		t.Fatalf("sidebar width %q is not a whole number", probe.Sidebar.Width)
	}
}

// ── Fakes ──────────────────────────────────────────────────────────────

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
}

// fakeTimer drives the debounce from the test rather than from the clock.
type fakeTimer struct {
	mu       sync.Mutex
	fn       func()
	resetted int
}

func (f *fakeTimer) after(_ time.Duration, fn func()) timerHandle {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fn = fn
	return f
}

func (f *fakeTimer) Stop() bool { return true }

func (f *fakeTimer) Reset(time.Duration) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resetted++
	return true
}

func (f *fakeTimer) resets() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resetted
}

// fire runs the pending callback, standing in for the debounce elapsing.
func (f *fakeTimer) fire() {
	f.mu.Lock()
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
}

type recordingDocStore struct {
	mu   sync.Mutex
	docs []Document
}

func (r *recordingDocStore) Read(string, any) (bool, error) { return false, nil }
func (r *recordingDocStore) Delete(string) error            { return nil }

func (r *recordingDocStore) Write(_ string, doc any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := doc.(Document)
	if !ok {
		return errors.New("unexpected document type")
	}
	r.docs = append(r.docs, d)
	return nil
}

func (r *recordingDocStore) writes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.docs)
}

func (r *recordingDocStore) last() Document {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.docs) == 0 {
		return Document{}
	}
	return r.docs[len(r.docs)-1]
}

type failingDocStore struct {
	readErr    error
	writeErr   error
	writeCalls int
}

func (f *failingDocStore) Read(string, any) (bool, error) { return false, f.readErr }
func (f *failingDocStore) Delete(string) error            { return nil }
func (f *failingDocStore) Write(string, any) error {
	f.writeCalls++
	return f.writeErr
}

type fakeProbe struct {
	window      Window
	displays    []Display
	unavailable bool
}

func (p *fakeProbe) Geometry() (Window, []Display, bool) {
	if p.unavailable {
		return Window{}, nil, false
	}
	return p.window, p.displays, true
}

// ── Applying a placement ──────────────────────────────────────────────
//
// The watch loop that used to live here is gone: the store and the window
// are in different processes now (ADR-0098), so that loop could never run
// against this store again. What stays tested in this package is the
// placement policy — the half the shell performs through Apply.

func TestApplyUsesThePositionWhenTheDisplaysMatch(t *testing.T) {
	displays := []Display{{Width: 2560, Height: 1440, Primary: true}}
	saved := Window{Width: 1440, Height: 900, X: 120, Y: 64, Displays: Fingerprint(displays)}

	placer := &fakePlacer{}
	Apply(placer, Restore(saved, displays))

	if got := placer.size(); got != [2]int{1440, 900} {
		t.Fatalf("placed at %v, want the saved 1440x900", got)
	}
	if got := placer.position(); got != [2]int{120, 64} {
		t.Fatalf("positioned at %v, want the saved (120,64)", got)
	}
	if placer.centred {
		t.Fatal("the displays match the saved fingerprint, so the position must be used, not centred")
	}
}

func TestApplyCentresWhenThePositionCannotBeTrusted(t *testing.T) {
	other := []Display{{Width: 1920, Height: 1080, Primary: true}}
	saved := Window{
		Width: 1440, Height: 900, X: 2400, Y: 30,
		Displays: Fingerprint([]Display{{Width: 1920, Height: 1080, Primary: true}, {Width: 1920, Height: 1080}}),
	}

	placer := &fakePlacer{}
	Apply(placer, Restore(saved, other))

	if !placer.centred {
		t.Fatal("the saved position is off-screen on these displays, so the window must be centred")
	}
	if placer.position() != [2]int{0, 0} {
		t.Fatalf("positioned at %v, want none applied", placer.position())
	}
}

func TestApplyEntersTheSavedStatesAfterTheSize(t *testing.T) {
	displays := []Display{{Width: 2560, Height: 1440, Primary: true}}
	saved := Window{
		Width: 1440, Height: 900, X: 120, Y: 64,
		Maximised: true, FullScreen: true, Displays: Fingerprint(displays),
	}

	placer := &fakePlacer{}
	Apply(placer, Restore(saved, displays))

	if !placer.maximised || !placer.fullscreen {
		t.Fatalf("states applied: maximised=%v fullscreen=%v, want both", placer.maximised, placer.fullscreen)
	}
	if placer.calls() == 0 {
		t.Fatal("no size was applied before the states were entered")
	}
}

// sampleInto folds one probe reading into the store exactly as the
// coordinator's UI-state service does for a sample that arrived over the
// wire (ADR-0098): fingerprint the displays, then Observe — one owner for
// the fold — then record.
func sampleInto(s *Store, p Probe) {
	live, displays, ok := p.Geometry()
	if !ok {
		return
	}
	live.Displays = Fingerprint(displays)
	s.SetWindow(Observe(s.Window(), live))
}

type fakePlacer struct {
	mu         sync.Mutex
	n          int
	w, h       int
	x, y       int
	centred    bool
	maximised  bool
	fullscreen bool
}

func (f *fakePlacer) SetSize(w, h int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	f.w, f.h = w, h
}

func (f *fakePlacer) SetPosition(x, y int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.x, f.y = x, y
}

func (f *fakePlacer) Center() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.centred = true
}

func (f *fakePlacer) Maximise() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.maximised = true
}

func (f *fakePlacer) Fullscreen() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fullscreen = true
}

func (f *fakePlacer) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

func (f *fakePlacer) size() [2]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return [2]int{f.w, f.h}
}

func (f *fakePlacer) position() [2]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return [2]int{f.x, f.y}
}

// ── The right rail's top zone (nocx-y5jx1) ─────────────────────────────
//
// Three facts are ours here and each has a way to be wrong: an arrangement is
// written whole (a hide is a change of one entry and must not lose the rest),
// an absent arrangement is the DEFAULT and not a broken document, and an entry
// the store cannot use is dropped alone rather than taking the document with
// it. The v1 migration is the fourth: the only arrangement state it can carry
// forward is a hidden element, and everything else repairs to the new
// default.

func TestTheRailArrangementSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	want := Rail{Items: []RailItem{
		{ID: "files", Visible: true},
		{ID: "services", Visible: false},
		{ID: "git", Visible: true},
	}}

	first := New(storage.NewDocumentStore(dir), quietLogger())
	first.SetLayout(Layout{Sidebar: Sidebar{Width: 280}, Rail: want})
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	second := New(storage.NewDocumentStore(dir), quietLogger())
	defer func() { _ = second.Close() }()

	if got := second.Layout().Rail; !EqualRail(got, want) {
		t.Fatalf("rail came back as %+v, want %+v (order is the arrangement)", got, want)
	}
}

func TestAnAbsentRailIsTheDefaultArrangement(t *testing.T) {
	// A document written before the rail existed has no `rail` member. That is
	// an ordinary state (ADR-0048 §4), not an error: reading it must yield the
	// empty arrangement, which the renderer draws as "every catalogue element
	// visible, in catalogue order".
	dir := t.TempDir()
	store := storage.NewDocumentStore(dir)
	doc, err := json.Marshal(Document{SchemaVersion: int(schemaVersion), Sidebar: Sidebar{Width: 260}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(DocumentName, json.RawMessage(doc)); err != nil {
		t.Fatalf("write: %v", err)
	}

	s := New(store, quietLogger())
	defer func() { _ = s.Close() }()

	got := s.Layout().Rail
	if got.Items == nil {
		t.Fatal("an absent rail read back as nil, want an empty arrangement the wire can carry as []")
	}
	if len(got.Items) != 0 {
		t.Fatalf("an absent rail read back as %+v, want no items", got.Items)
	}
}

// A v1 document — the server group's three placements — migrates forward:
// the only state it can carry is a HIDDEN element, and a person who hid
// `services` must not find it drawn again because the shape changed.
func TestTheVersionOneRailMigratesItsHiddenElement(t *testing.T) {
	dir := t.TempDir()
	store := storage.NewDocumentStore(dir)
	doc := `{"schemaVersion":1,"sidebar":{"width":240},"activeTab":"","rail":{"modules":[{"id":"services","placement":"hidden"},{"id":"logs","placement":"rail"}]}}`
	if err := store.Write(DocumentName, json.RawMessage(doc)); err != nil {
		t.Fatalf("write: %v", err)
	}

	s := New(store, quietLogger())
	defer func() { _ = s.Close() }()

	got := s.Layout().Rail
	want := Rail{Items: []RailItem{{ID: "services", Visible: false}}}
	if !EqualRail(got, want) {
		t.Fatalf("migrated rail is %+v, want %+v (the hide survives, nothing else is frozen)", got, want)
	}
}

func TestSanitiseRailDropsUnusableEntriesAlone(t *testing.T) {
	tooMany := make([]RailItem, 0, MaxRailItems+4)
	for i := 0; i < MaxRailItems+4; i++ {
		tooMany = append(tooMany, RailItem{ID: fmt.Sprintf("item-%d", i), Visible: true})
	}
	cases := map[string]struct {
		in   Rail
		want Rail
	}{
		"an empty id": {
			Rail{Items: []RailItem{{ID: "", Visible: true}}},
			Rail{Items: []RailItem{}},
		},
		"a duplicate id keeps the first": {
			Rail{Items: []RailItem{
				{ID: "services", Visible: false},
				{ID: "services", Visible: true},
			}},
			Rail{Items: []RailItem{{ID: "services", Visible: false}}},
		},
		"the bound is enforced, the prefix kept": {
			Rail{Items: tooMany},
			Rail{Items: tooMany[:MaxRailItems]},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := SanitiseRail(c.in)
			if !EqualRail(got, c.want) {
				t.Fatalf("sanitised to %+v, want %+v", got, c.want)
			}
			if got.Items == nil {
				t.Fatal("sanitised to nil, want an empty slice the wire carries as []")
			}
		})
	}
}

func TestEqualRailIsOrderSensitive(t *testing.T) {
	a := Rail{Items: []RailItem{{ID: "services", Visible: true}, {ID: "files", Visible: false}}}
	b := Rail{Items: []RailItem{{ID: "files", Visible: false}, {ID: "services", Visible: true}}}
	if EqualRail(a, b) {
		t.Fatal("two arrangements in different orders compared equal, so a reorder would never be written")
	}
	if !EqualRail(a, a) {
		t.Fatal("an arrangement did not equal itself")
	}
}
