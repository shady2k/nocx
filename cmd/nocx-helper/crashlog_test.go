package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/helper/endpoint"
	helperlocal "github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/waittest"
	"golang.org/x/sys/unix"
)

func TestServeCrashReportPublishesOnRestartAndSurvivesPeerRotation(t *testing.T) {
	for _, tt := range []struct{ mode, cause string }{
		{"panic", "panic: intentional helper crash"},
		{"quit", "SIGQUIT: quit"},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			home := t.TempDir()
			cmd, release := startCrashFixture(t, home, tt.mode, "gen-fixture")
			pid := cmd.Process.Pid
			rotateServeLogInPeer(t, home)
			if tt.mode == "quit" {
				if err := cmd.Process.Signal(syscall.SIGQUIT); err != nil {
					t.Fatal(err)
				}
			} else {
				release()
			}
			waitForRuntimeExit(t, cmd)

			path := crashLogPath(home)
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("crash report appeared before restart: %v", err)
			}
			staged := listStagingFiles(t, home)
			if len(staged) != 1 || staged[0].Size() == 0 {
				t.Fatalf("expected one non-empty staging file after crash, got %d", len(staged))
			}

			ctx, _ := logtest.New(t)
			reporter := startCrashReporting(ctx, home, "gen-restarted")
			if reporter == nil {
				t.Fatal("restarted helper did not initialize crash reporting")
			}
			reporter.close(ctx)

			assertPrivateLog(t, path)
			out := readServeLog(t, path)
			for _, want := range []string{
				fmt.Sprintf("nocx-helper crash pid=%d generation=gen-fixture\n", pid),
				tt.cause,
				"goroutine ",
				"TestServeCrashFixture",
			} {
				if !strings.Contains(out, want) {
					t.Fatalf("crash report is missing %q:\n%s", want, out)
				}
			}
			if rem := listStagingFiles(t, home); len(rem) != 0 {
				t.Fatalf("expected staging files cleaned up after recovery and normal exit, got %d", len(rem))
			}
		})
	}
}

func TestServeLogPreservesAnOldHelpersPanicAfterRotation(t *testing.T) {
	home := t.TempDir()
	cmd, release := startCrashFixture(t, home, "legacy", "gen-legacy")
	rotateServeLogInPeer(t, home)
	release()
	waitForRuntimeExit(t, cmd)
	out := readServeLog(t, filepath.Join(filepath.Dir(ServeLogPath(home)), legacyLogName))
	for _, want := range []string{"old helper wrote after rotation", "panic: intentional helper crash", "goroutine "} {
		if !strings.Contains(out, want) {
			t.Fatalf("legacy archive is missing %q", want)
		}
	}
}

func TestCrashRecoveryReplacesWithBoundedOversizedReport(t *testing.T) {
	home := t.TempDir()
	cmd1, release1 := startCrashFixture(t, home, "panic-first", "gen-first")
	pid1 := cmd1.Process.Pid
	release1()
	waitForRuntimeExit(t, cmd1)

	ctx, _ := logtest.New(t)
	r1 := startCrashReporting(ctx, home, "gen-recovery-1")
	if r1 == nil {
		t.Fatal("first recovery failed")
	}
	r1.close(ctx)

	path := crashLogPath(home)
	firstOut := readServeLog(t, path)
	if !strings.Contains(firstOut, fmt.Sprintf("nocx-helper crash pid=%d generation=gen-first\n", pid1)) ||
		!strings.Contains(firstOut, "first-crash-reason") {
		t.Fatalf("first crash report missing expected content:\n%s", firstOut)
	}

	cmd2, release2 := startCrashFixture(t, home, "oversized", "gen-second")
	pid2 := cmd2.Process.Pid
	release2()
	waitForRuntimeExit(t, cmd2)

	staged := listStagingFiles(t, home)
	if len(staged) != 1 {
		t.Fatalf("expected 1 staging file after oversized crash, got %d", len(staged))
	}
	if staged[0].Size() <= maxCrashReportBytes {
		t.Fatalf("raw staging size = %d, expected > %d to exercise oversized crash output", staged[0].Size(), maxCrashReportBytes)
	}

	r2 := startCrashReporting(ctx, home, "gen-recovery-2")
	if r2 == nil {
		t.Fatal("second recovery failed")
	}
	r2.close(ctx)

	info := assertPrivateLog(t, path)
	if info.Size() > maxCrashReportBytes {
		t.Fatalf("published crash report size = %d, exceeds %d", info.Size(), maxCrashReportBytes)
	}
	secondOut := readServeLog(t, path)
	wantHeader := fmt.Sprintf("nocx-helper crash pid=%d generation=gen-second\n", pid2)
	if !strings.HasPrefix(secondOut, wantHeader) {
		t.Fatalf("second report missing header %q:\n%.200s", wantHeader, secondOut)
	}
	for _, want := range []string{"oversized-head-reason", crashTruncation, "oversized-tail-marker"} {
		if !strings.Contains(secondOut, want) {
			t.Fatalf("second report missing %q", want)
		}
	}
	if strings.Contains(secondOut, "first-crash-reason") {
		t.Fatal("second report still contains first crash report content")
	}
	if rem := listStagingFiles(t, home); len(rem) != 0 {
		t.Fatalf("expected consumed staging file removed, got %d", len(rem))
	}
}

