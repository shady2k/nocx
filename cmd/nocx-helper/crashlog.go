package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"syscall"
	"time"

	nocxlog "github.com/shady2k/nocx/internal/log"
	"golang.org/x/sys/unix"
)

const (
	crashReceiverCommand = "receive-crash-report"
	maxCrashReportBytes  = 1 << 20
	crashTruncation      = "\n[nocx-helper crash report truncated]\n"
	crashReceiverGrace   = time.Second
	crashReceiverReap    = time.Second
)

func crashLogPath(home string) string {
	return filepath.Join(filepath.Dir(ServeLogPath(home)), "helper.crash.log")
}

type crashReceiver struct {
	process *os.Process
	done    chan struct{}
}

func startCrashReceiver(ctx context.Context, exe, home, generation string) *crashReceiver {
	path := crashLogPath(home)
	receiver, err := launchCrashReceiver(ctx, exe, path, generation)
	if err != nil {
		nocxlog.From(ctx).Warn("helper crash output stays on stderr only", "path", path, "err", err)
	}
	return receiver
}

func launchCrashReceiver(ctx context.Context, exe, path, generation string) (*crashReceiver, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()

	fd := int(writer.Fd())
	if err := debug.SetCrashOutput(writer, debug.CrashOptions{}); err != nil {
		return nil, err
	}
	// SetCrashOutput calls Fd as it duplicates the write end. Set nonblocking
	// on the shared open file description afterwards, so a stalled reader
	// cannot block the runtime while it is trying to exit.
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		return nil, err
	}

	// The receiver gets only the read end. Its own process group lets it
	// finish a report even if a signal was sent to the daemon's whole group.
	// #nosec G204 -- re-exec the running helper with its own diagnostics arguments.
	cmd := exec.Command(exe, crashReceiverCommand, path, strconv.Itoa(os.Getpid()), generation)
	cmd.Stdin, cmd.Stderr = reader, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		return nil, err
	}

	receiver := &crashReceiver{process: cmd.Process, done: make(chan struct{})}
	go func() {
		defer close(receiver.done)
		if err := cmd.Wait(); err != nil {
			nocxlog.From(ctx).Warn("helper crash receiver exited with an error", "path", path, "err", err)
		}
	}()
	return receiver, nil
}

func (r *crashReceiver) stop(ctx context.Context) {
	if r == nil {
		return
	}
	_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
	timer := time.NewTimer(crashReceiverGrace)
	defer timer.Stop()
	select {
	case <-r.done:
		return
	case <-timer.C:
	}

	killErr := r.process.Kill()
	switch {
	case killErr == nil:
		nocxlog.From(ctx).Warn("helper crash receiver did not exit after EOF", "pid", r.process.Pid)
	case !errors.Is(killErr, os.ErrProcessDone):
		nocxlog.From(ctx).Warn("helper crash receiver could not be killed", "pid", r.process.Pid, "err", killErr)
	}
	// Give Wait time to reap the receiver and finish reporting before the
	// caller closes the log. Even a failed kill has a bounded shutdown path.
	timer.Reset(crashReceiverReap)
	select {
	case <-r.done:
	case <-timer.C:
		nocxlog.From(ctx).Warn("helper crash receiver was not reaped before shutdown", "pid", r.process.Pid)
	}
}

func receiveCrashReport(src io.Reader, path, pid, generation string) error {
	// An idle receiver needs no report buffer. EOF before the first byte
	// means an orderly shutdown and leaves any previous report alone.
	var first [1]byte
	if _, err := io.ReadFull(src, first[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}

	report := make([]byte, maxCrashReportBytes)
	prefix := fmt.Appendf(report[:0], "nocx-helper crash pid=%.20s generation=%.128s\n", pid, generation)
	prefix = append(prefix, first[0])
	n, err := io.ReadFull(src, report[len(prefix):len(report)-len(crashTruncation)])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return err
	}
	report = report[:len(prefix)+n]
	// Drain until the runtime closes its fd, even when the report is full.
	// Disk operations happen after EOF and never hold up the pipe reader.
	discarded, err := io.Copy(io.Discard, src)
	if err != nil {
		return err
	}
	if discarded > 0 {
		report = append(report, crashTruncation...)
	}
	return publishCrashReport(path, report)
}

func publishCrashReport(path string, report []byte) error {
	// Use a separate lock inode, because the report is replaced on publication.
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600) // #nosec G304 -- fixed crash log path.
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if lockErr := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); lockErr != nil {
		return lockErr
	}

	tmp := path + ".tmp"
	if removeErr := os.Remove(tmp); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return removeErr
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // #nosec G304 -- fixed name under the helper directory.
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	_, writeErr := f.Write(report)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
