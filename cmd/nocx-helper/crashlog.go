package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/shady2k/nocx/internal/fsatomic"
	nocxlog "github.com/shady2k/nocx/internal/log"
	"golang.org/x/sys/unix"
)

const (
	maxCrashReportBytes = 1 << 20
	crashTruncation     = "\n[nocx-helper crash report truncated]\n"
	crashStagingDirName = "crash-staging"
	crashStagingPrefix  = "crash."
	crashStagingSuffix  = ".staging"
	crashInitPrefix     = ".init."
	maxCrashGenBytes    = 128
	maxCrashPIDBytes    = 20
)

func crashLogPath(home string) string {
	return filepath.Join(filepath.Dir(ServeLogPath(home)), "helper.crash.log")
}

func crashStagingDir(home string) string {
	return filepath.Join(filepath.Dir(ServeLogPath(home)), crashStagingDirName)
}

type crashReporter struct {
	stagingFile *os.File
	stagingPath string
}

type crashCandidate struct {
	name    string
	path    string
	file    *os.File
	size    int64
	modTime time.Time
	pid     string
	gen     string
}

func startCrashReporting(ctx context.Context, home, generation string) *crashReporter {
	stagingFile, stagingPath, err := openCrashStaging(home, os.Getpid(), generation)
	if err != nil {
		nocxlog.From(ctx).Warn("helper crash output stays on stderr only", "path", crashLogPath(home), "err", err)
	}
	recoverCrashReports(ctx, home)
	if stagingFile == nil {
		return nil
	}
	return &crashReporter{
		stagingFile: stagingFile,
		stagingPath: stagingPath,
	}
}

func (r *crashReporter) close(ctx context.Context) {
	if r == nil || r.stagingFile == nil {
		return
	}
	// Disable Go's duplicated crash descriptor before checking or deleting the
	// empty staging file while this process still holds its exclusive lock.
	_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
	if info, err := r.stagingFile.Stat(); err == nil && info.Size() == 0 {
		if rmErr := os.Remove(r.stagingPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			nocxlog.From(ctx).Warn("remove helper crash staging file", "path", r.stagingPath, "err", rmErr)
		}
	}
	if err := r.stagingFile.Close(); err != nil {
		nocxlog.From(ctx).Warn("close helper crash staging file", "path", r.stagingPath, "err", err)
	}
	r.stagingFile = nil
}

func openCrashStaging(home string, pid int, generation string) (*os.File, string, error) {
	dir := crashStagingDir(home)
	if err := ensurePrivateCrashDir(dir); err != nil {
		return nil, "", err
	}
	nonce, err := randomID()
	if err != nil {
		return nil, "", err
	}
	initPath := filepath.Join(dir, crashInitPrefix+nonce)
	// #nosec G304 -- private staging file created exclusively in helper directory.
	f, err := os.OpenFile(initPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, "", err
	}
	if err := flockNonBlocking(f); err != nil {
		_ = f.Close()
		_ = os.Remove(initPath)
		return nil, "", err
	}
	stagingName := formatCrashStagingName(time.Now().UTC().UnixNano(), pid, generation, nonce)
	stagingPath := filepath.Join(dir, stagingName)
	// Hold the exclusive lock before the entry becomes visible to scans so a
	// concurrent startup cannot mistake a brand-new file for an exited run.
	if err := fsatomic.RenameNoReplace(initPath, stagingPath); err != nil {
		_ = f.Close()
		_ = os.Remove(initPath)
		return nil, "", err
	}
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		_ = os.Remove(stagingPath)
		_ = f.Close()
		return nil, "", err
	}
	return f, stagingPath, nil
}

