package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	nocxlog "github.com/shady2k/nocx/internal/log"
)

// THE DAEMON WRITES TO A FILE, and the assertion is on the file (nocx-n14oo.1).
//
// It wrote to a stderr that internal/helper/endpoint/bridge.go sets to
// /dev/null, so the process that opens every local pane said nothing anywhere.
// A spy on the logger would have passed the whole time that was true, which is
// why this reads the bytes back off disk.
func TestTheServeDaemonWritesToAFileAPersonCanName(t *testing.T) {
	home := t.TempDir()

	lg, file := openServeLog(home, "gen-abc")
	if file == nil {
		t.Fatal("no log file was opened; the daemon would be writing to /dev/null again")
	}
	lg.Info("helper session adopted", "id", "s-1")
	if err := file.Close(); err != nil {
		t.Fatalf("close log file: %v", err)
	}

	path := ServeLogPath(home)
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), legacyLogName)); !os.IsNotExist(err) {
		t.Fatalf("new installation should have no legacy log: %v", err)
	}
	assertPrivateLog(t, path)
	if path != filepath.Join(home, ".nocx", "helper.log") {
		t.Fatalf("log path = %q, want it under the helper's own directory", path)
	}
	written, err := os.ReadFile(path) //nolint:gosec // the path is this test's temp home
	if err != nil {
		t.Fatalf("read the helper log: %v", err)
	}
	out := string(written)
	for _, want := range []string{
		// It names itself first, so a running daemon can say where it writes.
		"helper log file",
		"path=" + path,
		// The line that was logged, with the generation on it — several
		// generations serve at once and one file holds them all.
		"helper session adopted",
		"generation=gen-abc",
		// AddSource, like the backend's: a line names the module that wrote it.
		"servelog_test.go:",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("the helper log does not carry %q:\n%s", want, out)
		}
	}
}

func TestServeLogTrimsAnExistingOversizedFile(t *testing.T) {
	home := t.TempDir()
	path := ServeLogPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data := strings.Repeat("old record\n", 800000) + "newest record\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyFD, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // temporary test log
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = legacyFD.Close() }()
	original, err := legacyFD.Stat()
	if err != nil {
		t.Fatal(err)
	}

	_, file := openServeLog(home, "first-upgrade")
	if file == nil {
		t.Fatal("no log file opened")
	}
	defer func() { _ = file.Close() }()
	assertTrimmedServeLog(t, path, "newest record\n")

	legacyPath := filepath.Join(filepath.Dir(path), legacyLogName)
	archive := assertPrivateLog(t, legacyPath)
	if !os.SameFile(archive, original) || os.SameFile(archive, assertPrivateLog(t, path)) {
		t.Fatal("the legacy name must keep the original inode and the active log must rotate")
	}
	if _, err := legacyFD.WriteString("still writing from the old helper\n"); err != nil {
		t.Fatal(err)
	}
	// Grow the active log again and reopen with the distinctly named archive
	// still open. The next helper must rotate this inode without touching the archive.
	appendOversizedServeLog(t, path, "newest after restart\n")
	_, next := openServeLog(home, "second-upgrade")
	if next == nil {
		t.Fatal("the existing archive stopped the next helper from opening its log")
	}
	defer func() { _ = next.Close() }()
	assertTrimmedServeLog(t, path, "newest after restart\n")
	if !os.SameFile(archive, assertPrivateLog(t, legacyPath)) {
		t.Fatal("the second helper replaced the legacy log")
	}
	if !strings.HasSuffix(readServeLog(t, legacyPath), "still writing from the old helper\n") {
		t.Fatal("the old helper's append is missing from the legacy log")
	}
	if err := legacyFD.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(legacyPath); err != nil {
		t.Fatal(err)
	}
	_, afterCleanup := openServeLog(home, "after-manual-cleanup")
	if afterCleanup == nil {
		t.Fatal("the helper could not reopen its log after manual archive cleanup")
	}
	defer func() { _ = afterCleanup.Close() }()
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("an archive reappeared after cleanup: %v", err)
	}
}

