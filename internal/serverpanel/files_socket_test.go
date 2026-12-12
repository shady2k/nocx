package serverpanel_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/filesystem/helperfs"
	"github.com/shady2k/nocx/internal/filesystem/hostsvc"
	"github.com/shady2k/nocx/internal/filesystem/local"
	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/serverpanel"
)

type helperPanel struct {
	peer *client.Client
}

func (b helperPanel) HostKind() string              { return "ssh" }
func (b helperPanel) Done() <-chan struct{}         { return b.peer.Done() }
func (b helperPanel) Files() serverpanel.FileReader { return helperfs.NewBoundFiles(b.peer) }

func (b helperPanel) Exec(context.Context, serverpanel.ExecRequest) serverpanel.BridgeAnswer {
	return serverpanel.BridgeAnswer{Failure: serverpanel.FailureDenied}
}

func panelPeer(t *testing.T, service host.Service) helperPanel {
	t.Helper()
	agent, coordinator := net.Pipe()
	t.Cleanup(func() { _ = agent.Close() })
	t.Cleanup(func() { _ = coordinator.Close() })
	logger := logtest.Slog(t)
	h := host.New(agent, agent, "hash", "instance", logger)
	h.Register(service)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = h.Serve(t.Context())
	}()
	t.Cleanup(func() {
		_ = agent.Close()
		<-done
	})
	peer, err := client.Dial(t.Context(), client.Config{
		Exec: client.NewSocketConn(coordinator), ExpectHash: "hash",
		SentinelTTL: 5 * time.Second, Log: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	return helperPanel{peer: peer}
}

func panelSocket(t *testing.T, bridge serverpanel.Bridge, module string) (*json.Encoder, *json.Decoder) {
	t.Helper()
	sp := &spawner{}
	src := launcher(t, sp, bridge)
	url, reason, err := bootstrap(t, src, "session-1", module, "conn-1")
	if url == "" || reason != "" || err != nil {
		t.Fatalf("bootstrap = (%q, %q, %v)", url, reason, err)
	}
	if err := sp.sockets[0].SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return json.NewEncoder(sp.sockets[0]), sp.readers[0]
}

func TestFilesThroughTheAuthenticatedSocketAndHelper(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := filepath.Join(root, "note")
	dir := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	svc, err := hostsvc.New(local.New(local.WithRoot(root)), hostsvc.JournalConfig{Root: t.TempDir(), Hostname: "test", InstanceID: "0123456789abcdef0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	enc, dec := panelSocket(t, panelPeer(t, svc), "logs")
	schema := serverpanel.BridgeSchemaForTest(t)
	var id uint32
	call := func(op string, args map[string]any) map[string]any {
		t.Helper()
		id++
		if err := enc.Encode(map[string]any{"op": op, "id": id, "args": args}); err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := dec.Decode(&result); err != nil {
			t.Fatalf("%s reply for request %d: %v", op, id, err)
		}
		if err := schema.Validate(result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	list := call("file.list", map[string]any{"path": root})
	entries, listOK := list["value"].([]any)
	if !listOK || len(entries) != 4 {
		t.Fatalf("file.list = %v", list)
	}
	wantTargets := map[string]string{"link": "target", "dangling": "missing", "target": "", "note": ""}
	for _, value := range entries {
		row, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("invalid list entry: %v", value)
		}
		entryPath, ok := row["path"].(string)
		if !ok {
			t.Fatalf("missing entry path: %v", row)
		}
		name := filepath.Base(entryPath)
		if row["linkTarget"] != wantTargets[name] || row["targetIsDir"] != (name == "link") {
			t.Fatalf("%s: wrong link metadata: %v", name, row)
		}
		delete(wantTargets, name)
	}
	if len(wantTargets) != 0 {
		t.Fatalf("missing entries: %v", wantTargets)
	}
	lstat := call("file.lstat", map[string]any{"path": filepath.Join(root, "dangling")})
	link, linkOK := lstat["value"].(map[string]any)
	mode, modeOK := link["mode"].(float64)
	if !linkOK || !modeOK || int(mode)&0o170000 != 0o120000 {
		t.Fatalf("lstat of dangling link = %v", lstat)
	}
	readlink := call("file.readlink", map[string]any{"path": filepath.Join(root, "dangling")})
	if readlink["value"] != "missing" {
		t.Fatalf("readlink of dangling link = %v", readlink)
	}
	for _, tc := range []struct {
		mode os.FileMode
		want bool
	}{{0o644, true}, {0o444, false}} {
		if !tc.want && os.Geteuid() == 0 {
			// The question is asked of the identity that would write, and root
			// writes a 0444 file. Only a non-root reader gets the refusal.
			continue
		}
		if err := os.Chmod(target, tc.mode); err != nil {
			t.Fatal(err)
		}
		got := call("file.access", map[string]any{"path": target})
		if got["value"] != tc.want {
			t.Fatalf("file.access mode %o: %v", tc.mode, got)
		}
	}
	// The panel replaces a file with a temporary in its parent and a rename, so
	// a writeable file in a directory without write and search permission is
	// readable and not replaceable. Mode bits on the file alone say otherwise.
	sealed := filepath.Join(root, "sealed")
	if err := os.Mkdir(sealed, 0o700); err != nil {
		t.Fatal(err)
	}
	sealedFile := filepath.Join(sealed, "conf")
	if err := os.WriteFile(sealedFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sealedFile, 0o644); err != nil { //nolint:gosec // the file's mode is ordinary and not the subject
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(sealed, 0o555); err != nil { //nolint:gosec // the directory's mode is the subject of this test
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(sealed, 0o700) }) //nolint:gosec // restores the directory so TempDir can be removed
		sealedAccess := call("file.access", map[string]any{"path": sealedFile})
		if sealedAccess["value"] != false {
			t.Fatalf("file.access of a 0644 file in a 0555 directory: %v", sealedAccess)
		}
	}
	invalidAccess := call("file.access", map[string]any{"path": "relative"})
	if invalidAccess["error"] != "unsupported_operation" {
		t.Fatalf("invalid access: %v", invalidAccess)
	}
	read := call("file.read", map[string]any{"path": target, "length": 1024, "offset": 0})
	value, ok := read["value"].(map[string]any)
	if !ok || value["data"] != "aGVsbG8=" || value["version"] == "" {
		t.Fatalf("file.read = %v", read)
	}
	ranged := call("file.read", map[string]any{"path": target, "length": 3, "offset": 1})
	rangeValue, ok := ranged["value"].(map[string]any)
	if !ok || rangeValue["data"] != "ZWxs" || rangeValue["version"] == value["version"] {
		t.Fatalf("file.read range = %v", ranged)
	}
	invalid := call("file.write", map[string]any{"path": target, "data": "bmV3", "expect": rangeValue["version"], "backup": false})
	if invalid["error"] != "unsupported_operation" {
		t.Fatalf("a range token authorized a whole-file write: %v", invalid)
	}
	write := call("file.write", map[string]any{"path": target, "data": "bmV3", "expect": value["version"], "backup": false})
	rename := call("file.rename", map[string]any{"from": target, "to": filepath.Join(root, "dangling")})
	if write["error"] != "policy_denied" || rename["error"] != "policy_denied" {
		t.Fatalf("unapproved mutation: %v, %v", write, rename)
	}
}

func TestHelperRenamePreservesADanglingDestination(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(root, "source")
	dst := filepath.Join(root, "destination")
	if err := os.WriteFile(src, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("absent", dst); err != nil {
		t.Fatal(err)
	}
	svc, err := hostsvc.New(local.New(local.WithRoot(root)), hostsvc.JournalConfig{
		Root: t.TempDir(), Hostname: "test", InstanceID: "0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatal(err)
	}
	peer := panelPeer(t, svc).peer
	var moved bool
	err = peer.Call(t.Context(), proto.ServiceFS, proto.OpRename, proto.FSRenameParams{From: src, To: dst}, &moved)
	var refusal *client.RefusalError
	if !errors.As(err, &refusal) || refusal.Code != proto.FSCodeExists || moved {
		t.Fatalf("rename over dangling link: moved=%t, err=%v", moved, err)
	}
	if data, err := os.ReadFile(src); err != nil || string(data) != "keep me" {
		t.Fatalf("source changed: %q, %v", data, err)
	}
	if link, err := os.Readlink(dst); err != nil || link != "absent" {
		t.Fatalf("destination changed: %q, %v", link, err)
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	if err := peer.Call(t.Context(), proto.ServiceFS, proto.OpRename, proto.FSRenameParams{From: src, To: dst}, &moved); err != nil || !moved {
		t.Fatalf("rename into free destination: moved=%t, err=%v", moved, err)
	}
}

func TestBridgeCarriesAnExecReplyAboveTwoMiB(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte{0x7d}, 2<<20)
	enc, dec := panelSocket(t, &fakeBridge{answer: serverpanel.BridgeAnswer{Stdout: payload}}, serverpanel.ModuleServices)
	if err := enc.Encode(map[string]any{"op": "exec", "id": 1, "args": map[string]any{"argv": []string{"uptime"}}}); err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Stdout []byte
	}
	if err := dec.Decode(&reply); err != nil || !bytes.Equal(reply.Stdout, payload) {
		t.Fatalf("large reply = %d bytes, %v", len(reply.Stdout), err)
	}
}