func recoverCrashReports(ctx context.Context, home string) {
	reportPath := crashLogPath(home)
	if err := ensurePrivateCrashDir(filepath.Dir(reportPath)); err != nil {
		nocxlog.From(ctx).Warn("helper crash directory unavailable", "path", reportPath, "err", err)
		return
	}
	// Serialize startup recovery across concurrent helpers under a separate lock
	// inode rather than the report file that atomic rename replaces.
	pubLock, err := fsatomic.LockExclusive(reportPath + ".lock")
	if err != nil {
		nocxlog.From(ctx).Warn("helper crash publication lock unavailable", "path", reportPath, "err", err)
		return
	}
	defer func() { _ = pubLock.Close() }()

	dir := crashStagingDir(home)
	dirInfo, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		nocxlog.From(ctx).Warn("inspect helper crash staging directory", "path", dir, "err", err)
		return
	}
	if !dirInfo.IsDir() || !ownedByCurrentAccount(dirInfo) {
		nocxlog.From(ctx).Warn("skip non-owned helper crash staging directory", "path", dir)
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		nocxlog.From(ctx).Warn("read helper crash staging directory", "path", dir, "err", err)
		return
	}

	var held []*os.File
	defer func() {
		for _, f := range held {
			_ = f.Close()
		}
	}()

	var nonempty, empty []crashCandidate
	for _, entry := range entries {
		pid, gen, ok := parseCrashStagingName(entry.Name())
		if !ok {
			continue
		}
		entryPath := filepath.Join(dir, entry.Name())
		linfo, lerr := os.Lstat(entryPath)
		if lerr != nil {
			if !errors.Is(lerr, os.ErrNotExist) {
				nocxlog.From(ctx).Warn("stat helper crash staging file", "path", entryPath, "err", lerr)
			}
			continue
		}
		if !isOwnedPrivateRegular(linfo) {
			continue
		}
		fd, oerr := unix.Open(entryPath, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if oerr != nil {
			if !errors.Is(oerr, unix.ENOENT) {
				nocxlog.From(ctx).Warn("open helper crash staging file", "path", entryPath, "err", oerr)
			}
			continue
		}
		f := os.NewFile(uintptr(fd), entryPath)
		if lockErr := flockNonBlocking(f); lockErr != nil {
			_ = f.Close()
			if !errors.Is(lockErr, unix.EWOULDBLOCK) {
				nocxlog.From(ctx).Warn("lock helper crash staging file", "path", entryPath, "err", lockErr)
			}
			continue
		}
		held = append(held, f)

		finfo, ferr := f.Stat()
		diskInfo, derr := os.Lstat(entryPath)
		if ferr != nil || derr != nil || !os.SameFile(finfo, diskInfo) || !isOwnedPrivateRegular(finfo) {
			continue
		}
		cand := crashCandidate{
			name:    entry.Name(),
			path:    entryPath,
			file:    f,
			size:    finfo.Size(),
			modTime: finfo.ModTime(),
			pid:     pid,
			gen:     gen,
		}
		if cand.size > 0 {
			nonempty = append(nonempty, cand)
		} else {
			empty = append(empty, cand)
		}
	}

	if len(nonempty) == 0 {
		removeStagingCandidates(ctx, empty)
		return
	}

	winnerIdx := 0
	for i := 1; i < len(nonempty); i++ {
		if newerCrashCandidate(nonempty[i], nonempty[winnerIdx]) {
			winnerIdx = i
		}
	}
	winner := nonempty[winnerIdx]

	if published, hasPublished := readPublishedCrashOrder(pubLock, reportPath); hasPublished && !newerCrashCandidate(winner, published) {
		// All unlocked candidates are older than (or identical to) the already
		// published report; drop them along with empty leftovers so a later
		// startup cannot resurrect an older leftover if the report is removed.
		removeStagingCandidates(ctx, empty)
		removeStagingCandidates(ctx, nonempty)
		return
	}

	report, err := buildCrashReport(winner.file, winner.size, winner.pid, winner.gen)
	if err != nil {
		nocxlog.From(ctx).Warn("read helper crash report candidate", "path", winner.path, "err", err)
		return
	}
	if err := writePublishedCrashReport(reportPath, report); err != nil {
		nocxlog.From(ctx).Warn("helper crash report could not be saved", "path", reportPath, "err", err)
		return
	}
	orderErr := writePublishedCrashOrder(pubLock, winner, report)
	if orderErr != nil {
		nocxlog.From(ctx).Warn("helper crash publication order could not be recorded", "path", reportPath+".lock", "err", orderErr)
	}

	// Remove empty leftovers and older nonempty tails before removing the winner
	// so an older file cannot survive partial cleanup and overwrite a newer report.
	removeStagingCandidates(ctx, empty)
	olderFailed := false
	for i, c := range nonempty {
		if i == winnerIdx {
			continue
		}
		if err := os.Remove(c.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			olderFailed = true
			nocxlog.From(ctx).Warn("remove older helper crash staging file", "path", c.path, "err", err)
		}
	}
	if !olderFailed && orderErr == nil {
		if err := os.Remove(winner.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			nocxlog.From(ctx).Warn("remove consumed helper crash staging file", "path", winner.path, "err", err)
		}
	}
}

