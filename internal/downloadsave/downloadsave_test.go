package downloadsave

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const ticket = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func serve(t *testing.T, handler http.HandlerFunc) Backend {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return Backend{Address: strings.TrimPrefix(server.URL, "http://")}
}

func prepare(t *testing.T, saves *Destinations, backend Backend, target string) string {
	t.Helper()
	id, err := saves.Prepare(target, backend)
	if err != nil || len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		t.Fatalf("prepare: id=%q err=%v", id, err)
	}
	t.Cleanup(saves.Close)
	return id
}

func assertContents(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path) //nolint:gosec // fixture under t.TempDir
	if err != nil || string(got) != want {
		t.Fatalf("contents of %s = %q, %v; want %q", path, got, err, want)
	}
}

func assertEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(want) {
		t.Fatalf("entries = %v, want %v", entries, want)
	}
	for i, name := range want {
		if entries[i].Name() != name {
			t.Fatalf("entries = %v, want %v", entries, want)
		}
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSaveStreamsOnceAndConsumesDestination(t *testing.T) {
	var requests atomic.Int32
	body := strings.Repeat("payload", 65536)
	backend := serve(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/download/"+ticket {
			t.Error("unexpected request")
		}
		_, _ = w.Write([]byte(body))
	})
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	dir := t.TempDir()
	target := filepath.Join(dir, "file")
	var saves Destinations
	id := prepare(t, &saves, backend, target)
	saved, err := saves.Save(backend, id, "transfer", ticket)
	if err != nil || saved != (Saved{Path: target}) {
		t.Fatalf("save = %+v, %v", saved, err)
	}
	assertContents(t, target, body)
	assertEntries(t, dir, "file")
	if _, err := saves.Save(backend, id, "transfer", ticket); err == nil {
		t.Fatal("destination reused")
	}
	if n := requests.Load(); n != 1 {
		t.Fatalf("GETs = %d", n)
	}
}

func TestSaveRejectsInvalidTicketAndChangedOrInvalidCoordinator(t *testing.T) {
	var requests atomic.Int32
	backend := serve(t, func(http.ResponseWriter, *http.Request) { requests.Add(1) })
	for _, tc := range []struct {
		name, ticket string
		backend      Backend
	}{
		{"url", "http://" + backend.Address + "/download/" + ticket, backend},
		{"uppercase", strings.ToUpper(ticket), backend},
		{"changed coordinator", ticket, Backend{Address: "127.0.0.1:1"}},
		{"non loopback", ticket, Backend{Address: "127.0.0.2:80"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "file")
			var saves Destinations
			id := prepare(t, &saves, backend, target)
			if _, err := saves.Save(tc.backend, id, "transfer", tc.ticket); err == nil || strings.Contains(err.Error(), ticket) {
				t.Fatalf("unexpected error: %v", err)
			}
			assertEntries(t, dir)
		})
	}
	var saves Destinations
	if _, err := saves.Prepare(filepath.Join(t.TempDir(), "file"), Backend{Address: "localhost:80"}); !errors.Is(err, ErrCoordinator) {
		t.Fatalf("invalid address: %v", err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("unexpected GETs: %d", n)
	}
}

func TestSaveDoesNotFollowRedirectOrLeakTicket(t *testing.T) {
	var redirected atomic.Int32
	var requests atomic.Int32
	backend := serve(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/redirected" {
			redirected.Add(1)
			return
		}
		http.Redirect(w, r, "/redirected?secret="+ticket, http.StatusFound)
	})
	dir := t.TempDir()
	var saves Destinations
	id := prepare(t, &saves, backend, filepath.Join(dir, "file"))
	if _, err := saves.Save(backend, id, "transfer", ticket); !errors.Is(err, ErrTransfer) || strings.Contains(err.Error(), ticket) {
		t.Fatalf("redirect: %v", err)
	}
	if n := requests.Load(); n != 1 || redirected.Load() != 0 {
		t.Fatalf("redirect path was fetched, requests=%d", n)
	}
	assertEntries(t, dir)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := Backend{Address: listener.Addr().String()}
	_ = listener.Close()
	id = prepare(t, &saves, dead, filepath.Join(dir, "file"))
	if _, err := saves.Save(dead, id, "transfer", ticket); !errors.Is(err, ErrTransfer) || strings.Contains(err.Error(), ticket) {
		t.Fatalf("unreachable coordinator: %v", err)
	}
	assertEntries(t, dir)
}

func TestInterruptedBodyLeavesExistingFileUntouched(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "file")
	backend := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		writeFile(t, target, "original")
		w.Header().Set("Content-Length", "1024")
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte("received before disconnect"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		panic(http.ErrAbortHandler)
	})
	var saves Destinations
	id := prepare(t, &saves, backend, target)
	if _, err := saves.Save(backend, id, "transfer", ticket); !errors.Is(err, ErrTransfer) {
		t.Fatalf("interrupted stream: %v", err)
	}
	assertContents(t, target, "original")
	assertEntries(t, dir, "file")
}

func TestConcurrentSavesToSameNameInstallExactlyOne(t *testing.T) {
	backend := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/download/"+ticket {
			_, _ = w.Write([]byte("first payload"))
		} else {
			_, _ = w.Write([]byte("second payload"))
		}
	})
	dir := t.TempDir()
	target := filepath.Join(dir, "file")
	var saves Destinations
	ids := [2]string{prepare(t, &saves, backend, target), prepare(t, &saves, backend, target)}
	tickets := [2]string{ticket, strings.Repeat("a", 64)}
	var errs [2]error
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() { _, errs[i] = saves.Save(backend, ids[i], ids[i], tickets[i]) })
	}
	wg.Wait()
	switch {
	case errs[0] == nil && errors.Is(errs[1], ErrNameTaken):
		assertContents(t, target, "first payload")
	case errs[1] == nil && errors.Is(errs[0], ErrNameTaken):
		assertContents(t, target, "second payload")
	default:
		t.Fatalf("wanted one successful install and one collision, got %v", errs)
	}
	assertEntries(t, dir, "file")
}