func TestFormatBoundedCrashReport_SingleLongLine(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "huge.staging")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600) //nolint:gosec // test fixture path
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	payload := "panic: single-line-head-reason " + strings.Repeat("x", 2*maxCrashReportBytes) + " single-line-tail-marker"
	if _, writeErr := f.WriteString(payload); writeErr != nil {
		t.Fatal(writeErr)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}

	report, err := buildCrashReport(f, info.Size(), "41", "gen-long")
	if err != nil {
		t.Fatal(err)
	}
	if len(report) > maxCrashReportBytes {
		t.Fatalf("report size = %d, exceeds %d", len(report), maxCrashReportBytes)
	}
	out := string(report)
	if !strings.HasPrefix(out, "nocx-helper crash pid=41 generation=gen-long\npanic: single-line-head-reason ") {
		t.Fatalf("missing head in single-line bounded report:\n%.200s", out)
	}
	if !strings.Contains(out, crashTruncation) {
		t.Fatal("missing truncation marker in bounded report")
	}
	if !strings.HasSuffix(out, "single-line-tail-marker") {
		t.Fatal("missing tail marker in bounded report")
	}
}

func TestNormalExitRemovesOnlyOwnEmptyStagingFileAndLeavesReportAlone(t *testing.T) {
	home := t.TempDir()
	path := crashLogPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const prior = "nocx-helper crash pid=99 generation=gen-prior\npanic: prior\n"
	if err := os.WriteFile(path, []byte(prior), 0o600); err != nil {
		t.Fatal(err)
	}
	beforeInfo := assertPrivateLog(t, path)

	ctx, _ := logtest.New(t)
	reporter := startCrashReporting(ctx, home, "gen-normal")
	if reporter == nil {
		t.Fatal("expected crash reporter")
	}
	if staged := listStagingFiles(t, home); len(staged) != 1 || staged[0].Size() != 0 {
		t.Fatalf("expected 1 empty staging file while live, got %d", len(staged))
	}
	reporter.close(ctx)

	if staged := listStagingFiles(t, home); len(staged) != 0 {
		t.Fatalf("normal exit left %d staging file(s)", len(staged))
	}
	afterInfo := assertPrivateLog(t, path)
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("normal exit replaced the existing crash report inode")
	}
	if got := readServeLog(t, path); got != prior {
		t.Fatalf("normal exit altered prior crash report: %q", got)
	}
}

func TestParallelGenerationsPreserveLiveStagingAndRecoverEachInTurn(t *testing.T) {
	home := t.TempDir()
	cmdA, releaseA := startCrashFixture(t, home, "panic-gen-a", "gen-alpha")
	pidA := cmdA.Process.Pid
	cmdB, releaseB := startCrashFixture(t, home, "panic-gen-b", "gen-beta")
	pidB := cmdB.Process.Pid

	if staged := listStagingFiles(t, home); len(staged) != 2 {
		t.Fatalf("expected 2 live staging files, got %d", len(staged))
	}

	// Starting another generation while both are alive skips both locked files.
	ctx, _ := logtest.New(t)
	probe := startCrashReporting(ctx, home, "gen-probe")
	if probe == nil {
		t.Fatal("probe startup failed")
	}
	probe.close(ctx)
	if _, err := os.Stat(crashLogPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probe created crash report while live helpers stayed healthy: %v", err)
	}
	if staged := listStagingFiles(t, home); len(staged) != 2 {
		t.Fatalf("probe touched live generations' staging files: count = %d", len(staged))
	}

	// Crash A while B stays alive.
	releaseA()
	waitForRuntimeExit(t, cmdA)

	rC := startCrashReporting(ctx, home, "gen-gamma")
	if rC == nil {
		t.Fatal("recovery startup C failed")
	}
	outA := readServeLog(t, crashLogPath(home))
	if !strings.Contains(outA, fmt.Sprintf("nocx-helper crash pid=%d generation=gen-alpha\n", pidA)) ||
		!strings.Contains(outA, "panic-from-gen-a") {
		t.Fatalf("report A missing expected crash details:\n%s", outA)
	}
	// While C is live, both B's and C's staging files stay present; A's was consumed.
	if staged := listStagingFiles(t, home); len(staged) != 2 {
		t.Fatalf("expected 2 live staging files (B and C) after recovering A, got %d", len(staged))
	}
	rC.close(ctx)
	if staged := listStagingFiles(t, home); len(staged) != 1 {
		t.Fatalf("expected B's live staging file preserved after C exited, got %d", len(staged))
	}

	// Now crash B and verify its crash report is recovered on the next start.
	releaseB()
	waitForRuntimeExit(t, cmdB)

	rD := startCrashReporting(ctx, home, "gen-delta")
	if rD == nil {
		t.Fatal("recovery startup D failed")
	}
	rD.close(ctx)

	outB := readServeLog(t, crashLogPath(home))
	if !strings.Contains(outB, fmt.Sprintf("nocx-helper crash pid=%d generation=gen-beta\n", pidB)) ||
		!strings.Contains(outB, "panic-from-gen-b") {
		t.Fatalf("report B missing expected crash details:\n%s", outB)
	}
	if staged := listStagingFiles(t, home); len(staged) != 0 {
		t.Fatalf("expected all staging files cleaned after B recovery, got %d", len(staged))
	}
}

