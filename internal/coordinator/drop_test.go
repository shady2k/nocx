package coordinator_test

// The drop request (nocx-4qlbd): the one request on this socket that carries a
// PATH inward, and the only reason it may is that the peer is this machine's
// own window process, identified by the kernel rather than by anything it says
// about itself. The renderer cannot reach this socket at all, which is what
// keeps design R2 standing while the mint stays where it belongs.
//
// These tests are written from the window's side and the daemon's side meeting
// at one socket: what the daemon's mint was handed, what the window was told
// when it was not taken, and what a request the daemon should never read whole
// is answered with.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/filedrop"
	"github.com/shady2k/nocx/internal/log/logtest"
)

// recordedDrop is one call the daemon's mint received.
type recordedDrop struct {
	paths []string
	attrs map[string]string
}

// recordingDropper stands in for the transport's source-ticket store. It
// records what it was handed and answers with a fixed error, because the two
// questions these tests ask are "did the paths arrive" and "what did the
// window hear when the mint refused".
type recordingDropper struct {
	mu    sync.Mutex
	drops []recordedDrop
	err   error
}

func (d *recordingDropper) Dropped(_ context.Context, paths []string, attrs map[string]string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	copied := make([]string, len(paths))
	copy(copied, paths)
	d.drops = append(d.drops, recordedDrop{paths: copied, attrs: attrs})
	return d.err
}

func (d *recordingDropper) calls() []recordedDrop {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]recordedDrop(nil), d.drops...)
}

func dropRequest(paths ...string) coordinator.Request {
	return coordinator.Request{
		Type:   coordinator.RequestDrop,
		Client: &coordinator.ClientIdentity{Protocol: coordinator.ProtocolVersion},
		Drop: &coordinator.DropRequest{
			Paths: paths,
			Attrs: map[string]string{
				"data-session-id":       "0123456789abcdef0123456789abcdef",
				"data-file-drop-target": "terminal",
			},
		},
	}
}

// dropConfig is newConfig with the mint wired: a config WITHOUT one is tested
// deliberately below, so the shared helper stays as it is.
func dropConfig(t *testing.T, dir string, mint coordinator.Dropper) coordinator.Config {
	t.Helper()
	cfg := newConfig(t, dir)
	cfg.Dropper = mint
	return cfg
}

func TestTheDaemonsMintReceivesTheDroppedPathsAndTheirTarget(t *testing.T) {
	dir := shortDir(t)
	mint := &recordingDropper{}
	s := startServer(t, dropConfig(t, dir, mint))

	paths := []string{"/Users/somebody/Desktop/report.pdf", "/Users/somebody/Desktop/notes.txt"}
	resp := ask(t, s.SocketPath(), dropRequest(paths...))

	if resp.Error != "" {
		t.Fatalf("a drop the mint accepted was refused: %s", resp.Error)
	}
	if resp.Hello != nil {
		t.Fatalf("a drop was answered with a hello: %+v", resp.Hello)
	}
	got := mint.calls()
	if len(got) != 1 {
		t.Fatalf("the mint was called %d times, want exactly once", len(got))
	}
	if strings.Join(got[0].paths, ",") != strings.Join(paths, ",") {
		t.Fatalf("the mint got paths %v, want %v", got[0].paths, paths)
	}
	// The attributes travel verbatim: which of them names a tab is the mint's
	// vocabulary, and a second copy of those key names here would be a second
	// owner of it.
	if got[0].attrs["data-session-id"] != "0123456789abcdef0123456789abcdef" ||
		got[0].attrs["data-file-drop-target"] != "terminal" {
		t.Fatalf("the mint got attrs %v", got[0].attrs)
	}
}

func TestADropThatNamesNoFilesIsRefusedWithoutReachingTheMint(t *testing.T) {
	dir := shortDir(t)
	mint := &recordingDropper{}
	s := startServer(t, dropConfig(t, dir, mint))

	resp := ask(t, s.SocketPath(), dropRequest())

	if resp.Error == "" {
		t.Fatalf("a drop with no files was accepted")
	}
	if calls := mint.calls(); len(calls) != 0 {
		t.Fatalf("the mint was called %d times for a drop with no files", len(calls))
	}
}

