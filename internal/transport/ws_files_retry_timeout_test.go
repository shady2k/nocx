package transport

// Retry after a timed-out Files listing (nocx-veajv, ALX-451).
//
// The DONE WHEN is a person's action: a listing answers timedOut, the host
// starts answering again, and the panel's Retry lists the directory WITHOUT
// the person changing the area (the origin, the pane, the binding). These
// tests watch that through the wire the renderer actually speaks — the
// binding id is the one files.open minted, and the retry is the same
// files.list the panel's retry() issues — rather than through the provider,
// because the defect was a claim about what the backend does between two
// calls ON ONE BINDING.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/shady2k/nocx/internal/filesystem"
	"github.com/shady2k/nocx/internal/filesystem/local"
	"github.com/shady2k/nocx/internal/session"
)

// reviveProvider answers the ladder a recovering host walks: its listing is
// dead until serving flips, and then it is the real local provider underneath
// — so the entries a retry gets back are the directory's own, not a fixture
// this test wrote.
type reviveProvider struct {
	// The embedded provider is the real local one, and it is embedded by its
	// concrete type rather than as filesystem.Provider for the reason
	// internal/app's endpointAttestedProvider states: embedding an interface
	// promotes only that interface's methods, so a listing wrapper around
	// filesystem.Provider would drop the write and read-stream halves, and
	// files.open asserts those on what the factory returned.
	*local.Provider
	serving *atomic.Bool
}

func (p *reviveProvider) List(ctx context.Context, path string, page filesystem.Page) (filesystem.Listing, error) {
	if !p.serving.Load() {
		// The shape a hung far helper leaves: the call outlived its declared
		// bound, which the Files handler answers as the timedOut RESULT state
		// (never an error), and which is the one state a person can retry.
		return filesystem.Listing{}, context.DeadlineExceeded
	}
	return p.Provider.List(ctx, path, page)
}

// reviveFactory builds the provider above for every root, sharing one
// serving flag with the test: the flag is the host coming back, and nothing
// else about the binding changes across it.
func reviveFactory(serving *atomic.Bool) FilesystemProviderFactory {
	return func(sess session.Session, rootPath string) (filesystem.Provider, error) {
		if sess.Kind() != session.KindLocal {
			return nil, errRetryRemoteUnsupported
		}
		opts := []local.Option{}
		if rootPath != "" {
			opts = append(opts, local.WithRoot(rootPath))
		}
		return &reviveProvider{Provider: local.New(opts...), serving: serving}, nil
	}
}

var errRetryRemoteUnsupported = errors.New("remote filesystems are not available in this test")

func writeTestFile(dir, name string) error {
	return os.WriteFile(filepath.Join(dir, name), []byte("recovered\n"), 0o600)
}

// TestFilesRetryAfterTimedOutListsTheRecoveredHost is the DONE WHEN: the
// listing times out, the host comes back, and the SAME binding's next
// files.list — the request the panel's Retry sends, with the same bindingId
// and path — answers ok with the directory's rows. It fails if anything
// between the two calls keeps the binding on the lease the first one rode.
func TestFilesRetryAfterTimedOutListsTheRecoveredHost(t *testing.T) {
	root := t.TempDir()
	if err := writeTestFile(root, "after-recovery.md"); err != nil {
		t.Fatal(err)
	}
	serving := &atomic.Bool{}
	env := newFilesTestEnv(t, WithFilesystemProviderFactory(reviveFactory(serving)))
	sid := env.openSession(t, 1)
	binding := env.openBinding(t, sid, root, 2)

	state, result := filesListState(t, jsonrpcCallWithID(t, env.conn, "files.list", map[string]any{
		"bindingId": binding, "path": root, "offset": 0, "limit": 10,
	}, 3))
	if state != "timedOut" {
		t.Fatalf("the dead host answered %q, want the timedOut state", state)
	}
	if _, partial := result["entries"]; partial {
		t.Fatal("the timed-out answer carried rows")
	}

	// The host is back. NOTHING else moves: no new files.open, no rescope, no
	// visibility change — this is the person pressing Retry on the row.
	serving.Store(true)

	state, result = filesListState(t, jsonrpcCallWithID(t, env.conn, "files.list", map[string]any{
		"bindingId": binding, "path": root, "offset": 0, "limit": 10,
	}, 4))
	if state != "ok" {
		t.Fatalf("the retry on the recovered host answered %q, want ok", state)
	}
	entries, _ := result["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("the retry listed %d rows, want the directory's own 1: %v", len(entries), result)
	}
	row, _ := entries[0].(map[string]any)
	if name, _ := row["name"].(string); name != "after-recovery.md" {
		t.Fatalf("the retry listed %q, want after-recovery.md", name)
	}
}

// TestFilesRetryOnADeadHostAnswersTimedOutAgain is the paired failure: while
// the host is still dead the same retry answers the same honest timedOut
// state — it neither hangs past its bound nor invents a listing to make the
// panel look recovered.
func TestFilesRetryOnADeadHostAnswersTimedOutAgain(t *testing.T) {
	root := t.TempDir()
	serving := &atomic.Bool{}
	env := newFilesTestEnv(t, WithFilesystemProviderFactory(reviveFactory(serving)))
	sid := env.openSession(t, 1)
	binding := env.openBinding(t, sid, root, 2)

	for _, id := range []int{3, 4} {
		state, result := filesListState(t, jsonrpcCallWithID(t, env.conn, "files.list", map[string]any{
			"bindingId": binding, "path": root, "offset": 0, "limit": 10,
		}, id))
		if state != "timedOut" {
			t.Fatalf("retry %d on a dead host answered %q, want timedOut", id-2, state)
		}
		if _, partial := result["entries"]; partial {
			t.Fatalf("retry %d on a dead host carried rows", id-2)
		}
	}
}
