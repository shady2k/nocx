package ssh

// The write-capable SFTP filesystem adapter: mkdir+chmod, create+chmod,
// rename, removal, fsync tolerance and SFTP status translation, moved out
// of the shell-integration package so ONE implementation serves both the
// shell bundle's publisher and the helper-install lease (remote-helper
// design D7). Modes are set at creation and never left to the server's
// umask, and no path is followed through a symlink — lstat semantics
// throughout (the publisher's design §4.1).

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"strings"

	"github.com/pkg/sftp"
	"github.com/shady2k/nocx/internal/helper/deploy"
)

// File is the write boundary SFTPFS.Create returns: Write, Sync and Close
// are separate fault-injectable steps.
type File interface {
	io.Writer
	Sync() error
	Close() error
}

// SFTPFS is the FS seam adapter over an *sftp.Client. The shell-integration
// publisher and the helper-install lease both consume it; neither holds any
// SFTP knowledge of its own (AD-8: one owner of the publish behaviour,
// variation lives in adapters).
type SFTPFS struct {
	client *sftp.Client
}

// NewSFTPFS wraps an *sftp.Client with the FS seam.
func NewSFTPFS(client *sftp.Client) *SFTPFS { return &SFTPFS{client: client} }

func (f *SFTPFS) Lstat(path string) (iofs.FileInfo, error) { return f.client.Lstat(path) }

// Mkdir creates the directory and then chmods it: the SFTP server applies
// its own umask to the requested mode, which would silently widen 0700 into
// 0755 on a permissive host ("modes are set at creation, never left to
// umask"). The SFTP protocol answers EEXIST as a generic failure, so a path
// that already exists as a directory is translated to fs.ErrExist — the
// caller's concurrent-create race tolerance reads it through that error.
func (f *SFTPFS) Mkdir(path string, mode os.FileMode) error {
	if err := f.client.Mkdir(path); err != nil {
		if isSFTPStatus(err, uint32(sftp.ErrSSHFxFailure)) {
			if info, lerr := f.client.Lstat(path); lerr == nil && info.IsDir() {
				return iofs.ErrExist
			}
		}
		return err
	}
	return f.client.Chmod(path, mode)
}

// Create opens the file for writing (truncating if present) and then chmods
// it for the same umask reason. The returned File is the write boundary:
// Write, Sync and Close are separate fault-injectable steps.
func (f *SFTPFS) Create(path string, mode os.FileMode) (File, error) {
	fh, err := f.client.Create(path)
	if err != nil {
		return nil, err
	}
	if err := fh.Chmod(mode); err != nil {
		_ = fh.Close()
		return nil, err
	}
	return &sftpFile{File: fh}, nil
}

// SyncDir no-ops: SFTP has no directory fsync, and the seam's own carve-out
// says transports without it may no-op. Durability scope is stated, not
// assumed (design §4).
func (f *SFTPFS) SyncDir(string) error { return nil }

// Rename preserves the publisher's atomic-replacement contract on OpenSSH
// servers. SFTP v3's SSH_FXP_RENAME is only portable when dst is absent; an
// advertised posix-rename@openssh.com provides rename(2) replacement
// semantics for manifest upgrades.
//
// There is deliberately no remove-then-rename fallback when the extension is
// absent: that would create a window with no activation pointer, violating
// Publisher's fail-open invariant. A server without the extension can receive
// a first publish, but an existing destination is refused with the previous
// manifest untouched. Checking here also avoids relying on non-portable
// servers that happen to make SSH_FXP_RENAME replace.
func (f *SFTPFS) Rename(src, dst string) error {
	if _, ok := f.client.HasExtension("posix-rename@openssh.com"); ok {
		return f.client.PosixRename(src, dst)
	}
	if _, err := f.client.Lstat(dst); err == nil {
		return fmt.Errorf("atomic replacement unsupported: server does not advertise posix-rename@openssh.com")
	} else if !errors.Is(err, iofs.ErrNotExist) {
		return fmt.Errorf("check rename destination: %w", err)
	}
	return f.client.Rename(src, dst)
}

// Link creates a hard link at newname pointing to oldname via OpenSSH's
// hardlink@openssh.com extension.
//
// Agreed degradation boundary (protocol 59, no host-side probe added):
//   - Missing hardlink@openssh.com extension -> deploy.ErrLinkUnsupported.
//   - SSH_FX_OP_UNSUPPORTED -> deploy.ErrLinkUnsupported.
//   - SSH_FX_FAILURE with explicit unsupported wording ("operation not
//     supported", "cross-device link", etc.) -> deploy.ErrLinkUnsupported.
//   - SSH_FX_FAILURE with explicit exists wording ("file exists", "already
//     exists") -> io/fs.ErrExist.
//   - SSH_FX_FAILURE with ambiguous generic OpenSSH wording ("Failure" / "") ->
//     Lstat(newname):
//   - Lstat == nil -> io/fs.ErrExist (caller leaves the existing entry
//     untouched and completes canonical nocx-helper).
//   - Lstat returns ErrNotExist -> deploy.ErrLinkUnsupported (OpenSSH
//     sftp-server emits generic "Failure" for EOPNOTSUPP/EXDEV/EMLINK).
//   - Inconclusive Lstat error -> returned as real error.
//   - Explicit SSH_FX_FAILURE causes ("no space left on device", "input/output
//     error", etc.), all other SFTP statuses (PERMISSION_DENIED, NO_SUCH_FILE,
//     NO_SPACE, etc.), and transport errors -> returned as real errors even if
//     newname exists, never masked as ErrExist or ErrLinkUnsupported.
func (f *SFTPFS) Link(oldname, newname string) error {
	if _, ok := f.client.HasExtension("hardlink@openssh.com"); !ok {
		return deploy.ErrLinkUnsupported
	}
	err := f.client.Link(oldname, newname)
	if err == nil {
		return nil
	}
	var status *sftp.StatusError
	hasStatus := errors.As(err, &status)
	if errors.Is(err, sftp.ErrSSHFxOpUnsupported) || (hasStatus && status.FxCode() == sftp.ErrSSHFxOpUnsupported) {
		return fmt.Errorf("%w: %w", deploy.ErrLinkUnsupported, err)
	}
	if errors.Is(err, sftp.ErrSSHFxFailure) || (hasStatus && status.FxCode() == sftp.ErrSSHFxFailure) {
		msg := err.Error()
		switch {
		case isSFTPHardlinkExplicitUnsupported(msg):
			return fmt.Errorf("%w: %w", deploy.ErrLinkUnsupported, err)
		case isSFTPHardlinkExistFailure(msg):
			return fmt.Errorf("%w: %w", iofs.ErrExist, err)
		case isSFTPHardlinkAmbiguousFailure(msg):
			if _, lerr := f.client.Lstat(newname); lerr == nil {
				return fmt.Errorf("%w: %w", iofs.ErrExist, err)
			} else if !errors.Is(lerr, iofs.ErrNotExist) {
				return err
			}
			return fmt.Errorf("%w: %w", deploy.ErrLinkUnsupported, err)
		}
	}
	return err
}

