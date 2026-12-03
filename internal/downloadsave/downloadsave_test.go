package downloadsave

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// oneDownload serves body once and refuses every second request, which is
// what the ticket does: it is spent by the fetch that claims it.
func oneDownload(t *testing.T, body string) *httptest.Server {
	t.Helper()
	spent := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if spent {
			http.Error(w, "gone", http.StatusGone)
			return
		}
		spent = true
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// noTemporariesLeft fails when the directory holds anything besides the
// names a test expects. A partial file under its own hidden name is the
// exact residue a failed save must not leave.
func noTemporariesLeft(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	allowed := map[string]bool{}
	for _, name := range want {
		allowed[name] = true
	}
	for _, e := range entries {
		if !allowed[e.Name()] {
			t.Fatalf("unexpected leftover %q in %s", e.Name(), dir)
		}
	}
}

func TestSaveDownloadWritesTheBytesToTheChosenPath(t *testing.T) {
	srv := oneDownload(t, "the file's bytes")
	dir := t.TempDir()
	target := filepath.Join(dir, "big.iso")

	if err := Save(context.Background(), srv.Client(), srv.URL+"/download/abc", target); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := os.ReadFile(target) //nolint:gosec // a path this test just saved under t.TempDir()
	if err != nil {
		t.Fatalf("read the saved file: %v", err)
	}
	if string(got) != "the file's bytes" {
		t.Fatalf("saved bytes = %q", got)
	}
	noTemporariesLeft(t, dir, "big.iso")
}

// An ordinary download replaces the file the person confirmed in the save
// dialog — the dialog already asked, and asking again here would be a second
// prompt for one decision.
func TestSaveDownloadReplacesAnExistingFile(t *testing.T) {
	srv := oneDownload(t, "new")
	dir := t.TempDir()
	target := filepath.Join(dir, "report.txt")
	if err := os.WriteFile(target, []byte("old and longer than the new one"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := Save(context.Background(), srv.Client(), srv.URL+"/download/abc", target); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := os.ReadFile(target) //nolint:gosec // a path this test just saved under t.TempDir()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "new" {
		t.Fatalf("saved bytes = %q, want the whole replacement", got)
	}
}

// The app never follows a symlink at the chosen name: rename would replace
// the LINK's target, which is a write to a path nobody chose.
func TestSaveDownloadRefusesASymlinkAtTheChosenName(t *testing.T) {
	srv := oneDownload(t, "payload")
	dir := t.TempDir()
	elsewhere := filepath.Join(dir, "elsewhere.txt")
	if err := os.WriteFile(elsewhere, []byte("untouched"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	err := Save(context.Background(), srv.Client(), srv.URL+"/download/abc", link)
	if err == nil {
		t.Fatal("expected the symlink to be refused")
	}
	got, readErr := os.ReadFile(elsewhere) //nolint:gosec // a fixture this test just created
	if readErr != nil {
		t.Fatalf("read the link target: %v", readErr)
	}
	if string(got) != "untouched" {
		t.Fatalf("the link target was written: %q", got)
	}
	if info, statErr := os.Lstat(link); statErr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink is gone: %v %v", info, statErr)
	}
}

// A body that stops halfway is a failure, and the chosen name keeps nothing:
// a truncated file under the person's name is worse than no file, because it
// looks like a file.
func TestSaveDownloadLeavesNoFileWhenTheBodyStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1024")
		_, _ = w.Write([]byte("only the first few bytes"))
		// Abort the handler mid-body: the connection dies with bytes owed.
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	target := filepath.Join(dir, "half.iso")

	err := Save(context.Background(), srv.Client(), srv.URL+"/download/abc", target)
	if err == nil {
		t.Fatal("expected an interrupted body to fail")
	}
	if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a partial file was left at the chosen name: %v", statErr)
	}
	noTemporariesLeft(t, dir)
}

// A refused or spent ticket answers with a status, not a body. Nothing is
// written and the reason names the status.
func TestSaveDownloadWritesNothingWhenTheBackendRefuses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusGone)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	target := filepath.Join(dir, "big.iso")

	err := Save(context.Background(), srv.Client(), srv.URL+"/download/abc", target)
	if err == nil {
		t.Fatal("expected a 410 to fail the save")
	}
	if !strings.Contains(err.Error(), "410") {
		t.Fatalf("error does not name the refusal: %v", err)
	}
	if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a file was written for a refused transfer: %v", statErr)
	}
	noTemporariesLeft(t, dir)
}

// The ticket is the credential for those bytes and appears in no log line
// and no message (ADR-0037). An error from the HTTP client carries its URL
// verbatim, so this is the case that would leak it into a toast and into the
// window's log.
func TestSaveDownloadNeverNamesTheTicket(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // nothing accepts: the fetch fails before a status
	ticket := strings.Repeat("c", 64)
	target := filepath.Join(t.TempDir(), "big.iso")

	err = Save(
		context.Background(),
		http.DefaultClient,
		"http://"+addr+"/download/"+ticket,
		target,
	)
	if err == nil {
		t.Fatal("expected the unreachable fetch to fail")
	}
	if strings.Contains(err.Error(), ticket) {
		t.Fatalf("the error names the ticket: %v", err)
	}
}

// Only the backend's HTTP surface may be fetched. A renderer is not a source
// of destinations: file:// would read a local file the person never chose.
func TestSaveDownloadRefusesANonHTTPScheme(t *testing.T) {
	target := filepath.Join(t.TempDir(), "etc-passwd")

	err := Save(context.Background(), http.DefaultClient, "file:///etc/passwd", target)
	if err == nil {
		t.Fatal("expected a non-http scheme to be refused")
	}
	if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a file was written for a refused URL: %v", statErr)
	}
}

// The name the dialog opens with is the backend's, reduced to a base name.
// A path is not a name, and "." / ".." name a directory rather than a file.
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