func TestCrashRecoverySelectsFreshestAndCleansOlderTails(t *testing.T) {
	home := t.TempDir()
	dir := crashStagingDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	olderName := fmt.Sprintf("crash.%020d.101.%s.%s.staging", 1000, encodeStagingGeneration("gen-old"), "00000000000000000000000000000001")
	newerName := fmt.Sprintf("crash.%020d.102.%s.%s.staging", 2000, encodeStagingGeneration("gen-new"), "00000000000000000000000000000002")
	olderPath := filepath.Join(dir, olderName)
	newerPath := filepath.Join(dir, newerName)
	if err := os.WriteFile(olderPath, []byte("older crash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newerPath, []byte("newer crash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(1700000100, 0)
	newTime := time.Unix(1700000200, 0)
	if err := os.Chtimes(olderPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newerPath, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	// Non-owned entries (symlinks, foreign names) must be ignored and untouched.
	foreignPath := filepath.Join(dir, "keep-me.txt")
	if err := os.WriteFile(foreignPath, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(dir, fmt.Sprintf("crash.%020d.103.%s.%s.staging", 3000, encodeStagingGeneration("gen-sym"), "00000000000000000000000000000003"))
	if err := os.Symlink(foreignPath, symlinkPath); err != nil {
		t.Fatal(err)
	}

	ctx, _ := logtest.New(t)
	r1 := startCrashReporting(ctx, home, "gen-1")
	if r1 == nil {
		t.Fatal("startCrashReporting returned nil")
	}
	r1.close(ctx)

	out := readServeLog(t, crashLogPath(home))
	if !strings.Contains(out, "nocx-helper crash pid=102 generation=gen-new\nnewer crash\n") {
		t.Fatalf("did not pick freshest crash:\n%s", out)
	}
	if _, err := os.Stat(olderPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("older tail survived cleanup: %v", err)
	}
	if _, err := os.Stat(newerPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("consumed candidate survived cleanup: %v", err)
	}
	if got, err := os.ReadFile(foreignPath); err != nil || string(got) != "foreign" { //nolint:gosec // test fixture
		t.Fatalf("foreign file altered: %q, %v", got, err)
	}
	if _, err := os.Lstat(symlinkPath); err != nil {
		t.Fatalf("symlink entry was removed: %v", err)
	}

	// Subsequent start leaves the published report alone.
	if err := os.WriteFile(crashLogPath(home), []byte("pinned-report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r2 := startCrashReporting(ctx, home, "gen-2")
	r2.close(ctx)
	if got := readServeLog(t, crashLogPath(home)); got != "pinned-report\n" {
		t.Fatalf("subsequent start overwrote published report: %q", got)
	}
}

func TestCrashRecoveryPreservesFresherPublishedOverOlderUnlocked(t *testing.T) {
	t.Run("older locked during scan then unlocked later does not overwrite newer published", func(t *testing.T) {
		home := t.TempDir()
		dir := crashStagingDir(home)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		olderName := fmt.Sprintf("crash.%020d.101.%s.%s.staging", 1000, encodeStagingGeneration("gen-a"), "00000000000000000000000000000011")
		newerName := fmt.Sprintf("crash.%020d.102.%s.%s.staging", 2000, encodeStagingGeneration("gen-b"), "00000000000000000000000000000012")
		olderPath := filepath.Join(dir, olderName)
		newerPath := filepath.Join(dir, newerName)

		if err := os.WriteFile(olderPath, []byte("older crash A\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(newerPath, []byte("newer crash B\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		olderTime := time.Unix(1700000100, 0)
		newerTime := time.Unix(1700000200, 0)
		if err := os.Chtimes(olderPath, olderTime, olderTime); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(newerPath, newerTime, newerTime); err != nil {
			t.Fatal(err)
		}

		// Hold an exclusive lock on A while B has already finished and exited.
		fA, err := os.OpenFile(olderPath, os.O_RDWR, 0) //nolint:gosec // test fixture
		if err != nil {
			t.Fatal(err)
		}
		locked := true
		t.Cleanup(func() {
			if locked {
				_ = fA.Close()
			}
		})
		if lockErr := flockNonBlocking(fA); lockErr != nil {
			t.Fatal(lockErr)
		}

		ctx, _ := logtest.New(t)
		r1 := startCrashReporting(ctx, home, "gen-scan-1")
		if r1 == nil {
			t.Fatal("first startCrashReporting returned nil")
		}
		r1.close(ctx)

		reportPath := crashLogPath(home)
		publishedInfo := assertPrivateLog(t, reportPath)
		if got := readServeLog(t, reportPath); got != "nocx-helper crash pid=102 generation=gen-b\nnewer crash B\n" {
			t.Fatalf("first scan published unexpected report:\n%s", got)
		}
		if _, err := os.Stat(newerPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("consumed B staging survived cleanup: %v", err)
		}
		if _, err := os.Stat(olderPath); err != nil {
			t.Fatalf("locked A staging disappeared during first scan: %v", err)
		}

		// Release A's lock without rewriting its stack; modTime remains olderTime.
		locked = false
		if err := fA.Close(); err != nil {
			t.Fatal(err)
		}
		if infoA, err := os.Stat(olderPath); err != nil || !infoA.ModTime().Equal(olderTime) {
			t.Fatalf("expected A modTime preserved (%v), got %v (err=%v)", olderTime, infoA.ModTime(), err)
		}

		r2 := startCrashReporting(ctx, home, "gen-scan-2")
		if r2 == nil {
			t.Fatal("second startCrashReporting returned nil")
		}
		r2.close(ctx)

		afterInfo := assertPrivateLog(t, reportPath)
		if !os.SameFile(publishedInfo, afterInfo) {
			t.Fatal("second scan replaced fresher published report B inode")
		}
		if got := readServeLog(t, reportPath); got != "nocx-helper crash pid=102 generation=gen-b\nnewer crash B\n" {
			t.Fatalf("second scan overwrote fresher report B:\n%s", got)
		}
		if _, err := os.Stat(olderPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("older leftover A was not cleaned up after being superseded: %v", err)
		}

		// Paired positive transition: a genuinely newer crash C still replaces B.
		freshestName := fmt.Sprintf("crash.%020d.103.%s.%s.staging", 3000, encodeStagingGeneration("gen-c"), "00000000000000000000000000000013")
		freshestPath := filepath.Join(dir, freshestName)
		if err := os.WriteFile(freshestPath, []byte("freshest crash C\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		freshestTime := time.Unix(1700000300, 0)
		if err := os.Chtimes(freshestPath, freshestTime, freshestTime); err != nil {
			t.Fatal(err)
		}
		r3 := startCrashReporting(ctx, home, "gen-scan-3")
		if r3 == nil {
			t.Fatal("third startCrashReporting returned nil")
		}
		r3.close(ctx)
		if got := readServeLog(t, reportPath); got != "nocx-helper crash pid=103 generation=gen-c\nfreshest crash C\n" {
			t.Fatalf("genuinely newer crash C did not replace B:\n%s", got)
		}
	})

	t.Run("same modTime uses staging filename tie-break against published report", func(t *testing.T) {
		home := t.TempDir()
		dir := crashStagingDir(home)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		sameTime := time.Unix(1700000500, 0)
		olderName := fmt.Sprintf("crash.%020d.101.%s.%s.staging", 1000, encodeStagingGeneration("gen-a"), "00000000000000000000000000000021")
		newerName := fmt.Sprintf("crash.%020d.102.%s.%s.staging", 2000, encodeStagingGeneration("gen-b"), "00000000000000000000000000000022")
		olderPath := filepath.Join(dir, olderName)
		newerPath := filepath.Join(dir, newerName)

		if err := os.WriteFile(olderPath, []byte("tie A\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(newerPath, []byte("tie B\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(olderPath, sameTime, sameTime); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(newerPath, sameTime, sameTime); err != nil {
			t.Fatal(err)
		}

		fA, err := os.OpenFile(olderPath, os.O_RDWR, 0) //nolint:gosec // test fixture
		if err != nil {
			t.Fatal(err)
		}
		locked := true
		t.Cleanup(func() {
			if locked {
				_ = fA.Close()
			}
		})
		if lockErr := flockNonBlocking(fA); lockErr != nil {
			t.Fatal(lockErr)
		}

		ctx, _ := logtest.New(t)
		r1 := startCrashReporting(ctx, home, "gen-tie-1")
		r1.close(ctx)

		locked = false
		_ = fA.Close()

		r2 := startCrashReporting(ctx, home, "gen-tie-2")
		r2.close(ctx)

		if got := readServeLog(t, crashLogPath(home)); got != "nocx-helper crash pid=102 generation=gen-b\ntie B\n" {
			t.Fatalf("tie-break failed to preserve B:\n%s", got)
		}
		if _, err := os.Stat(olderPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("older tie-break candidate survived cleanup: %v", err)
		}
	})

	t.Run("deleted or externally replaced report does not suppress candidate recovery", func(t *testing.T) {
		home := t.TempDir()
		dir := crashStagingDir(home)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		firstPath := filepath.Join(dir, fmt.Sprintf("crash.%020d.101.%s.%s.staging", 2000, encodeStagingGeneration("gen-b"), "00000000000000000000000000000031"))
		if err := os.WriteFile(firstPath, []byte("first crash\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(firstPath, time.Unix(1700000200, 0), time.Unix(1700000200, 0)); err != nil {
			t.Fatal(err)
		}
		ctx, _ := logtest.New(t)
		r1 := startCrashReporting(ctx, home, "gen-1")
		r1.close(ctx)

		reportPath := crashLogPath(home)
		if err := os.Remove(reportPath); err != nil {
			t.Fatal(err)
		}
		olderPath := filepath.Join(dir, fmt.Sprintf("crash.%020d.102.%s.%s.staging", 1000, encodeStagingGeneration("gen-a"), "00000000000000000000000000000032"))
		if err := os.WriteFile(olderPath, []byte("after delete\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(olderPath, time.Unix(1700000100, 0), time.Unix(1700000100, 0)); err != nil {
			t.Fatal(err)
		}
		r2 := startCrashReporting(ctx, home, "gen-2")
		r2.close(ctx)
		if got := readServeLog(t, reportPath); got != "nocx-helper crash pid=102 generation=gen-a\nafter delete\n" {
			t.Fatalf("candidate after report deletion did not publish:\n%s", got)
		}

		// External overwrite (same or different content) is replaced by a new candidate.
		if err := os.WriteFile(reportPath, []byte("external stale\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		thirdPath := filepath.Join(dir, fmt.Sprintf("crash.%020d.103.%s.%s.staging", 500, encodeStagingGeneration("gen-c"), "00000000000000000000000000000033"))
		if err := os.WriteFile(thirdPath, []byte("after external replace\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(thirdPath, time.Unix(1700000050, 0), time.Unix(1700000050, 0)); err != nil {
			t.Fatal(err)
		}
		r3 := startCrashReporting(ctx, home, "gen-3")
		r3.close(ctx)
		if got := readServeLog(t, reportPath); got != "nocx-helper crash pid=103 generation=gen-c\nafter external replace\n" {
			t.Fatalf("candidate after external report replacement did not publish:\n%s", got)
		}
	})
}

func TestTrimIncompleteUTF8Start(t *testing.T) {
	// A 4-byte rune ('😀' = F0 9F 98 80) cut after byte 0 leaves 3 continuation
	// bytes at indices 0..2 before the next rune start at index 3 (utf8.UTFMax - 1).
	fourByte := []byte("😀ok")
	cutAfterFirst := fourByte[1:] // [9F 98 80 'o' 'k']
	got := trimIncompleteUTF8Start(cutAfterFirst)
	if string(got) != "ok" || !utf8.Valid(got) {
		t.Fatalf("trimIncompleteUTF8Start(%x) = %q (%x), want %q", cutAfterFirst, got, got, "ok")
	}
}

func TestCrashRecoveryFailedPublishPreservesReportAndCandidateThenRetries(t *testing.T) {
	home := t.TempDir()
	path := crashLogPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const prior = "nocx-helper crash pid=1 generation=prior\nprevious report\n"
	if err := os.WriteFile(path, []byte(prior), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := crashStagingDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	candName := fmt.Sprintf("crash.%020d.77.%s.%s.staging", 5000, encodeStagingGeneration("gen-pending"), "00000000000000000000000000000004")
	candPath := filepath.Join(dir, candName)
	if err := os.WriteFile(candPath, []byte("pending crash body\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Block the atomic temp path through the existing filesystem seam.
	tmp := path + ".tmp"
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "blocking-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, _ := logtest.New(t)
	r1 := startCrashReporting(ctx, home, "gen-attempt-1")
	if r1 == nil {
		t.Fatal("startCrashReporting returned nil")
	}
	r1.close(ctx)

	if !logtest.WaitFor(ctx, time.Second, func(r logtest.Record) bool {
		return r.Level == slog.LevelWarn
	}) {
		t.Fatal("expected failed publish warning through contextual logger")
	}
	if got := readServeLog(t, path); got != prior {
		t.Fatalf("failed publish mutated previous report: %q", got)
	}
	if _, err := os.Stat(candPath); err != nil {
		t.Fatalf("failed publish removed pending candidate: %v", err)
	}

	if err := os.RemoveAll(tmp); err != nil {
		t.Fatal(err)
	}
	r2 := startCrashReporting(ctx, home, "gen-attempt-2")
	if r2 == nil {
		t.Fatal("retry startCrashReporting returned nil")
	}
	r2.close(ctx)

	got := readServeLog(t, path)
	if !strings.Contains(got, "nocx-helper crash pid=77 generation=gen-pending\npending crash body\n") {
		t.Fatalf("retry did not publish pending candidate:\n%s", got)
	}
	if _, err := os.Stat(candPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("consumed candidate remained after successful retry: %v", err)
	}
}

func TestConcurrentStartupRecoveryDoesNotRaceStagingCreation(t *testing.T) {
	home := t.TempDir()
	const workers = 12
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ctx, _ := logtest.New(t)
			r := startCrashReporting(ctx, home, fmt.Sprintf("gen-%d", i))
			if r == nil {
				t.Errorf("worker %d failed to start crash reporting", i)
				return
			}
			r.close(ctx)
		}(i)
	}
	close(start)
	wg.Wait()

	if staged := listStagingFiles(t, home); len(staged) != 0 {
		t.Fatalf("concurrent startup/shutdown left %d staging files", len(staged))
	}
}

func TestBuiltHelperBinaryCrashLifecycleAndNoReceiver(t *testing.T) {
	binDir := t.TempDir()
	buildHelper := func(name, id string, tags ...string) string {
		bin := filepath.Join(binDir, name)
		args := []string{"build"}
		if len(tags) > 0 {
			args = append(args, "-tags="+strings.Join(tags, ","))
		}
		args = append(args, "-ldflags=-buildid="+id, "-o", bin, ".")
		out, err := exec.Command("go", args...).CombinedOutput() //nolint:gosec // fixed test build
		if err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
		return bin
	}
	binA := buildHelper("nocx-helper-a", "crash-bin-a")
	binB := buildHelper("nocx-helper-b", "crash-bin-b")
	binC := buildHelper("nocx-helper-c", "crash-bin-c")
	binPanic1 := buildHelper("nocx-helper-panic-1", "crash-bin-panic-1", "nocx_crash_test")
	binPanic2 := buildHelper("nocx-helper-panic-2", "crash-bin-panic-2", "nocx_crash_test")

	// Retired command must fail with usage error (exit 2).
	cmdRetire := exec.CommandContext(t.Context(), binA, "receive-crash-report", filepath.Join(binDir, "out"), "1", "gen") //nolint:gosec // built test binary
	if retireErr := cmdRetire.Run(); retireErr == nil {
		t.Fatal("retired receive-crash-report command succeeded")
	}

	// Keep the isolated home short so Unix socket paths stay within Darwin's 103-byte limit.
	home, err := os.MkdirTemp("", "ncxcrash-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("GOTRACEBACK", "all")

	// 1. Real crash -> restart -> report published, no crash receiver spawned.
	clientA1, pidA1 := startBuiltServe(t, binA, home)
	assertNoCrashReceiverChild(t, pidA1)
	if killErr := syscall.Kill(pidA1, syscall.SIGQUIT); killErr != nil {
		t.Fatal(killErr)
	}
	waittest.WaitFor(t, "crashed helper A1 to exit", func() bool {
		return len(builtServePIDs(t, binA)) == 0
	})
	_ = clientA1.Close()

	clientA2, pidA2 := startBuiltServe(t, binA, home)
	assertNoCrashReceiverChild(t, pidA2)
	reportA1 := readServeLog(t, crashLogPath(home))
	if !strings.Contains(reportA1, fmt.Sprintf("nocx-helper crash pid=%d ", pidA1)) ||
		!strings.Contains(reportA1, "SIGQUIT: quit") {
		t.Fatalf("built binary restart did not publish A1's SIGQUIT report:\n%s", reportA1)
	}

	// 2. Normal exit removes only its own empty staging file and keeps the prior report.
	_ = clientA2.Close()
	if killErr := syscall.Kill(pidA2, syscall.SIGTERM); killErr != nil {
		t.Fatal(killErr)
	}
	waittest.WaitFor(t, "helper A2 normal exit", func() bool {
		return len(builtServePIDs(t, binA)) == 0
	})
	if got := readServeLog(t, crashLogPath(home)); got != reportA1 {
		t.Fatal("normal exit modified published report")
	}
	if staged := listStagingFiles(t, home); len(staged) != 0 {
		t.Fatalf("expected no staging files after normal exit, got %d", len(staged))
	}

	// 3. Parallel generations A and B: crash A while B stays live, start C to recover A without touching B.
	clientA3, pidA3 := startBuiltServe(t, binA, home)
	defer func() { _ = clientA3.Close() }()
	clientB, pidB := startBuiltServe(t, binB, home)
	defer func() { _ = clientB.Close() }()
	assertNoCrashReceiverChild(t, pidB)

	if killErr := syscall.Kill(pidA3, syscall.SIGQUIT); killErr != nil {
		t.Fatal(killErr)
	}
	waittest.WaitFor(t, "crashed helper A3 to exit", func() bool {
		return len(builtServePIDs(t, binA)) == 0
	})
	_ = clientA3.Close()

	clientC1, pidC1 := startBuiltServe(t, binC, home)
	assertNoCrashReceiverChild(t, pidC1)
	reportA3 := readServeLog(t, crashLogPath(home))
	if !strings.Contains(reportA3, fmt.Sprintf("nocx-helper crash pid=%d ", pidA3)) ||
		!strings.Contains(reportA3, "SIGQUIT: quit") {
		t.Fatalf("built binary C did not publish A3's SIGQUIT report:\n%s", reportA3)
	}
	// Both B and C1 remain live, so 2 staging files must exist.
	if staged := listStagingFiles(t, home); len(staged) != 2 {
		t.Fatalf("expected 2 live staging files (B and C1), got %d", len(staged))
	}

	// Stop C1 cleanly, then crash B and exercise failed publish + retry with C.
	_ = clientC1.Close()
	if killErr := syscall.Kill(pidC1, syscall.SIGTERM); killErr != nil {
		t.Fatal(killErr)
	}
	waittest.WaitFor(t, "helper C1 normal exit", func() bool {
		return len(builtServePIDs(t, binC)) == 0
	})

	if killErr := syscall.Kill(pidB, syscall.SIGQUIT); killErr != nil {
		t.Fatal(killErr)
	}
	waittest.WaitFor(t, "crashed helper B to exit", func() bool {
		return len(builtServePIDs(t, binB)) == 0
	})
	_ = clientB.Close()

	tmpBlock := crashLogPath(home) + ".tmp"
	if mkErr := os.Mkdir(tmpBlock, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if wrErr := os.WriteFile(filepath.Join(tmpBlock, "blocking"), nil, 0o600); wrErr != nil {
		t.Fatal(wrErr)
	}
	clientC2, pidC2 := startBuiltServe(t, binC, home)
	if got := readServeLog(t, crashLogPath(home)); got != reportA3 {
		t.Fatal("failed publish changed prior report on built binary")
	}
	if staged := listStagingFiles(t, home); len(staged) != 2 {
		t.Fatalf("expected failed publish to preserve B's candidate beside live C2, got %d", len(staged))
	}
	_ = clientC2.Close()
	if killErr := syscall.Kill(pidC2, syscall.SIGTERM); killErr != nil {
		t.Fatal(killErr)
	}
	waittest.WaitFor(t, "helper C2 normal exit", func() bool {
		return len(builtServePIDs(t, binC)) == 0
	})

	if rmErr := os.RemoveAll(tmpBlock); rmErr != nil {
		t.Fatal(rmErr)
	}
	clientC3, pidC3 := startBuiltServe(t, binC, home)
	defer func() { _ = clientC3.Close() }()
	assertNoCrashReceiverChild(t, pidC3)
	reportB := readServeLog(t, crashLogPath(home))
	if !strings.Contains(reportB, fmt.Sprintf("nocx-helper crash pid=%d ", pidB)) ||
		!strings.Contains(reportB, "SIGQUIT: quit") {
		t.Fatalf("retry on built binary C did not publish B's SIGQUIT report:\n%s", reportB)
	}
	if staged := listStagingFiles(t, home); len(staged) != 1 {
		t.Fatalf("expected only live C3 staging file remaining, got %d", len(staged))
	}

	// 4. Real panic followed by a distinct oversized (>1 MiB) panic through built serve.
	t.Run("real panic and oversized replacement through built serve", func(t *testing.T) {
		panicHome, mkErr := os.MkdirTemp("", "ncxpanic-")
		if mkErr != nil {
			t.Fatal(mkErr)
		}
		t.Cleanup(func() { _ = os.RemoveAll(panicHome) })
		t.Setenv("HOME", panicHome)

		genPanic1, err := hashFile(binPanic1)
		if err != nil {
			t.Fatal(err)
		}
		genPanic2, err := hashFile(binPanic2)
		if err != nil {
			t.Fatal(err)
		}

		runBuiltServePanic := func(bin, mode string) int {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, endpoint.ServeCommand) //nolint:gosec // built test binary
			cmd.Env = append(os.Environ(),
				"HOME="+panicHome,
				"GOTRACEBACK=all",
				"NOCX_HELPER_TEST_CRASH="+mode,
			)
			if startErr := cmd.Start(); startErr != nil {
				t.Fatalf("start %s (%s): %v", bin, mode, startErr)
			}
			pid := cmd.Process.Pid
			waitForRuntimeExit(t, cmd)
			return pid
		}

		pidPanic1 := runBuiltServePanic(binPanic1, "panic-first")
		if _, statErr := os.Stat(crashLogPath(panicHome)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("crash report published before restart: %v", statErr)
		}
		staged1 := listStagingFiles(t, panicHome)
		if len(staged1) != 1 || staged1[0].Size() == 0 {
			t.Fatalf("expected 1 non-empty staging file after first built panic, got %d", len(staged1))
		}

		clientR1, pidR1 := startBuiltServe(t, binA, panicHome)
		assertNoCrashReceiverChild(t, pidR1)
		reportPath := crashLogPath(panicHome)
		info1 := assertPrivateLog(t, reportPath)
		if info1.Size() > maxCrashReportBytes {
			t.Fatalf("first report size = %d, exceeds %d", info1.Size(), maxCrashReportBytes)
		}
		report1 := readServeLog(t, reportPath)
		for _, want := range []string{
			fmt.Sprintf("nocx-helper crash pid=%d generation=%s\n", pidPanic1, genPanic1),
			"panic: built-helper-first-panic",
			"goroutine ",
		} {
			if !strings.Contains(report1, want) {
				t.Fatalf("first built panic report missing %q:\n%s", want, report1)
			}
		}

		_ = clientR1.Close()
		if killErr := syscall.Kill(pidR1, syscall.SIGTERM); killErr != nil {
			t.Fatal(killErr)
		}
		waittest.WaitFor(t, "recovery helper R1 exit", func() bool {
			return len(builtServePIDs(t, binA)) == 0
		})
		if rem := listStagingFiles(t, panicHome); len(rem) != 0 {
			t.Fatalf("expected clean staging dir after R1 normal exit, got %d", len(rem))
		}

		// Repeat with a distinct panic whose raw stack exceeds 1 MiB.
		pidPanic2 := runBuiltServePanic(binPanic2, "oversized")
		staged2 := listStagingFiles(t, panicHome)
		if len(staged2) != 1 {
			t.Fatalf("expected 1 staging file after oversized built panic, got %d", len(staged2))
		}
		if staged2[0].Size() <= maxCrashReportBytes {
			t.Fatalf("raw built staging size = %d, want > %d", staged2[0].Size(), maxCrashReportBytes)
		}

		clientR2, pidR2 := startBuiltServe(t, binB, panicHome)
		assertNoCrashReceiverChild(t, pidR2)
		info2 := assertPrivateLog(t, reportPath)
		if info2.Size() > maxCrashReportBytes {
			t.Fatalf("published oversized report size = %d, exceeds %d", info2.Size(), maxCrashReportBytes)
		}
		entries, readDirErr := os.ReadDir(filepath.Dir(reportPath))
		if readDirErr != nil {
			t.Fatal(readDirErr)
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.Contains(name, "crash") && name != "helper.crash.log" && name != "helper.crash.log.lock" && name != crashStagingDirName {
				t.Fatalf("unexpected extra crash artifact in helper dir: %s", name)
			}
		}
		report2 := readServeLog(t, reportPath)
		wantPrefix := fmt.Sprintf("nocx-helper crash pid=%d generation=%s\n", pidPanic2, genPanic2)
		if !strings.HasPrefix(report2, wantPrefix) {
			t.Fatalf("second built panic report missing header %q:\n%.200s", wantPrefix, report2)
		}
		for _, want := range []string{
			"panic: built-helper-oversized-head",
			crashTruncation,
			"built-helper-oversized-tail",
			"goroutine ",
		} {
			if !strings.Contains(report2, want) {
				t.Fatalf("second built panic report missing %q", want)
			}
		}
		if strings.Contains(report2, "built-helper-first-panic") || strings.Contains(report2, genPanic1) {
			t.Fatal("second built panic report still retains content from the first report")
		}
		if rem := listStagingFiles(t, panicHome); len(rem) != 1 || rem[0].Size() != 0 {
			t.Fatalf("expected only R2's empty live staging file after recovery, got %d", len(rem))
		}
		_ = clientR2.Close()
		if killErr := syscall.Kill(pidR2, syscall.SIGTERM); killErr != nil {
			t.Fatal(killErr)
		}
		waittest.WaitFor(t, "recovery helper R2 exit", func() bool {
			return len(builtServePIDs(t, binB)) == 0
		})
		if rem := listStagingFiles(t, panicHome); len(rem) != 0 {
			t.Fatalf("expected clean staging dir after R2 normal exit, got %d", len(rem))
		}
	})
}

func TestServeCrashFixture(t *testing.T) {
	home := os.Getenv("NOCX_CRASH_FIXTURE_DIR")
	if home == "" {
		return
	}
	mode := os.Getenv("NOCX_CRASH_FIXTURE_MODE")
	if mode == "rotate" {
		appendOversizedServeLog(t, ServeLogPath(home), "rotated by peer\n")
		_, file := openServeLog(home, "peer")
		if file == nil {
			t.Fatal("peer could not open the shared log")
		}
		defer func() { _ = file.Close() }()
		return
	}
	if mode == "legacy" {
		startLegacyCrashFixture(t, home)
		return
	}

	gen := os.Getenv("NOCX_CRASH_FIXTURE_GEN")
	if gen == "" {
		gen = "gen-fixture"
	}
	serveLog, file := openServeLog(home, gen)
	if file == nil {
		t.Fatal("helper could not open the shared log")
	}
	defer func() { _ = file.Close() }()
	ctx := nocxlog.WithLogger(t.Context(), nocxlog.NewSlogAdapter(serveLog))
	reporter := startCrashReporting(ctx, home, gen)
	if reporter == nil {
		t.Fatal("helper could not start crash reporting")
	}
	crashFixtureReady(t)
	switch mode {
	case "panic-first":
		panic("first-crash-reason")
	case "oversized":
		panic("oversized-head-reason\n" + strings.Repeat("middle-frame-line\n", 120000) + "\noversized-tail-marker")
	case "panic-gen-a":
		panic("panic-from-gen-a")
	case "panic-gen-b":
		panic("panic-from-gen-b")
	default:
		panic("intentional helper crash")
	}
}

func startLegacyCrashFixture(t *testing.T, home string) {
	t.Helper()
	path := ServeLogPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // temporary test log
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fd.Close() }()
	if err := debug.SetCrashOutput(fd, debug.CrashOptions{}); err != nil {
		t.Fatal(err)
	}
	crashFixtureReady(t)
	if _, err := fd.WriteString("old helper wrote after rotation\n"); err != nil {
		t.Fatal(err)
	}
	panic("intentional helper crash")
}

func crashFixtureReady(t *testing.T) {
	t.Helper()
	if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
		t.Fatal(err)
	}
	var gate [1]byte
	if _, err := io.ReadFull(os.Stdin, gate[:]); err != nil {
		t.Fatal(err)
	}
}

func newCrashFixture(t *testing.T, home, mode, gen string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestServeCrashFixture$") //nolint:gosec // test binary itself
	cmd.Env = append(os.Environ(),
		"NOCX_CRASH_FIXTURE_DIR="+home,
		"NOCX_CRASH_FIXTURE_MODE="+mode,
		"NOCX_CRASH_FIXTURE_GEN="+gen,
		"NOCX_LOG_LEVEL=info",
		"GOTRACEBACK=single",
	)
	return cmd
}

func startCrashFixture(t *testing.T, home, mode, gen string) (*exec.Cmd, func()) {
	t.Helper()
	cmd := newCrashFixture(t, home, mode, gen)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close() })
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if startErr := cmd.Start(); startErr != nil {
		t.Fatal(startErr)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	ready, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(ready) != "ready" {
		t.Fatalf("helper did not register crash output: %q (%v)", ready, err)
	}
	release := func() {
		t.Helper()
		if _, err := io.WriteString(in, "x"); err != nil {
			t.Fatal(err)
		}
	}
	return cmd, release
}

func rotateServeLogInPeer(t *testing.T, home string) {
	t.Helper()
	path := ServeLogPath(home)
	before := assertPrivateLog(t, path)
	if out, err := newCrashFixture(t, home, "rotate", "peer").CombinedOutput(); err != nil {
		t.Fatalf("peer rotation: %v\n%s", err, out)
	}
	assertTrimmedServeLog(t, path, "rotated by peer\n")
	if os.SameFile(before, assertPrivateLog(t, path)) {
		t.Fatal("the peer did not replace the log inode")
	}
}

func waitForRuntimeExit(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	err := cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("helper did not exit through the Go runtime: %v", err)
	}
}

func listStagingFiles(t *testing.T, home string) []os.FileInfo {
	t.Helper()
	dir := crashStagingDir(home)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []os.FileInfo
	for _, e := range entries {
		if _, _, ok := parseCrashStagingName(e.Name()); !ok {
			continue
		}
		info := assertPrivateLog(t, filepath.Join(dir, e.Name()))
		out = append(out, info)
	}
	return out
}

func encodeStagingGeneration(gen string) string {
	if len(gen) > 128 {
		gen = gen[:128]
	}
	return base64.RawURLEncoding.EncodeToString([]byte(gen))
}

func startBuiltServe(t *testing.T, bin, home string) (io.Closer, int) {
	t.Helper()
	hash, err := hashFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client, err := helperlocal.Open(ctx, helperlocal.Config{
		Dir:        endpoint.Dir(home),
		Generation: proto.GenerationID(hash),
		Binary:     bin,
		Log:        logtest.Slog(t),
	})
	if err != nil {
		helperLog, _ := os.ReadFile(ServeLogPath(home))
		t.Fatalf("start and connect to built serve %s: %v\nhelper.log:\n%s", bin, err, helperLog)
	}
	t.Cleanup(func() {
		_ = client.Close()
		for _, pid := range builtServePIDs(t, bin) {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
		waittest.WaitFor(t, "built serve cleanup exit", func() bool {
			return len(builtServePIDs(t, bin)) == 0
		})
	})
	var pid int
	waittest.WaitFor(t, "built serve pid and locked staging file", func() bool {
		pids := builtServePIDs(t, bin)
		if len(pids) != 1 {
			return false
		}
		pid = pids[0]
		return hasLockedStagingForPID(home, pid)
	})
	return client, pid
}

func builtServePIDs(t *testing.T, bin string) []int {
	t.Helper()
	pattern := "^" + regexp.QuoteMeta(bin) + " " + endpoint.ServeCommand + "$"
	out, err := exec.Command("pgrep", "-f", pattern).Output() //nolint:gosec // test-owned binary path
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil
		}
		t.Fatalf("look up built serve %s: %v", bin, err)
	}
	var pids []int
	for _, field := range strings.Fields(string(out)) {
		pid, convErr := strconv.Atoi(field)
		if convErr != nil || pid <= 0 {
			t.Fatalf("invalid PID %q for %s", field, bin)
		}
		pids = append(pids, pid)
	}
	return pids
}

func hasLockedStagingForPID(home string, pid int) bool {
	dir := crashStagingDir(home)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	wantPID := strconv.Itoa(pid)
	for _, e := range entries {
		parsedPID, _, ok := parseCrashStagingName(e.Name())
		if !ok || parsedPID != wantPID {
			continue
		}
		f, openErr := os.OpenFile(filepath.Join(dir, e.Name()), os.O_RDWR, 0) //nolint:gosec // test home
		if openErr != nil {
			continue
		}
		lockErr := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		_ = f.Close()
		if errors.Is(lockErr, unix.EWOULDBLOCK) {
			return true
		}
	}
	return false
}

func assertNoCrashReceiverChild(t *testing.T, daemon int) {
	t.Helper()
	out, err := exec.Command("pgrep", "-P", strconv.Itoa(daemon), "-f", "receive-crash-report").Output() //nolint:gosec // test-owned daemon
	if err == nil {
		t.Fatalf("unexpected crash receiver child for daemon %d: %s", daemon, out)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("check crash receiver children for daemon %d: %v", daemon, err)
	}
}
