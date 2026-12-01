package app

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/peerpin"
	"github.com/shady2k/nocx/internal/storage"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestLegacyHelperUpgradeClosesOnlyTheProfileSessions(t *testing.T) {
	old := startUpgradeTestHelper(t)
	mine, other := old.spawn(t), old.spawn(t)
	mineProcess, err := (peerpin.SystemPinner{}).Pin(mine.Launch.Local.Pid)
	if err != nil {
		t.Fatal(err)
	}
	otherProcess, err := (peerpin.SystemPinner{}).Pin(other.Launch.Local.Pid)
	if err != nil {
		t.Fatal(err)
	}
	record := func(entry proto.SessionEntry, pane string) content.PendingSession {
		return content.PendingSession{SessionID: entry.Session.Session, Generation: old.generation, PaneID: pane}
	}
	wrongHash := record(mine, "wrong-hash")
	// The socket address carries only a prefix. The handshake must reject a
	// different full generation even when it reaches the right socket.
	wrongHash.Generation = old.generation[:16] + strings.Repeat("0", 48)
	wrong := &recordingReconciler{pending: []content.PendingSession{wrongHash}}
	if got := retireLegacyHelperSessions(t.Context(), old.home, wrong, storage.NewDocumentStore(t.TempDir())); got["wrong-hash"] != "pending" || len(wrong.applied) != 0 || confirmedHelperExit(mineProcess) {
		t.Fatalf("wrong full generation reached a close: %v, judgments = %v", got, wrong.applied)
	}

	reconciler := &recordingReconciler{pending: []content.PendingSession{record(mine, "my-pane")}}
	// Interrupt just after close-session answered. The next coordinator must
	// retrieve the outcome from this same daemon while the foreign pane lives.
	store := &interruptUpgradeStore{DocumentStore: storage.NewDocumentStore(t.TempDir()), blockConfirmation: true}
	if got := retireLegacyHelperSessions(t.Context(), old.home, reconciler, store); got["my-pane"] != "pending" || len(reconciler.applied) != 0 {
		t.Fatalf("unrecorded result = %v, judgments = %v", got, reconciler.applied)
	}
	waittest.WaitFor(t, "the upgraded profile shell to exit", func() bool { return confirmedHelperExit(mineProcess) })
	store.blockConfirmation = false
	if got := retireLegacyHelperSessions(t.Context(), old.home, reconciler, store); got["my-pane"] != "ended" || len(reconciler.applied) != 1 {
		t.Fatalf("after interrupted cleanup recovery = %v, judgments = %v", got, reconciler.applied)
	}
	if confirmedHelperExit(otherProcess) {
		t.Fatal("the other profile lost its shell")
	}
	var inventory proto.SessionsResult
	old.request(t, proto.OpSessions, struct{}{}, &inventory)
	if len(inventory.Sessions) != 1 || inventory.Sessions[0].Session != other.Session || inventory.Sessions[0].Exit != nil {
		t.Fatalf("shared daemon inventory = %+v, want the other profile's running shell", inventory)
	}

	// The last owned session can be closed as well. v0.8.1 drains its daemon
	// after acknowledging the close. Simulate losing that acknowledgment's
	// durable write on a coordinator restart with no socket left to ask.
	foreignProfile := &recordingReconciler{pending: []content.PendingSession{record(other, "other-pane")}}
	store = &interruptUpgradeStore{DocumentStore: storage.NewDocumentStore(t.TempDir()), blockConfirmation: true}
	if got := retireLegacyHelperSessions(t.Context(), old.home, foreignProfile, store); got["other-pane"] != "pending" {
		t.Fatalf("unrecorded final close = %v", got)
	}
	select {
	case <-old.done:
		if old.waitErr != nil {
			t.Fatalf("the drained helper exited with %v", old.waitErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the helper did not drain after its final session closed")
	}
	waittest.WaitFor(t, "the final shell to exit", func() bool { return confirmedHelperExit(otherProcess) })
	store.blockConfirmation = false
	if got := retireLegacyHelperSessions(t.Context(), old.home, foreignProfile, store); got["other-pane"] != "ended" {
		t.Fatalf("confirmed exit after interrupted cleanup = %v", got)
	}
}

func TestLegacyHelperUpgradeDoesNotTurnARefusedSocketIntoAnExit(t *testing.T) {
	home := shortUpgradeTestHome(t)
	gen := strings.Repeat("a", 64)
	dir := endpoint.Dir(home)
	if err := os.MkdirAll(dir, endpoint.DirMode); err != nil {
		t.Fatal(err)
	}
	path, err := endpoint.LegacyUpdatePath(dir, proto.GenerationID(gen))
	if err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	socket.SetUnlinkOnClose(false)
	if closeErr := socket.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	rec := &recordingReconciler{pending: []content.PendingSession{{
		SessionID: strings.Repeat("b", 32), PaneID: "old", Generation: gen,
	}, {
		SessionID: strings.Repeat("c", 32), PaneID: "compatible", Generation: strings.Repeat("c", 64),
	}, {
		SessionID: strings.Repeat("d", 32), PaneID: "remote", Generation: gen, HelperCommand: "/remote/nocx-helper",
	}}}
	check := func(ctx context.Context) {
		t.Helper()
		result := retireLegacyHelperSessions(ctx, home, rec, storage.NewDocumentStore(t.TempDir()))
		if len(result) != 1 || result["old"] != "pending" || len(rec.applied) != 0 {
			t.Fatalf("recovery = %v and judgments = %v after an unconfirmed close", result, rec.applied)
		}
	}
	check(t.Context())

	if removeErr := os.Remove(path); removeErr != nil {
		t.Fatal(removeErr)
	}
	silent, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	check(ctx)
}

type interruptUpgradeStore struct {
	storage.DocumentStore
	blockConfirmation bool
}

func (s *interruptUpgradeStore) Write(name string, doc any) error {
	if entries, ok := doc.(map[string]helperUpdateClose); ok && s.blockConfirmation {
		for _, entry := range entries {
			if entry.Ended {
				return errors.New("test interrupted the coordinator before persisting the confirmed close")
			}
		}
	}
	return s.DocumentStore.Write(name, doc)
}

type upgradeTestHelper struct {
	home, generation string
	conn             net.Conn
	reader           *bufio.Reader
	id               uint64
	done             chan struct{}
	waitErr          error
}

func shortUpgradeTestHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "nx25")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func startUpgradeTestHelper(t *testing.T) *upgradeTestHelper {
	t.Helper()
	home := shortUpgradeTestHome(t)
	binary := legacyUpgradeTestBinary(t)
	body, err := os.ReadFile(binary) // #nosec G304 -- the dedicated helper executable for this test
	if err != nil {
		t.Fatal(err)
	}
	gen := fmt.Sprintf("%x", sha256.Sum256(body))
	path, err := endpoint.LegacyUpdatePath(endpoint.Dir(home), proto.GenerationID(gen))
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(binary, endpoint.ServeCommand) // #nosec G204 -- dedicated integration helper
	cmd.Env = append(os.Environ(), "HOME="+home, "SHELL=/bin/sh")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	f := &upgradeTestHelper{home: home, generation: gen, done: make(chan struct{})}
	go func() {
		f.waitErr = cmd.Wait()
		close(f.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-f.done
	})
	waittest.WaitFor(t, "the protocol-25 Unix socket", func() bool {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
		f.conn = conn
		return err == nil
	})
	t.Cleanup(func() { _ = f.conn.Close() })
	if err := f.conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	f.reader = bufio.NewReader(f.conn)
	nonce := strings.Repeat("e", 32)
	f.write(t, proto.TypeHello, proto.Hello{Version: "25", Nonce: nonce, Corr: nonce})
	if line, err := f.reader.ReadString('\n'); err != nil || line != "nocx-helper 25 ready\n" {
		t.Fatalf("legacy helper sentinel %q, error %v", line, err)
	}
	var hello proto.HelloOK
	f.read(t, proto.TypeHelloOK, &hello)
	if hello.Version != "25" || hello.ContentHash != gen || hello.Nonce != nonce {
		t.Fatalf("the protocol-25 helper answered %+v", hello)
	}
	return f
}

func legacyUpgradeTestBinary(t *testing.T) string {
	t.Helper()
	// The release transition run uses the actual tagged build. Other runs
	// use a process built from this checkout with the frozen close handshake.
	if binary := os.Getenv("NOCX_V081_HELPER_BINARY"); binary != "" {
		return binary
	}
	dir := t.TempDir()
	path, err := filepath.Abs("../helper/proto/version.go")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path) // #nosec G304 -- the checkout’s fixed helper protocol source
	if err != nil {
		t.Fatal(err)
	}
	versionFile := filepath.Join(dir, "version.go")
	body = []byte(strings.Replace(string(body), fmt.Sprintf("const Version = %q", proto.Version), `const Version = "25"`, 1))
	if writeErr := os.WriteFile(versionFile, body, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {path: versionFile}})
	if err != nil {
		t.Fatal(err)
	}
	overlayFile := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "nocx-helper")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-overlay", overlayFile, "-o", binary, "../../cmd/nocx-helper") // #nosec G204 -- dedicated integration helper
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build protocol-25 helper: %v\n%s", err, out)
	}
	return binary
}