func TestADropOnADaemonThatCannotMintIsRefused(t *testing.T) {
	dir := shortDir(t)
	s := startServer(t, newConfig(t, dir))

	resp := ask(t, s.SocketPath(), dropRequest("/Users/somebody/Desktop/report.pdf"))

	if resp.Error == "" {
		t.Fatalf("a daemon with no mint accepted a drop")
	}
	if resp.Hello != nil {
		t.Fatalf("a drop was answered with a hello: %+v", resp.Hello)
	}
}

// The mint's refusal is the window's answer, word for word: the store words
// every refusal without a path, and this socket must not add one.
func TestTheMintsRefusalReachesTheWindowUnchanged(t *testing.T) {
	dir := shortDir(t)
	mint := &recordingDropper{err: errors.New("the drop target names a tab that is not open")}
	s := startServer(t, dropConfig(t, dir, mint))

	resp := ask(t, s.SocketPath(), dropRequest("/Users/somebody/Desktop/report.pdf"))

	if resp.Error != "the drop target names a tab that is not open" {
		t.Fatalf("the window heard %q, want the mint's own refusal", resp.Error)
	}
}

// A request larger than the reader's bound is refused rather than buffered
// whole. The line is deliberately over the bound with nothing on the far end of
// it that could be a request: what is being watched is that the daemon hangs up
// with a reason instead of reading an unbounded amount of somebody's accident.
func TestAnOversizedRequestIsRefusedAndTheConnectionEnds(t *testing.T) {
	dir := shortDir(t)
	s := startServer(t, newConfig(t, dir))

	conn, err := net.Dial("unix", s.SocketPath())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	// The write may fail with EPIPE once the
	// daemon answers and hangs up; the answer is what this test reads.
	_, _ = conn.Write([]byte(strings.Repeat("x", filedrop.MaxFrameBytes+1)))

	var resp coordinator.Response
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&resp); err != nil {
		t.Fatalf("decode the refusal: %v", err)
	}
	if resp.Error != "request exceeds the size bound" {
		t.Fatalf("an oversized request was answered %q", resp.Error)
	}
	if resp.Hello != nil {
		t.Fatalf("an oversized request was served a hello: %+v", resp.Hello)
	}
}

// ── the window's end ───────────────────────────────────────────────────────