func readPublishedCrashOrder(pubLock *os.File, reportPath string) (crashCandidate, bool) {
	info, err := os.Lstat(reportPath)
	if err != nil || !isOwnedPrivateRegular(info) {
		return crashCandidate{}, false
	}
	if _, seekErr := pubLock.Seek(0, io.SeekStart); seekErr != nil {
		return crashCandidate{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(pubLock, 1024))
	if err != nil {
		return crashCandidate{}, false
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 5 {
		return crashCandidate{}, false
	}
	sec, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return crashCandidate{}, false
	}
	nsec, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || nsec < 0 || nsec >= int64(time.Second) {
		return crashCandidate{}, false
	}
	name := fields[2]
	if _, _, ok := parseCrashStagingName(name); !ok {
		return crashCandidate{}, false
	}
	wantSize, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || wantSize < 0 || wantSize > maxCrashReportBytes || info.Size() != wantSize {
		return crashCandidate{}, false
	}
	wantSum, err := hex.DecodeString(fields[4])
	if err != nil || len(wantSum) != sha256.Size {
		return crashCandidate{}, false
	}
	fd, err := unix.Open(reportPath, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return crashCandidate{}, false
	}
	f := os.NewFile(uintptr(fd), reportPath)
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil || !os.SameFile(finfo, info) || finfo.Size() != wantSize {
		return crashCandidate{}, false
	}
	body, err := io.ReadAll(io.LimitReader(f, maxCrashReportBytes+1))
	if err != nil || int64(len(body)) != wantSize {
		return crashCandidate{}, false
	}
	sum := sha256.Sum256(body)
	if !bytes.Equal(sum[:], wantSum) {
		return crashCandidate{}, false
	}
	return crashCandidate{
		name:    name,
		modTime: time.Unix(sec, nsec),
	}, true
}

func writePublishedCrashOrder(pubLock *os.File, winner crashCandidate, report []byte) error {
	sum := sha256.Sum256(report)
	mod := winner.modTime.UTC()
	record := fmt.Sprintf("%d %d %s %d %x\n", mod.Unix(), mod.Nanosecond(), winner.name, len(report), sum)
	if _, err := pubLock.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := pubLock.Truncate(0); err != nil {
		return err
	}
	if _, err := pubLock.WriteString(record); err != nil {
		return err
	}
	return pubLock.Sync()
}

func removeStagingCandidates(ctx context.Context, list []crashCandidate) {
	for _, c := range list {
		if err := os.Remove(c.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			nocxlog.From(ctx).Warn("remove helper crash staging file", "path", c.path, "err", err)
		}
	}
}

func newerCrashCandidate(a, b crashCandidate) bool {
	if cmp := a.modTime.Compare(b.modTime); cmp != 0 {
		return cmp > 0
	}
	return a.name > b.name
}

func buildCrashReport(f *os.File, fileSize int64, pid, generation string) ([]byte, error) {
	header := fmt.Sprintf("nocx-helper crash pid=%.20s generation=%.128s\n",
		sanitizeHeaderField(pid, maxCrashPIDBytes),
		sanitizeHeaderField(generation, maxCrashGenBytes))
	bodyBudget := maxCrashReportBytes - len(header)
	if bodyBudget <= len(crashTruncation) {
		return []byte(header[:min(len(header), maxCrashReportBytes)]), nil
	}

	probeLimit := int64(bodyBudget) + 1
	if fileSize > probeLimit {
		probeLimit = int64(bodyBudget)
	}
	headProbe, err := io.ReadAll(io.NewSectionReader(f, 0, probeLimit))
	if err != nil {
		return nil, err
	}
	if int64(len(headProbe)) <= int64(bodyBudget) && fileSize <= int64(bodyBudget) {
		report := make([]byte, 0, len(header)+len(headProbe))
		report = append(report, header...)
		report = append(report, headProbe...)
		return report, nil
	}

	actualSize := fileSize
	if info, statErr := f.Stat(); statErr == nil && info.Size() > actualSize {
		actualSize = info.Size()
	}
	if int64(len(headProbe)) > actualSize {
		actualSize = int64(len(headProbe))
	}

	remaining := bodyBudget - len(crashTruncation)
	headCap := remaining / 2
	if headCap > len(headProbe) {
		headCap = len(headProbe)
	}
	head := trimCrashHead(headProbe[:headCap])

	tailCap := remaining - len(head)
	tailOffset := actualSize - int64(tailCap)
	if tailOffset < int64(len(head)) {
		tailOffset = int64(len(head))
		tailCap = int(actualSize - tailOffset)
	}
	var tail []byte
	if tailCap > 0 {
		buf := make([]byte, tailCap)
		n, rerr := io.ReadFull(io.NewSectionReader(f, tailOffset, int64(tailCap)), buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			return nil, rerr
		}
		tail = trimCrashTail(buf[:n])
	}

	report := make([]byte, 0, len(header)+len(head)+len(crashTruncation)+len(tail))
	report = append(report, header...)
	report = append(report, head...)
	report = append(report, crashTruncation...)
	report = append(report, tail...)
	return report, nil
}

func trimCrashHead(b []byte) []byte {
	if i := bytes.LastIndexByte(b, '\n'); i > len(b)/2 {
		return b[:i+1]
	}
	return trimIncompleteUTF8End(b)
}

func trimCrashTail(b []byte) []byte {
	if i := bytes.IndexByte(b, '\n'); i >= 0 && i < len(b)/2 && i+1 < len(b) {
		return b[i+1:]
	}
	return trimIncompleteUTF8Start(b)
}

func trimIncompleteUTF8End(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	cut := len(b)
	for n := 1; n <= utf8.UTFMax && n <= len(b); n++ {
		if utf8.RuneStart(b[len(b)-n]) {
			r, size := utf8.DecodeRune(b[len(b)-n:])
			if r == utf8.RuneError && size == 1 && n < utf8.UTFMax {
				cut = len(b) - n
			}
			break
		}
	}
	return b[:cut]
}

func trimIncompleteUTF8Start(b []byte) []byte {
	for i := 0; i < utf8.UTFMax && i < len(b); i++ {
		if utf8.RuneStart(b[i]) {
			return b[i:]
		}
	}
	return b
}

func writePublishedCrashReport(path string, report []byte) error {
	tmp := path + ".tmp"
	if removeErr := os.Remove(tmp); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return removeErr
	}
	// #nosec G304 -- fixed name under the helper directory.
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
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

func ensurePrivateCrashDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if !ownedByCurrentAccount(info) {
		return fmt.Errorf("%s belongs to another account", dir)
	}
	if info.Mode().Perm() != 0o700 {
		// #nosec G302 -- private directory mode 0700.
		return os.Chmod(dir, 0o700)
	}
	return nil
}