func TestServeLogDoesNotRotateAnUnprotectedInode(t *testing.T) {
	path := ServeLogPath(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	appendOversizedServeLog(t, path, "unprotected\n")
	legacyPath := filepath.Join(filepath.Dir(path), legacyLogName)
	if err := os.WriteFile(legacyPath, []byte("previous generation\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := assertPrivateLog(t, path)
	archive := assertPrivateLog(t, legacyPath)
	lg, file := openServeLog(filepath.Dir(filepath.Dir(path)), "gen")
	if file != nil {
		defer func() { _ = file.Close() }()
		t.Fatal("opened bounded log over an unprotected inode")
	}
	lg.Info("stderr fallback still works")
	if !os.SameFile(original, assertPrivateLog(t, path)) ||
		!os.SameFile(archive, assertPrivateLog(t, legacyPath)) {
		t.Fatal("the unprotected log or the existing archive was replaced")
	}
}

func TestServeLogKeepsCompleteRecentRecordsWhenItRotatesWhileWriting(t *testing.T) {
	home := t.TempDir()
	lg, file := openServeLog(home, "running")
	if file == nil {
		t.Fatal("no log file opened")
	}
	defer func() { _ = file.Close() }()
	path := ServeLogPath(home)
	before := assertPrivateLog(t, path)
	const last = "last complete line before write\n"
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // temporary test log
	if err != nil {
		t.Fatal(err)
	}
	records := int(nocxlog.MaxFileBytes-before.Size()-int64(len(last))-32) / len("old record\n")
	_, writeErr := f.WriteString(strings.Repeat("old record\n", records) + last)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if size := assertPrivateLog(t, path).Size(); size >= nocxlog.MaxFileBytes {
		t.Fatalf("the file crossed the limit before the logger wrote: %d", size)
	}
	lg.Info("keep this recent record")
	out := assertTrimmedServeLog(t, path, last)
	if strings.Contains(out, "helper log file") || !strings.Contains(out, "keep this recent record") {
		t.Fatal("the cut did not preserve the recent logger record")
	}
	if os.SameFile(before, assertPrivateLog(t, path)) {
		t.Fatal("the writer did not rotate the log")
	}
}

func appendOversizedServeLog(t *testing.T, path, last string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // temporary test log
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString(strings.Repeat("old record\n", 800000) + last)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if writeErr != nil {
		t.Fatal(writeErr)
	}
}

func assertPrivateLog(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("%s mode = %o, want 600", path, mode)
	}
	return info
}

func readServeLog(t *testing.T, path string) string {
	t.Helper()
	out, err := os.ReadFile(path) //nolint:gosec // temporary test log
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func assertTrimmedServeLog(t *testing.T, path, recent string) string {
	t.Helper()
	out := readServeLog(t, path)
	if int64(len(out)) > nocxlog.MaxFileBytes {
		t.Fatalf("log remains oversized: %d", len(out))
	}
	if !strings.HasPrefix(out, "old record\n") || !strings.Contains(out, recent) {
		t.Fatal("the log lost recent records or started with an incomplete line")
	}
	return out
}

// A LOG THAT CANNOT BE OPENED DOES NOT STOP THE DAEMON. Refusing to open panes
// because a file could not be created would be the diagnostic costing more than
// what it diagnoses.
func TestAnUnopenableLogStillServes(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	// A regular file where the .nocx directory has to go: MkdirAll fails, and
	// so would the open under it.
	if err := os.WriteFile(home, []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write the blocking file: %v", err)
	}

	lg, file := openServeLog(home, "gen-abc")
	if lg == nil {
		t.Fatal("no logger at all; the daemon would have nothing to write to")
	}
	if file != nil {
		_ = file.Close()
		t.Fatal("a file was opened where none could be")
	}
	// Usable, not merely non-nil.
	lg.Info("still serving")
}