func newDropClient(t *testing.T, socket string) *coordinator.Client {
	t.Helper()
	client, err := coordinator.NewClient(coordinator.ClientConfig{
		Socket: socket,
		Self: coordinator.ClientIdentity{
			Version:  "0.9.3",
			Commit:   "deadbeef",
			Protocol: coordinator.ProtocolVersion,
		},
		Dialer: coordinator.SystemDialer{},
		Logger: logtest.Slog(t),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client
}

// The window's own call, end to end over a real socket: what a hand movement
// produces is what the mint is handed.
func TestTheWindowHandsItsDropToTheDaemonsMint(t *testing.T) {
	dir := shortDir(t)
	mint := &recordingDropper{}
	s := startServer(t, dropConfig(t, dir, mint))
	client := newDropClient(t, s.SocketPath())

	attrs := map[string]string{
		"data-session-id":       "fedcba9876543210fedcba9876543210",
		"data-file-drop-target": "api-import",
	}
	if err := client.Drop(context.Background(), []string{"/tmp/acme.postman_collection.json"}, attrs); err != nil {
		t.Fatalf("Drop: %v", err)
	}

	got := mint.calls()
	if len(got) != 1 {
		t.Fatalf("the mint was called %d times, want exactly once", len(got))
	}
	if len(got[0].paths) != 1 || got[0].paths[0] != "/tmp/acme.postman_collection.json" {
		t.Fatalf("the mint got paths %v", got[0].paths)
	}
	if got[0].attrs["data-file-drop-target"] != "api-import" {
		t.Fatalf("the mint got attrs %v", got[0].attrs)
	}
}

// A refusal is the window's to report: it is returned as the daemon's own
// words, marked as a refusal so a caller can tell it from a socket that was
// never there.
func TestTheWindowIsToldWhenTheDaemonRefusesItsDrop(t *testing.T) {
	dir := shortDir(t)
	mint := &recordingDropper{err: errors.New("only a regular file can be uploaded")}
	s := startServer(t, dropConfig(t, dir, mint))
	client := newDropClient(t, s.SocketPath())

	err := client.Drop(context.Background(), []string{"/tmp/a-directory"}, nil)

	if !errors.Is(err, coordinator.ErrRefused) {
		t.Fatalf("Drop answered %v, want a refusal", err)
	}
	if !strings.Contains(err.Error(), "only a regular file can be uploaded") {
		t.Fatalf("Drop answered %v, want the mint's own words", err)
	}
}

// No daemon is a different fact from a refusal, and the window reads it as
// one: nothing is running to take the gesture.
func TestADropWithNoDaemonIsNotARefusal(t *testing.T) {
	client := newDropClient(t, filepath.Join(shortDir(t), "nothing-here.sock"))

	err := client.Drop(context.Background(), []string{"/tmp/report.pdf"}, nil)

	if err == nil {
		t.Fatalf("Drop succeeded against a socket that does not exist")
	}
	if errors.Is(err, coordinator.ErrRefused) {
		t.Fatalf("a missing daemon was read as a refusal: %v", err)
	}
}

func TestDropRequiresTheCurrentDiscoveryProtocol(t *testing.T) {
	mint := &recordingDropper{}
	s := startServer(t, dropConfig(t, shortDir(t), mint))
	req := dropRequest("/tmp/report.pdf")
	req.Client.Protocol--
	if got := ask(t, s.SocketPath(), req); got.Error != "incompatible drop protocol" {
		t.Fatalf("older window: %+v", got)
	}
	if len(mint.calls()) != 0 {
		t.Fatal("a drop from an incompatible window reached the mint")
	}
}

func TestTheDropFrameFitsALargeNativeSelection(t *testing.T) {
	mint := &recordingDropper{}
	s := startServer(t, dropConfig(t, shortDir(t), mint))
	paths := make([]string, 150)
	for i := range paths {
		paths[i] = fmt.Sprintf("/tmp/%s/%03d.pdf", strings.Repeat("a/", 220), i)
	}
	if got := ask(t, s.SocketPath(), dropRequest(paths...)); got.Error != "" {
		t.Fatalf("large legitimate selection: %+v", got)
	}
	if got := mint.calls(); len(got) != 1 || len(got[0].paths) != 150 {
		t.Fatalf("the legitimate selection did not reach the mint intact: %d calls", len(got))
	}
	tooMany := make([]string, filedrop.MaxFiles+1)
	for i := range tooMany {
		tooMany[i] = "/tmp/file"
	}
	if got := ask(t, s.SocketPath(), dropRequest(tooMany...)); got.Error == "" {
		t.Fatal("the oversized selection was accepted")
	}
	if len(mint.calls()) != 1 {
		t.Fatal("the oversized selection reached the mint")
	}
}

type stalledDropper struct {
	started chan context.Context
	release chan struct{}
}

func (d stalledDropper) Dropped(ctx context.Context, _ []string, _ map[string]string) error {
	d.started <- ctx
	<-d.release
	return ctx.Err()
}

func TestDiscoveryReleasesItsLockWhileADropIsStillReading(t *testing.T) {
	dir := shortDir(t)
	mint := stalledDropper{started: make(chan context.Context, 1), release: make(chan struct{})}
	defer close(mint.release)
	s := startServer(t, dropConfig(t, dir, mint))
	client := newDropClient(t, s.SocketPath())
	dropped := make(chan error, 1)
	go func() {
		dropped <- client.Drop(context.Background(), []string{"/tmp/report.pdf"}, nil)
	}()
	var request context.Context
	select {
	case request = <-mint.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the native drop did not reach the filesystem seam")
	}
	if err := client.Drop(context.Background(), []string{"/tmp/another.pdf"}, nil); !errors.Is(err, coordinator.ErrRefused) {
		t.Fatalf("a second drop while I/O is stalled should be refused: %v", err)
	}

	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("closing discovery waited for the filesystem")
	}
	if !errors.Is(request.Err(), context.Canceled) {
		t.Fatal("closing discovery did not cancel the pending operation")
	}
	if err := <-dropped; !errors.Is(err, coordinator.ErrRefused) {
		t.Fatalf("the waiting window heard %v", err)
	}
	startServer(t, newConfig(t, dir))
}

func TestWindowDistinguishesAPartialDrop(t *testing.T) {
	mint := &recordingDropper{err: filedrop.ErrPartial}
	s := startServer(t, dropConfig(t, shortDir(t), mint))
	client := newDropClient(t, s.SocketPath())
	err := client.Drop(context.Background(), []string{"/tmp/one.pdf", "/tmp/two.pdf"}, nil)
	if !errors.Is(err, filedrop.ErrPartial) {
		t.Fatalf("the window should learn that a subset was delivered, got %v", err)
	}
}