func isSFTPHardlinkAmbiguousFailure(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	return lower == `sftp: "failure" (ssh_fx_failure)` ||
		lower == `sftp: "" (ssh_fx_failure)` ||
		lower == "failure" ||
		lower == ""
}

func isSFTPHardlinkExistFailure(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	return strings.Contains(lower, "file exists") ||
		strings.Contains(lower, "already exists")
}

func isSFTPHardlinkExplicitUnsupported(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	return strings.Contains(lower, "operation not supported") ||
		strings.Contains(lower, "not supported") ||
		strings.Contains(lower, "function not implemented") ||
		strings.Contains(lower, "cross-device link")
}

// Remove deletes a single file, retrying as a directory removal when
// SSH_FXP_REMOVE refuses (the publisher removes the empty lock directory
// this way). Absence is reported through fs.ErrNotExist, which the caller
// tolerates.
func (f *SFTPFS) Remove(path string) error {
	err := f.client.Remove(path)
	if err == nil || errors.Is(err, iofs.ErrNotExist) {
		return err
	}
	if rerr := f.client.RemoveDirectory(path); rerr != nil {
		return err
	}
	return nil
}

// ReadDir lists the entries of dir with lstat semantics: the SFTP server
// fills attrs from readdir(3), so a symlink entry is reported as a symlink,
// never followed.
func (f *SFTPFS) ReadDir(path string) ([]iofs.FileInfo, error) { return f.client.ReadDir(path) }

func (f *SFTPFS) ReadFile(path string) ([]byte, error) {
	fh, err := f.client.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()
	// Read into a full SFTP packet so small files do not spend a round
	// trip on each increment of io.ReadAll's growing buffer.
	return io.ReadAll(bufio.NewReaderSize(fh, 32*1024))
}

// RealPath resolves path to the server's canonical absolute form — the
// helper-install lease's Home() uses it for "." (the SFTP session's
// starting directory is the remote account's home).
// Chmod sets one file's mode on the far side. It exists for the file this
// package does not create: a host's gzip writes the decompressed helper, and
// SFTP is what gives that file the install's 0700 (nocx-evj4b.1.3).
func (f *SFTPFS) Chmod(p string, mode os.FileMode) error { return f.client.Chmod(p, mode) }

// Sync makes an existing file's bytes durable on the far side, opening it
// without truncation and asking for fsync@openssh.com (pkg/sftp's File.Sync).
// A server without the extension answers ERR_OP_UNSUPPORTED, which is the same
// tolerance SyncDir states for transports that cannot fsync: the install keeps
// its ordering (bytes, then rename, then marker) and the durability scope is
// the transport's, stated rather than assumed (nocx-evj4b.1.3).
func (f *SFTPFS) Sync(p string) error {
	fh, err := f.client.OpenFile(p, os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return err
	}
	err = fh.Sync()
	if err != nil && errors.Is(err, sftp.ErrSSHFxOpUnsupported) {
		err = nil
	}
	if cerr := fh.Close(); err == nil {
		err = cerr
	}
	return err
}

func (f *SFTPFS) RealPath(path string) (string, error) { return f.client.RealPath(path) }

// sftpFile adapts *sftp.File to the File boundary.
type sftpFile struct {
	*sftp.File
}

// Sync requests a flush to stable storage when the server advertises the
// fsync@openssh.com extension. The SFTP protocol has no mandatory fsync: a
// server without the extension answers OP_UNSUPPORTED, and durability is
// then the server's promise — stated, not assumed (design §4). Every other
// failure is a real publish boundary.
func (f *sftpFile) Sync() error {
	err := f.File.Sync()
	if err == nil || isSFTPStatus(err, uint32(sftp.ErrSSHFxOpUnsupported)) {
		return nil
	}
	return err
}

// isSFTPStatus reports whether err is an SFTP status reply carrying the
// given protocol code. The SFTP protocol answers EEXIST and directory
// removal refusals as generic failures, so the adapter maps those to the fs
// semantics its callers expect.
func isSFTPStatus(err error, code uint32) bool {
	var se *sftp.StatusError
	return errors.As(err, &se) && se.Code == code
}