func (f *upgradeTestHelper) spawn(t *testing.T) proto.SessionEntry {
	t.Helper()
	var out proto.SpawnResult
	f.request(t, proto.OpSpawn, map[string]int{"cols": 80, "rows": 24}, &out)
	if out.Entry.Launch.Local == nil || out.Entry.Launch.Local.Pid <= 0 {
		t.Fatalf("no real shell started: %+v", out.Entry)
	}
	return out.Entry
}

func (f *upgradeTestHelper) request(t *testing.T, op string, params, result any) {
	t.Helper()
	f.id++
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, proto.TypeRequest, proto.Request{ID: f.id, Service: proto.ServiceSession, Op: op, Params: raw})
	var response proto.Response
	f.read(t, proto.TypeResponse, &response)
	if response.ID != f.id || response.Error != nil || json.Unmarshal(response.Result, result) != nil {
		t.Fatalf("helper %s: %+v", op, response)
	}
}

func (f *upgradeTestHelper) write(t *testing.T, ty proto.FrameType, v any) {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Write(proto.EncodeFrame(ty, 0, 0, body)); err != nil {
		t.Fatal(err)
	}
}

func (f *upgradeTestHelper) read(t *testing.T, ty proto.FrameType, out any) {
	t.Helper()
	for {
		var header [13]byte
		if _, err := io.ReadFull(f.reader, header[:]); err != nil {
			t.Fatal(err)
		}
		n := binary.BigEndian.Uint32(header[9:])
		if n > proto.MaxFrameBytes {
			t.Fatalf("oversize frame: %d bytes", n)
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(f.reader, body); err != nil {
			t.Fatal(err)
		}
		kind := proto.FrameType(header[0])
		if ty == proto.TypeResponse && kind == proto.TypeNotify {
			continue
		}
		if kind != ty {
			t.Fatalf("frame type %d, want %d", kind, ty)
		}
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatal(err)
		}
		return
	}
}
