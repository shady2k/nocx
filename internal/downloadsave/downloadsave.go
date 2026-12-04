// Package downloadsave owns the window's prepared destinations and streams
// the coordinator's ticketed HTTP response straight to the chosen directory.
package downloadsave

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/shady2k/nocx/internal/fsatomic"
)

// The window answers with these catalogue codes rather than with prose: the
// renderer holds one message per code (frontend/src/files/download-flow.ts), so
// the code is named here ONCE and the error each refusal is carried on is built
// from it. A second spelling of "name-taken" would be a message nobody could
// find.
const (
	CodeNameTaken   = "name-taken"
	CodeDestination = "destination-unavailable"
	CodeCoordinator = "coordinator-unavailable"
	CodeTransfer    = "transfer-failed"
	CodeCancelled   = "cancelled"
)

// The refusals themselves, for errors.Is.
var (
	ErrNameTaken   = errors.New(CodeNameTaken)
	ErrDestination = errors.New(CodeDestination)
	ErrCoordinator = errors.New(CodeCoordinator)
	ErrTransfer    = errors.New(CodeTransfer)
	ErrCancelled   = errors.New(CodeCancelled)
)

const maxDestinations = 4

var ticketPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Backend is the loopback coordinator this window was told about by its
// discovery handshake (AD-8: the address comes from discovery, never from the
// renderer). A destination is pinned to the Backend it was prepared against,
// so a ticket cannot travel to a coordinator that replaced it: the new one
// never minted that ticket and would answer a refusal, which is the correct
// answer and not a retry.
type Backend struct {
	Address string
}

func (b Backend) valid() bool {
	host, port, err := net.SplitHostPort(b.Address)
	if err != nil || (host != "127.0.0.1" && host != "::1") {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n != 0
}

type Saved struct {
	Path    string `json:"path"`
	Warning string `json:"warning"`
}

// ReasonOf names a refusal as the code the window reports it by. The sentinels
// above carry those codes as their text on purpose: they are a closed set the
// renderer holds one message each for, so a sentence written here would be a
// second copy of a message the catalogue owns. Anything unrecognised is the
// transfer's own failure — the caller asked for a file and did not get it, and
// which line of this package refused is not the person's question.
func ReasonOf(err error) string {
	for _, refusal := range []struct {
		err  error
		code string
	}{
		{ErrNameTaken, CodeNameTaken},
		{ErrDestination, CodeDestination},
		{ErrCoordinator, CodeCoordinator},
		{ErrTransfer, CodeTransfer},
	} {
		if errors.Is(err, refusal.err) {
			return refusal.code
		}
	}
	return CodeTransfer
}

type destination struct {
	backend    Backend
	dir        *os.File
	temp       *os.File
	tempName   string
	targetBase string
	dirPath    string
}

func (d *destination) fd() int { return int(d.dir.Fd()) }

func (d *destination) close() {
	_ = d.temp.Close()
	_ = unix.Unlinkat(d.fd(), d.tempName, 0)
	_ = d.dir.Close()
}

// Destinations is owned by one window. The zero value is ready for use.
type Destinations struct {
	mu      sync.Mutex
	closed  bool
	pending map[string]*destination
	active  map[string]context.CancelFunc
	running sync.WaitGroup

	install func(int, string, int, string) error
	syncDir func(*os.File) error
}

// Prepare opens the chosen directory and reserves a private temporary in it.
// The early existence check is for feedback only; install arbitrates races.
func (s *Destinations) Prepare(target string, backend Backend) (string, error) {
	if !backend.valid() {
		return "", ErrCoordinator
	}
	base := filepath.Base(target)
	if !filepath.IsAbs(target) || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", ErrDestination
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.pending)+len(s.active) >= maxDestinations {
		return "", ErrDestination
	}

	dirPath := filepath.Dir(target)
	dirfd, err := unix.Open(dirPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", ErrDestination
	}
	id, tmp, err := createTemp(dirfd, base)
	if err != nil {
		_ = unix.Close(dirfd)
		return "", err
	}
	if s.pending == nil {
		s.pending = make(map[string]*destination)
	}
	s.pending[id] = &destination{
		backend: backend, dir: os.NewFile(uintptr(dirfd), dirPath),
		temp: os.NewFile(uintptr(tmp), "download temporary"), tempName: ".nocx-download-" + id, targetBase: base, dirPath: dirPath,
	}
	return id, nil
}