func TestLateCollisionDoesNotReplaceFileOrSymlink(t *testing.T) {
	for _, name := range []string{"file", "symlink"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "file")
			other := filepath.Join(dir, "other")
			backend := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				writeFile(t, other, "original")
				if name == "symlink" {
					if err := os.Symlink(other, target); err != nil {
						t.Error(err)
					}
				} else {
					writeFile(t, target, "original")
				}
				_, _ = w.Write([]byte("whole download"))
			})
			var saves Destinations
			id := prepare(t, &saves, backend, target)
			if saved, err := saves.Save(backend, id, "transfer", ticket); !errors.Is(err, ErrNameTaken) || saved.Path != "" {
				t.Fatalf("collision: %+v, %v", saved, err)
			}
			assertContents(t, target, "original")
			assertContents(t, other, "original")
			if name == "symlink" {
				if got, err := os.Readlink(target); got != other || err != nil {
					t.Fatalf("symlink changed: %q %v", got, err)
				}
			}
			assertEntries(t, dir, "file", "other")
			if _, err := saves.Prepare(target, backend); !errors.Is(err, ErrNameTaken) {
				t.Fatalf("early collision: %v", err)
			}
		})
	}
}

func TestSaveInstallsInOpenedDirectoryEvenIfPathIsReplaced(t *testing.T) {
	backend := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("payload")) })
	root := t.TempDir()
	dir := filepath.Join(root, "chosen")
	moved := filepath.Join(root, "moved")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var saves Destinations
	id := prepare(t, &saves, backend, filepath.Join(dir, "file"))
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := saves.Save(backend, id, "transfer", ticket); err != nil {
		t.Fatal(err)
	}
	assertContents(t, filepath.Join(moved, "file"), "payload")
	assertEntries(t, moved, "file")
	assertEntries(t, dir)
}

func TestFailureAfterWholeBodyAndWarningAfterInstall(t *testing.T) {
	backend := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("payload")) })
	dir := t.TempDir()
	target := filepath.Join(dir, "file")
	saves := Destinations{install: func(int, string, int, string) error { return errors.New("install failed") }}
	id := prepare(t, &saves, backend, target)
	if saved, err := saves.Save(backend, id, "transfer", ticket); !errors.Is(err, ErrDestination) || saved.Path != "" {
		t.Fatalf("install failure: %+v, %v", saved, err)
	}
	assertEntries(t, dir)
	saves.install = nil
	saves.syncDir = func(*os.File) error { return errors.New("sync failed") }
	id = prepare(t, &saves, backend, target)
	if saved, err := saves.Save(backend, id, "transfer", ticket); err != nil || saved != (Saved{Path: target, Warning: "durability"}) {
		t.Fatalf("sync failure: %+v, %v", saved, err)
	}
	assertContents(t, target, "payload")
	assertEntries(t, dir, "file")
}

func TestCancelClosesTheHTTPStreamAndCleansUp(t *testing.T) {
	stream := make(chan struct{})
	disconnected := make(chan struct{})
	backend := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1024")
		_, _ = w.Write([]byte("partial"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		close(stream)
		<-r.Context().Done()
		close(disconnected)
	})
	dir := t.TempDir()
	var saves Destinations
	id := prepare(t, &saves, backend, filepath.Join(dir, "file"))
	done := make(chan error, 1)
	go func() { _, err := saves.Save(backend, id, "transfer", ticket); done <- err }()
	<-stream
	saves.Cancel("transfer")
	if err := <-done; !errors.Is(err, ErrCancelled) {
		t.Fatalf("cancel: %v", err)
	}
	<-disconnected
	assertEntries(t, dir)
}

func TestPrepareBoundDropAndClose(t *testing.T) {
	backend := Backend{Address: "[::1]:9000"}
	dir := t.TempDir()
	target := filepath.Join(dir, "file")
	var saves Destinations
	if _, err := saves.Prepare(filepath.Join(dir, "missing", "file"), backend); !errors.Is(err, ErrDestination) {
		t.Fatalf("missing directory: %v", err)
	}
	ids := make([]string, 4)
	for i := range ids {
		ids[i] = prepare(t, &saves, backend, target)
	}
	if _, err := saves.Prepare(target, backend); !errors.Is(err, ErrDestination) {
		t.Fatalf("destination limit: %v", err)
	}
	saves.Drop(ids[0])
	_ = prepare(t, &saves, backend, target)
	saves.Close()
	assertEntries(t, dir)
	if _, err := saves.Prepare(target, backend); !errors.Is(err, ErrDestination) {
		t.Fatalf("closed window: %v", err)
	}
}

func TestDownloadFileNameKeepsABaseName(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{name: "big.iso", want: "big.iso"},
		{name: "../../etc/passwd", want: "passwd"},
		{name: "dir/with/../report.pdf", want: "report.pdf"},
		{name: "  spaced.txt  ", want: "spaced.txt"},
	} {
		got, err := FileName(tc.name)
		if err != nil {
			t.Fatalf("%q: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%q -> %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDownloadFileNameRefusesANameThatNamesNothing(t *testing.T) {
	for _, name := range []string{"", "   ", ".", "..", "/"} {
		if _, err := FileName(name); err == nil {
			t.Fatalf("%q was accepted as a file name", name)
		}
	}
}
