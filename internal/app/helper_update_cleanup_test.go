package app

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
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
	"github.com/shady2k/nocx/internal/transport"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestLegacyHelperUpgradeClosesOnlyTheProfileSessions(t *testing.T) {
	for _, protocol := range []string{"25", "39"} {
		t.Run(protocol, func(t *testing.T) { testLegacyHelperUpgradeClosesOnlyTheProfileSessions(t, protocol) })
	}
}

func testLegacyHelperUpgradeClosesOnlyTheProfileSessions(t *testing.T, protocol string) {
	t.Helper()
	old := startUpgradeTestHelper(t, protocol)
	mine, second, other := old.spawn(t), old.spawn(t), old.spawn(t)
	mineProcess, err := (peerpin.SystemPinner{}).Pin(mine.Launch.Local.Pid)
	if err != nil {
		t.Fatal(err)
	}
	otherProcess, err := (peerpin.SystemPinner{}).Pin(other.Launch.Local.Pid)
	if err != nil {
		t.Fatal(err)
	}
	wrongHash := old.pending(mine, "wrong-hash")
	// A prefix match must never let the wrong full generation reach a close.
	wrongHash.Generation = old.generation[:16] + strings.Repeat("0", 48)
	wrong := &recordingReconciler{pending: []content.PendingSession{wrongHash}}
	if got := newUpgradeCleanup(t, old.home, wrong).update(t.Context(), "", ""); got["wrong-hash"].Status != "pending" ||
		len(wrong.applied) != 0 || confirmedHelperExit(mineProcess) {
		t.Fatalf("wrong generation recovery = %v, judgments = %v", got, wrong.applied)
	}

	rec := &recordingReconciler{pending: []content.PendingSession{old.pending(mine, "my-pane"), old.pending(second, "second-pane")}}
	cleanup := newUpgradeCleanup(t, old.home, rec)
	store := &countingUpgradeStore{DocumentStore: cleanup.store}
	cleanup.store = store
	got := cleanup.update(t.Context(), "", "")
	if got["my-pane"] != (transport.HelperUpdateRecovery{SessionID: mine.Session.Session, Status: "ended"}) ||
		got["second-pane"].Status != "ended" || len(rec.applied) != 2 || store.writes != 2 {
		t.Fatalf("batch recovery = %v, judgments = %v, writes = %d", got, rec.applied, store.writes)
	}
	waittest.WaitFor(t, "the upgraded profile shell to exit", func() bool { return confirmedHelperExit(mineProcess) })
	if confirmedHelperExit(otherProcess) {
		t.Fatal("the other profile lost its shell")
	}
	var inventory proto.SessionsResult
	old.request(t, proto.OpSessions, struct{}{}, &inventory)
	if len(inventory.Sessions) != 1 || inventory.Sessions[0].Session != other.Session || inventory.Sessions[0].Exit != nil {
		t.Fatalf("shared daemon inventory = %+v, want the other profile's running shell", inventory)
	}

	rec.pending = nil // A real store removes the row when its absent verdict lands.
	restored := &helperUpdateCleanup{home: old.home, rec: rec, store: store}
	if got := restored.update(t.Context(), "", ""); got["my-pane"].Status != "ended" {
		t.Fatalf("durable acknowledgment was lost before the renderer received it: %v", got)
	}
	if got := restored.update(t.Context(), "", mine.Session.Session); got["my-pane"].Status != "" {
		t.Fatalf("delivered acknowledgment still present: %v", got)
	}
	restored = &helperUpdateCleanup{home: old.home, rec: rec, store: store}
	if got := restored.update(t.Context(), "", ""); got["my-pane"].Status != "" {
		t.Fatalf("delivered acknowledgment returned after restart: %v", got)
	}

	foreign := &recordingReconciler{pending: []content.PendingSession{old.pending(other, "other-pane")}}
	if got := newUpgradeCleanup(t, old.home, foreign).update(t.Context(), "", ""); got["other-pane"].Status != "ended" {
		t.Fatalf("last close = %v", got)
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
}

func TestHelperUpdateIntentBeforeSendDoesNotExplainAnAbsentSession(t *testing.T) {
	old := startUpgradeTestHelper(t, "25")
	mine, other := old.spawn(t), old.spawn(t)
	row := old.pending(mine, "old-pane")
	rec := &recordingReconciler{pending: []content.PendingSession{row}}
	cleanup := newUpgradeCleanup(t, old.home, rec)
	process, err := (peerpin.SystemPinner{}).Pin(old.pid)
	if err != nil {
		t.Fatal(err)
	}
	// This is the on-disk state at a crash before any close request went out.
	if err := cleanup.store.Write(helperUpdateJournal, map[string]helperUpdateClose{
		row.SessionID: {Generation: row.Generation, Pane: row.PaneID, Process: process},
	}); err != nil {
		t.Fatal(err)
	}
	// An independent close removes the old session while the coordinator is out.
	var closed struct{}
	old.request(t, proto.OpCloseSession, proto.CloseSessionParams{Session: mine.Session}, &closed)
	if got := cleanup.update(t.Context(), "", ""); len(got) != 0 || len(rec.applied) != 1 ||
		rec.applied[0] != (content.SessionJudgement{SessionID: row.SessionID, Verdict: content.VerdictAbsent}) {
		t.Fatalf("an absent session gave an update reason: %v; %v", got, rec.applied)
	}
	var inventory proto.SessionsResult
	old.request(t, proto.OpSessions, struct{}{}, &inventory)
	if len(inventory.Sessions) != 1 || inventory.Sessions[0].Session != other.Session {
		t.Fatalf("the unrelated session was touched: %+v", inventory)
	}
}

func TestHelperUpdateRetryCompletesAPendingClose(t *testing.T) {
	old := startUpgradeTestHelper(t, "39")
	first, second := old.spawn(t), old.spawn(t)
	rec := &recordingReconciler{pending: []content.PendingSession{old.pending(first, "first"), old.pending(second, "second")}}
	cleanup := newUpgradeCleanup(t, old.home, rec)
	// Expire the coordinator's startup attempt before a close can be sent.
	expired, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	if got := cleanup.update(expired, "", ""); got["first"].Status != "pending" || got["second"].Status != "pending" {
		t.Fatalf("startup recovery = %v", got)
	}
	if got := cleanup.update(t.Context(), "", ""); got["first"].Status != "pending" || len(rec.applied) != 0 {
		t.Fatalf("reading the snapshot tried to close a session: %v, %v", got, rec.applied)
	}
	got := cleanup.update(t.Context(), "first", "")
	if got["first"].Status != "ended" || got["second"].Status != "pending" || len(rec.applied) != 1 ||
		rec.applied[0].SessionID != first.Session.Session {
		t.Fatalf("retry recovery = %v, judgments = %v", got, rec.applied)
	}
}

func TestHelperUpdateReplacementDoesNotInheritUnclaimedEndReason(t *testing.T) {
	oldID, replacementID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	gen := strings.Repeat("c", 64)
	now := time.Now()
	rec := &recordingReconciler{pending: []content.PendingSession{{
		SessionID: replacementID, Generation: gen, PaneID: "reused", Since: now,
	}}}
	cleanup := newUpgradeCleanup(t, shortUpgradeTestHome(t), rec)
	if err := cleanup.store.Write(helperUpdateJournal, map[string]helperUpdateClose{
		oldID: {Generation: gen, Pane: "reused", Since: now.Add(-time.Hour), ClosedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	if got := cleanup.update(t.Context(), "", ""); len(got) != 0 || len(rec.applied) != 0 {
		t.Fatalf("replacement inherited an old cause: %v, judgments = %v", got, rec.applied)
	}
	journal, err := cleanup.readJournal(t.Context())
	if err != nil || len(journal) != 0 {
		t.Fatalf("superseded reason stayed on disk: %v, %v", journal, err)
	}
	rec.pending = nil
	restored := &helperUpdateCleanup{home: cleanup.home, rec: rec, store: cleanup.store}
	if got := restored.update(t.Context(), "", ""); len(got) != 0 {
		t.Fatalf("replacement's later exit brought back an old cause: %v", got)
	}
}

func TestHelperUpdateExpiresAnUndeliveredEndReason(t *testing.T) {
	cleanup := newUpgradeCleanup(t, shortUpgradeTestHome(t), &recordingReconciler{})
	sid := strings.Repeat("a", 32)
	if err := cleanup.store.Write(helperUpdateJournal, map[string]helperUpdateClose{
		sid: {Pane: "closed", ClosedAt: time.Now().Add(-2 * content.DefaultUnreconciledRetention)},
	}); err != nil {
		t.Fatal(err)
	}
	if got := cleanup.update(t.Context(), "", ""); len(got) != 0 {
		t.Fatalf("expired recovery = %v", got)
	}
	journal, err := cleanup.readJournal(t.Context())
	if err != nil || len(journal) != 0 {
		t.Fatalf("expired receipt stayed on disk: %v, %v", journal, err)
	}
}

func newUpgradeCleanup(t *testing.T, home string, rec content.SessionReconciler) *helperUpdateCleanup {
	t.Helper()
	return &helperUpdateCleanup{home: home, rec: rec, store: storage.NewDocumentStore(t.TempDir())}
}

type countingUpgradeStore struct {
	storage.DocumentStore
	writes int
}

func (s *countingUpgradeStore) Write(name string, doc any) error {
	s.writes++
	return s.DocumentStore.Write(name, doc)
}

func TestLegacyHelperUpgradeDoesNotTurnARefusedSocketIntoAnExit(t *testing.T) {
	home := shortUpgradeTestHome(t)
	gen := strings.Repeat("a", 64)
	dir := endpoint.Dir(home)
	if err := os.MkdirAll(dir, endpoint.DirMode); err != nil {
		t.Fatal(err)
	}
	path, err := endpoint.LegacyUpdatePath(dir, proto.GenerationID(gen), "25")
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
		result := newUpgradeCleanup(t, home, rec).update(ctx, "", "")
		if len(result) != 1 || result["old"].Status != "pending" || len(rec.applied) != 0 {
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

type upgradeTestHelper struct {
	home, generation string
	conn             net.Conn
	reader           *bufio.Reader
	id               uint64
	pid              int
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

func startUpgradeTestHelper(t *testing.T, protocol string) *upgradeTestHelper {
	t.Helper()
	home := shortUpgradeTestHome(t)
	binary := legacyUpgradeTestBinary(t, protocol)
	body, err := os.ReadFile(binary) // #nosec G304 -- the dedicated helper executable for this test
	if err != nil {
		t.Fatal(err)
	}
	gen := fmt.Sprintf("%x", sha256.Sum256(body))
	path, err := endpoint.LegacyUpdatePath(endpoint.Dir(home), proto.GenerationID(gen), protocol)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(binary, endpoint.ServeCommand) // #nosec G204 -- dedicated integration helper
	cmd.Env = append(os.Environ(), "HOME="+home, "SHELL=/bin/sh")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	f := &upgradeTestHelper{home: home, generation: gen, pid: cmd.Process.Pid, done: make(chan struct{})}
	go func() {
		f.waitErr = cmd.Wait()
		close(f.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-f.done
	})
	waittest.WaitFor(t, "the protocol-"+protocol+" Unix socket", func() bool {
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
	f.write(t, proto.TypeHello, proto.Hello{Version: protocol, Nonce: nonce, Corr: nonce})
	if line, err := f.reader.ReadString('\n'); err != nil || line != "nocx-helper "+protocol+" ready\n" {
		t.Fatalf("legacy helper sentinel %q, error %v", line, err)
	}
	var hello proto.HelloOK
	f.read(t, proto.TypeHelloOK, &hello)
	if hello.Version != protocol || hello.ContentHash != gen || hello.Nonce != nonce {
		t.Fatalf("the protocol-%s helper answered %+v", protocol, hello)
	}
	return f
}

func legacyUpgradeTestBinary(t *testing.T, protocol string) string {
	t.Helper()
	// The release transition run uses the actual tagged build. Other runs
	// use a process built from this checkout with the frozen close handshake.
	fixture := "NOCX_V081_HELPER_BINARY"
	if protocol == "39" {
		fixture = "NOCX_V082_PROTOCOL39_HELPER_BINARY"
	}
	if binary := os.Getenv(fixture); binary != "" {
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
	body = []byte(strings.Replace(string(body), fmt.Sprintf("const Version = %q", proto.Version), fmt.Sprintf("const Version = %q", protocol), 1))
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
		t.Fatalf("build protocol-%s helper: %v\n%s", protocol, err, out)
	}
	return binary
}

func (f *upgradeTestHelper) pending(entry proto.SessionEntry, pane string) content.PendingSession {
	return content.PendingSession{SessionID: entry.Session.Session, Generation: f.generation, PaneID: pane}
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