func isOwnedPrivateRegular(info fs.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm()&0o077 == 0 && ownedByCurrentAccount(info)
}

func ownedByCurrentAccount(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	return int(st.Uid) == os.Geteuid()
}

func flockNonBlocking(f *os.File) error {
	fd := int(f.Fd())
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func formatCrashStagingName(unixNano int64, pid int, generation, nonce string) string {
	if unixNano < 0 {
		unixNano = 0
	}
	gen := sanitizeHeaderField(generation, maxCrashGenBytes)
	if gen == "" {
		gen = "unknown"
	}
	encGen := base64.RawURLEncoding.EncodeToString([]byte(gen))
	return fmt.Sprintf("%s%020d.%d.%s.%s%s", crashStagingPrefix, unixNano, pid, encGen, nonce, crashStagingSuffix)
}

func parseCrashStagingName(name string) (pid, generation string, ok bool) {
	if !strings.HasPrefix(name, crashStagingPrefix) || !strings.HasSuffix(name, crashStagingSuffix) {
		return "", "", false
	}
	body := strings.TrimSuffix(strings.TrimPrefix(name, crashStagingPrefix), crashStagingSuffix)
	parts := strings.Split(body, ".")
	if len(parts) != 4 {
		return "", "", false
	}
	ts, pidStr, genB64, nonce := parts[0], parts[1], parts[2], parts[3]
	if len(ts) != 20 || !isASCIIDigits(ts) {
		return "", "", false
	}
	if len(pidStr) == 0 || len(pidStr) > maxCrashPIDBytes || !isASCIIDigits(pidStr) {
		return "", "", false
	}
	if genB64 == "" || len(nonce) != 32 || !isLowerHex(nonce) {
		return "", "", false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(genB64)
	if err != nil || len(decoded) == 0 || len(decoded) > maxCrashGenBytes {
		return "", "", false
	}
	gen := sanitizeHeaderField(string(decoded), maxCrashGenBytes)
	if gen == "" {
		return "", "", false
	}
	return pidStr, gen, true
}

func sanitizeHeaderField(s string, maxLen int) string {
	clean := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == 0 {
			return -1
		}
		return r
	}, s)
	if len(clean) > maxLen {
		clean = clean[:maxLen]
	}
	return clean
}

func isASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