func createTemp(dirfd int, base string) (string, int, error) {
	var info unix.Stat_t
	if err := unix.Fstatat(dirfd, base, &info, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		return "", -1, ErrNameTaken
	} else if !errors.Is(err, unix.ENOENT) {
		return "", -1, ErrDestination
	}
	var random [16]byte
	_, _ = rand.Read(random[:])
	id := hex.EncodeToString(random[:])
	temp, err := unix.Openat(dirfd, ".nocx-download-"+id, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return "", -1, ErrDestination
	}
	return id, temp, nil
}

// Drop removes an unused destination. An already running save owns its own
// cleanup and can be stopped with Cancel.
func (s *Destinations) Drop(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.pending[id]; d != nil {
		delete(s.pending, id)
		d.close()
	}
}

func (s *Destinations) Cancel(transferID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel := s.active[transferID]; cancel != nil {
		cancel()
	}
}

func (s *Destinations) Close() {
	s.mu.Lock()
	s.closed = true
	for id, d := range s.pending {
		d.close()
		delete(s.pending, id)
	}
	for _, cancel := range s.active {
		cancel()
	}
	s.mu.Unlock()
	s.running.Wait()
}

// Save consumes a destination before it can start a GET. In particular an old
// destination cannot send its ticket to a newly discovered coordinator.
func (s *Destinations) Save(backend Backend, id, transferID, ticket string) (Saved, error) {
	s.mu.Lock()
	d := s.pending[id]
	if d == nil {
		s.mu.Unlock()
		return Saved{}, ErrDestination
	}
	delete(s.pending, id)
	if !backend.valid() || backend != d.backend {
		d.close()
		s.mu.Unlock()
		return Saved{}, ErrCoordinator
	}
	if transferID == "" || s.active[transferID] != nil || !ticketPattern.MatchString(ticket) {
		d.close()
		s.mu.Unlock()
		return Saved{}, ErrTransfer
	}
	ctx, cancel := context.WithCancel(context.Background())
	if s.active == nil {
		s.active = make(map[string]context.CancelFunc)
	}
	s.active[transferID] = cancel
	s.running.Add(1)
	s.mu.Unlock()
	defer func() {
		d.close()
		cancel()
		s.mu.Lock()
		delete(s.active, transferID)
		s.mu.Unlock()
		s.running.Done()
	}()

	if err := stream(ctx, d, ticket); err != nil {
		if ctx.Err() != nil {
			return Saved{}, ErrCancelled
		}
		return Saved{}, err
	}
	if err := s.installFile(ctx, d); err != nil {
		return Saved{}, err
	}
	result := Saved{Path: filepath.Join(d.dirPath, d.targetBase)}
	// Installation is the commit point. A failed directory sync does not
	// undo the file, and cancellation after this point must not report failure.
	syncDir := s.syncDir
	if syncDir == nil {
		syncDir = (*os.File).Sync
	}
	if err := syncDir(d.dir); err != nil {
		result.Warning = "durability"
	}
	return result, nil
}

func stream(ctx context.Context, d *destination, ticket string) error {
	u := url.URL{Scheme: "http", Host: d.backend.Address, Path: "/download/" + ticket}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return ErrTransfer
	}
	// One fresh request per ticket. In particular Go's transport cannot retry
	// on a reused connection, and neither the environment nor Location can
	// choose a different peer.
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return ErrTransfer
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ErrTransfer
	}
	if _, err := io.Copy(d.temp, resp.Body); err != nil {
		return ErrTransfer
	}
	if err := d.temp.Sync(); err != nil {
		return ErrDestination
	}
	if err := d.temp.Close(); err != nil {
		return ErrDestination
	}
	return nil
}

func (s *Destinations) installFile(ctx context.Context, d *destination) error {
	// Order cancellation against the no-replace syscall, not against a check
	// followed later by a syscall. Only one of them wins before installation.
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return ErrCancelled
	}
	install := s.install
	if install == nil {
		install = fsatomic.RenameNoReplaceAt
	}
	err := install(d.fd(), d.tempName, d.fd(), d.targetBase)
	if errors.Is(err, fs.ErrExist) {
		return ErrNameTaken
	}
	if err != nil {
		return ErrDestination
	}
	return nil
}

// FileName reduces the Files row name to a save dialog suggestion.
func FileName(name string) (string, error) {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "", ErrDestination
	}
	return base, nil
}
