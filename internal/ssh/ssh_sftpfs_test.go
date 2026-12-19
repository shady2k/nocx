package ssh

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pkg/sftp"
	"github.com/shady2k/nocx/internal/helper/deploy"
)

func TestSFTPFSReadFileUsesPacketSizedReads(t *testing.T) {
	dir := t.TempDir()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { _ = clientConn.Close() })
	t.Cleanup(func() { _ = serverConn.Close() })

	server, err := sftp.NewServer(serverConn, sftp.WithServerWorkingDirectory(dir))
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve()
	}()
	t.Cleanup(func() {
		_ = serverConn.Close()
		<-served
	})

	wire := &sftpReadCounter{WriteCloser: clientConn}
	client, err := sftp.NewClientPipe(clientConn, wire)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	fsys := NewSFTPFS(client)

	for _, tc := range []struct {
		size  int
		reads int64
	}{
		{0, 1},
		{12000, 2},
		{32*1024 + 17, 3},
	} {
		t.Run(fmt.Sprintf("%d-bytes", tc.size), func(t *testing.T) {
			const name = "bundle"
			want := bytes.Repeat([]byte("x"), tc.size)
			if err := os.WriteFile(filepath.Join(dir, name), want, 0o600); err != nil {
				t.Fatal(err)
			}
			before := wire.reads.Load()
			got, err := fsys.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("read %d bytes with unexpected contents, want %d", len(got), len(want))
			}
			if rounds := wire.reads.Load() - before; rounds > tc.reads {
				t.Errorf("read needed %d SFTP requests including EOF, want at most %d", rounds, tc.reads)
			}
		})
	}
}

type sftpReadCounter struct {
	io.WriteCloser
	reads atomic.Int64
}

func (c *sftpReadCounter) Write(data []byte) (int, error) {
	// In this read-only exchange each write starts with the four-byte
	// packet length followed by the packet type (SSH_FXP_READ is 5).
	if len(data) > 4 && data[4] == 5 {
		c.reads.Add(1)
	}
	return c.WriteCloser.Write(data)
}

func TestSFTPFSLinkCreatesHardLinkHandlesCollisionAndDetectsUnsupported(t *testing.T) {
	dir := realTempDir(t)
	bin := filepath.Join(dir, "nocx-helper")
	bridge := filepath.Join(dir, "nocx-ssh-bridge")
	if err := os.WriteFile(bin, []byte("helper-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	fsys, _ := startTestSFTPFS(t, dir, nil)
	if err := fsys.Link(bin, bridge); err != nil {
		t.Fatalf("SFTPFS.Link: %v", err)
	}
	binInfo, err := os.Lstat(bin)
	if err != nil {
		t.Fatal(err)
	}
	bridgeInfo, err := os.Lstat(bridge)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(binInfo, bridgeInfo) {
		t.Fatal("linked bridge does not share inode with binary")
	}

	// Colliding destination must report fs.ErrExist (even when sftp-server reports SSH_FX_FAILURE).
	if err := fsys.Link(bin, bridge); !errors.Is(err, iofs.ErrExist) {
		t.Fatalf("colliding SFTPFS.Link = %v, want iofs.ErrExist", err)
	}

	// Missing hardlink@openssh.com extension reports deploy.ErrLinkUnsupported.
	fsNoExt, _ := startTestSFTPFS(t, dir, func(pkt []byte) []byte {
		if len(pkt) > 5 && pkt[4] == 2 { // SSH_FXP_VERSION
			return stripSFTPVersionExtension(pkt, "hardlink@openssh.com")
		}
		return pkt
	})
	if err := fsNoExt.Link(bin, filepath.Join(dir, "noext-bridge")); !errors.Is(err, deploy.ErrLinkUnsupported) {
		t.Fatalf("without extension = %v, want deploy.ErrLinkUnsupported", err)
	}

	// Server status failures for hardlink:
	// - SSH_FX_OP_UNSUPPORTED -> deploy.ErrLinkUnsupported
	// - SSH_FX_FAILURE with generic OpenSSH "Failure" or unsupported wording when
	//   target is absent -> deploy.ErrLinkUnsupported
	// - SSH_FX_FAILURE with generic OpenSSH "Failure" when target exists -> io/fs.ErrExist
	// - explicit SSH_FX_FAILURE causes ("no space left on device", "input/output error"),
	//   permission denied, no such file, NO_SPACE status, and transport errors ->
	//   real errors even when target exists, and deploy.Ensure must NOT publish .install-complete
	for _, tc := range []struct {
		name               string
		statusCode         uint32
		message            string
		wantUnsupported    bool
		wantExistWhenBuilt bool
	}{
		{name: "op-unsupported-status", statusCode: 8, message: "unsupported", wantUnsupported: true},
		{name: "failure-openssh-generic", statusCode: 4, message: "Failure", wantUnsupported: true, wantExistWhenBuilt: true},
		{name: "failure-eopnotsupp", statusCode: 4, message: "operation not supported", wantUnsupported: true},
		{name: "failure-nospace", statusCode: 4, message: "no space left on device"},
		{name: "nospace-status", statusCode: 14, message: "no space left on device"},
		{name: "failure-permission", statusCode: 3, message: "permission denied"},
		{name: "failure-no-such-file", statusCode: 2, message: "no such file"},
		{name: "failure-io", statusCode: 4, message: "input/output error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsStatus := startSFTPFSWithHardlinkStatus(t, dir, tc.statusCode, tc.message)
			err := fsStatus.Link(bin, filepath.Join(dir, "status-absent-"+tc.name))
			if tc.wantUnsupported {
				if !errors.Is(err, deploy.ErrLinkUnsupported) {
					t.Fatalf("absent target err = %v, want deploy.ErrLinkUnsupported", err)
				}
			} else if err == nil || errors.Is(err, deploy.ErrLinkUnsupported) {
				t.Fatalf("absent target err = %v, must preserve non-unsupported failure", err)
			}

			existing := filepath.Join(dir, "status-existing-"+tc.name)
			if werr := os.WriteFile(existing, []byte("foreign"), 0o600); werr != nil {
				t.Fatal(werr)
			}
			existingErr := fsStatus.Link(bin, existing)
			switch {
			case tc.wantExistWhenBuilt:
				if !errors.Is(existingErr, iofs.ErrExist) {
					t.Fatalf("existing target err = %v, want iofs.ErrExist", existingErr)
				}
			case tc.wantUnsupported:
				if !errors.Is(existingErr, deploy.ErrLinkUnsupported) {
					t.Fatalf("existing target err = %v, want deploy.ErrLinkUnsupported", existingErr)
				}
			default:
				if existingErr == nil || errors.Is(existingErr, iofs.ErrExist) || errors.Is(existingErr, deploy.ErrLinkUnsupported) {
					t.Fatalf("existing target err = %v, must preserve explicit failure without masking as ErrExist/ErrLinkUnsupported", existingErr)
				}
			}
		})
	}

	// Explicit SSH_FX_FAILURE errors ("no space left on device", "input/output error")
	// with an existing bridge entry must fail deploy.Ensure and must NOT publish .install-complete.
	art := newSFTPTestArtifact(t)
	platform := deploy.Platform{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	for _, tc := range []struct {
		name    string
		message string
	}{
		{name: "ensure-occupied-nospace", message: "no space left on device"},
		{name: "ensure-occupied-io", message: "input/output error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eHome := realTempDir(t)
			fsStatus := startSFTPFSWithHardlinkStatus(t, eHome, 4, tc.message)
			linkCalled := false
			_, _, ensureErr := deploy.Ensure(context.Background(), sftpDeployFS{fsStatus}, art, eHome, platform, nil,
				deploy.WithBridgeLink(func(oldname, newname string) error {
					linkCalled = true
					if werr := os.WriteFile(newname, []byte("foreign"), 0o600); werr != nil {
						return werr
					}
					return fsStatus.Link(oldname, newname)
				}))
			if !linkCalled {
				t.Fatalf("WithBridgeLink was not called; ensureErr=%v", ensureErr)
			}
			if ensureErr == nil || errors.Is(ensureErr, iofs.ErrExist) || errors.Is(ensureErr, deploy.ErrLinkUnsupported) || !strings.Contains(ensureErr.Error(), tc.message) {
				t.Fatalf("deploy.Ensure with occupied target and %q = %v, want real failure containing %q", tc.message, ensureErr, tc.message)
			}
			genDir := filepath.Dir(deploy.InstalledPath(eHome, platform, art.hash))
			if _, statErr := os.Stat(filepath.Join(genDir, ".install-complete")); !errors.Is(statErr, iofs.ErrNotExist) {
				t.Fatalf(".install-complete unexpectedly published on explicit failure: %v", statErr)
			}
		})
	}

	// Transport error must not be masked as ErrLinkUnsupported.
	fsClosed, closedClient := startTestSFTPFS(t, dir, nil)
	_ = closedClient.Close()
	if err := fsClosed.Link(bin, filepath.Join(dir, "closed-bridge")); err == nil || errors.Is(err, deploy.ErrLinkUnsupported) {
		t.Fatalf("closed client Link = %v, must fail as transport error", err)
	}
}

type sftpTestArtifact struct {
	compressed []byte
	payload    []byte
	hash       string
}

func newSFTPTestArtifact(t *testing.T) sftpTestArtifact {
	t.Helper()
	payload := bytes.Repeat([]byte("sftp-deploy-bridge-test\n"), 64)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	return sftpTestArtifact{
		compressed: buf.Bytes(),
		payload:    payload,
		hash:       hex.EncodeToString(sum[:]),
	}
}

func (a sftpTestArtifact) Artifact(_ deploy.Platform) ([]byte, string, error) {
	return a.compressed, a.hash, nil
}

func findOpenSSHSFTPServer() string {
	for _, candidate := range []string{
		"/usr/lib/openssh/sftp-server",
		"/usr/libexec/openssh/sftp-server",
		"/usr/libexec/sftp-server",
	} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	if p, err := exec.LookPath("sftp-server"); err == nil {
		return p
	}
	return ""
}

func startRealOpenSSHSFTPFS(t *testing.T, serverBin, workDir string) *SFTPFS {
	t.Helper()
	fsys, err := startOpenSSHSFTPFSWithProcAttr(t, serverBin, workDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fsys
}

func startOpenSSHSFTPFSWithProcAttr(t *testing.T, serverBin, workDir string, procAttr func(*exec.Cmd)) (*SFTPFS, error) {
	t.Helper()
	cmd := exec.Command(serverBin, "-d", workDir) // #nosec G204 — real OpenSSH sftp-server binary under test
	if procAttr != nil {
		procAttr(cmd)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if startErr := cmd.Start(); startErr != nil {
		return nil, startErr
	}
	client, err := sftp.NewClientPipe(stdout, stdin)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return NewSFTPFS(client), nil
}

type sftpDeployFS struct{ *SFTPFS }

func (a sftpDeployFS) Create(p string, m os.FileMode) (deploy.File, error) {
	return a.SFTPFS.Create(p, m)
}

func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks(TempDir): %v", err)
	}
	return dir
}

func TestSFTPFSLinkAndDeployEnsureAgainstRealOpenSSHSFTPServer(t *testing.T) {
	serverBin := findOpenSSHSFTPServer()
	if serverBin == "" {
		t.Skip("OpenSSH sftp-server binary not found")
	}

	home := realTempDir(t)
	fsys := startRealOpenSSHSFTPFS(t, serverBin, home)
	art := newSFTPTestArtifact(t)
	platform := deploy.Platform{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}

	// 1. Fresh install via real OpenSSH sftp-server creates a real hardlink (same inode on host).
	binary, _, err := deploy.Ensure(context.Background(), sftpDeployFS{fsys}, art, home, platform, nil, deploy.WithBridgeLink(fsys.Link))
	if err != nil {
		t.Fatalf("deploy.Ensure over real OpenSSH sftp-server: %v", err)
	}
	dir := filepath.Dir(binary)
	bridge := deploy.InstalledBridge(dir)
	binInfo, err := os.Lstat(binary)
	if err != nil {
		t.Fatal(err)
	}
	bridgeInfo, err := os.Lstat(bridge)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(binInfo, bridgeInfo) {
		t.Fatal("real OpenSSH sftp-server link does not share host inode")
	}

	// 2. Real OpenSSH sftp-server collision errors (existing target) -> ErrExist,
	//    permission denied -> real error, missing source -> real error.
	if err := fsys.Link(binary, bridge); !errors.Is(err, iofs.ErrExist) {
		t.Fatalf("colliding Link on real OpenSSH = %v, want iofs.ErrExist", err)
	}
	if err := fsys.Link(filepath.Join(home, "missing-src"), filepath.Join(home, "missing-dst")); err == nil || errors.Is(err, deploy.ErrLinkUnsupported) {
		t.Fatalf("ENOENT on real OpenSSH = %v, must remain real error", err)
	}
	t.Run("eacces", func(t *testing.T) {
		if os.Geteuid() != 0 {
			roDir := filepath.Join(home, "ro")
			if mkdirErr := os.MkdirAll(roDir, 0o500); mkdirErr != nil {
				t.Fatal(mkdirErr)
			}
			t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) }) //nolint:gosec // restore directory permission for TempDir cleanup
			if err := fsys.Link(binary, filepath.Join(roDir, "denied")); err == nil || errors.Is(err, deploy.ErrLinkUnsupported) {
				t.Fatalf("EACCES on real OpenSSH = %v, must remain real error", err)
			}
			return
		}
		rawEaccesDir, mkErr := os.MkdirTemp("", "nocx-sftp-eacces-*")
		if mkErr != nil {
			t.Fatal(mkErr)
		}
		eaccesDir, evalErr := filepath.EvalSymlinks(rawEaccesDir)
		if evalErr != nil {
			_ = os.RemoveAll(rawEaccesDir)
			t.Fatalf("EvalSymlinks(%s): %v", rawEaccesDir, evalErr)
		}
		t.Cleanup(func() { _ = os.RemoveAll(eaccesDir) })
		if chErr := os.Chmod(eaccesDir, 0o755); chErr != nil { //nolint:gosec // allow unprivileged sftp-server to traverse to roDir
			t.Fatal(chErr)
		}
		roDir := filepath.Join(eaccesDir, "ro")
		if mkErr := os.Mkdir(roDir, 0o555); mkErr != nil { //nolint:gosec // root-owned 0555 directory denies link for unprivileged sftp-server
			t.Fatal(mkErr)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) }) //nolint:gosec // restore directory permission for cleanup
		srcFile := filepath.Join(eaccesDir, "nocx-helper")
		if wErr := os.WriteFile(srcFile, []byte("helper-bytes"), 0o644); wErr != nil { //nolint:gosec // readable by unprivileged sftp-server
			t.Fatal(wErr)
		}
		uFS, skipReason := startUnprivilegedOpenSSHSFTPFS(t, serverBin, eaccesDir)
		if skipReason != "" {
			t.Skip(skipReason)
		}
		if _, statErr := uFS.Lstat(srcFile); statErr != nil {
			t.Skipf("unprivileged sftp-server cannot traverse temp dir %s: %v", eaccesDir, statErr)
		}
		if err := uFS.Link(srcFile, filepath.Join(roDir, "denied")); err == nil || errors.Is(err, deploy.ErrLinkUnsupported) {
			t.Fatalf("EACCES on unprivileged real OpenSSH = %v, must remain real error", err)
		}
	})

	// 3. Real OpenSSH sftp-server SSH_FX_FAILURE ("Failure") on unsupported cross-device/FS link
	//    when target is absent degrades to deploy.ErrLinkUnsupported and completes canonical nocx-helper.
	if shmInfo, serr := os.Stat("/dev/shm"); serr == nil && shmInfo.IsDir() {
		shmProbe, terr := os.MkdirTemp("/dev/shm", "nocx-sftp-exdev-*")
		if terr == nil {
			if resolved, evalErr := filepath.EvalSymlinks(shmProbe); evalErr == nil {
				shmProbe = resolved
			}
			t.Cleanup(func() { _ = os.RemoveAll(shmProbe) })
			exdevDst := filepath.Join(shmProbe, "bridge")
			if err := fsys.Link(binary, exdevDst); !errors.Is(err, deploy.ErrLinkUnsupported) {
				t.Fatalf("cross-device Link on real OpenSSH = %v, want deploy.ErrLinkUnsupported", err)
			}
			unsupportedHome := realTempDir(t)
			uFS := startRealOpenSSHSFTPFS(t, serverBin, unsupportedHome)
			uBin, _, uErr := deploy.Ensure(context.Background(), sftpDeployFS{uFS}, art, unsupportedHome, platform, nil,
				deploy.WithBridgeLink(func(oldname, _ string) error {
					return uFS.Link(oldname, filepath.Join(shmProbe, "unsupported-bridge"))
				}))
			if uErr != nil {
				t.Fatalf("deploy.Ensure on unsupported Link: %v", uErr)
			}
			if _, statErr := os.Stat(filepath.Join(filepath.Dir(uBin), ".install-complete")); statErr != nil {
				t.Fatalf("canonical install missing .install-complete: %v", statErr)
			}
			if _, lerr := os.Lstat(deploy.InstalledBridge(filepath.Dir(uBin))); !errors.Is(lerr, iofs.ErrNotExist) {
				t.Fatalf("unexpected bridge entry on unsupported install: %v", lerr)
			}
		}
	}

	// 4. Collisions through real OpenSSH sftp-server: separate identical-byte copy and symlink
	//    must NOT be treated as aliases, must NOT be modified, and must survive repeat Ensure.
	for _, tc := range []struct {
		name  string
		stage func(t *testing.T, oldname, newname string)
		check func(t *testing.T, oldname, newname string)
	}{
		{
			name: "separate-copy-same-hash",
			stage: func(t *testing.T, _, newname string) {
				t.Helper()
				if err := os.WriteFile(newname, art.payload, 0o700); err != nil { //nolint:gosec // colliding foreign executable copy under test
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, oldname, newname string) {
				t.Helper()
				oldInfo, err := os.Lstat(oldname)
				if err != nil {
					t.Fatal(err)
				}
				newInfo, err := os.Lstat(newname)
				if err != nil {
					t.Fatal(err)
				}
				if os.SameFile(oldInfo, newInfo) {
					t.Fatal("separate identical-byte file was replaced with hardlink")
				}
				got, err := os.ReadFile(newname)
				if err != nil || !bytes.Equal(got, art.payload) {
					t.Fatalf("foreign identical-byte file changed: err=%v len=%d", err, len(got))
				}
			},
		},
		{
			name: "symlink",
			stage: func(t *testing.T, oldname, newname string) {
				t.Helper()
				if err := os.Symlink(oldname, newname); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, oldname, newname string) {
				t.Helper()
				info, err := os.Lstat(newname)
				if err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatalf("colliding symlink altered: info=%v err=%v", info, err)
				}
				target, err := os.Readlink(newname)
				if err != nil || target != oldname {
					t.Fatalf("symlink target = %q, want %q (err=%v)", target, oldname, err)
				}
			},
		},
	} {
		t.Run("real-sftp-collision-"+tc.name, func(t *testing.T) {
			cHome := realTempDir(t)
			cFS := startRealOpenSSHSFTPFS(t, serverBin, cHome)
			cBin, _, cErr := deploy.Ensure(context.Background(), sftpDeployFS{cFS}, art, cHome, platform, nil,
				deploy.WithBridgeLink(func(oldname, newname string) error {
					tc.stage(t, oldname, newname)
					return cFS.Link(oldname, newname)
				}))
			if cErr != nil {
				t.Fatalf("Ensure on collision failed: %v", cErr)
			}
			cDir := filepath.Dir(cBin)
			cBridge := deploy.InstalledBridge(cDir)
			if _, statErr := os.Stat(filepath.Join(cDir, ".install-complete")); statErr != nil {
				t.Fatalf("collision left incomplete install: %v", statErr)
			}
			tc.check(t, cBin, cBridge)

			// Repeat Ensure must preserve the colliding entry untouched.
			if _, _, err := deploy.Ensure(context.Background(), sftpDeployFS{cFS}, art, cHome, platform, nil, deploy.WithBridgeLink(cFS.Link)); err != nil {
				t.Fatalf("repeat Ensure failed: %v", err)
			}
			tc.check(t, cBin, cBridge)
		})
	}
}

func startTestSFTPFS(t *testing.T, dir string, rewriteServerPacket func([]byte) []byte) (*SFTPFS, *sftp.Client) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	server, err := sftp.NewServer(serverConn, sftp.WithServerWorkingDirectory(dir))
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve()
	}()
	t.Cleanup(func() {
		_ = serverConn.Close()
		<-served
	})

	var clientRead io.Reader = clientConn
	if rewriteServerPacket != nil {
		clientRead = newPacketFilterReader(clientConn, rewriteServerPacket)
	}
	client, err := sftp.NewClientPipe(clientRead, clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return NewSFTPFS(client), client
}

func startSFTPFSWithHardlinkStatus(t *testing.T, dir string, statusCode uint32, message string) *SFTPFS {
	t.Helper()
	clientConn, serverSide := net.Pipe()
	pr, pw := io.Pipe()
	c2sR, c2sW := io.Pipe()
	server, err := sftp.NewServer(&rwPair{r: c2sR, w: pw}, sftp.WithServerWorkingDirectory(dir))
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve()
	}()

	writeMu := make(chan struct{}, 1)
	writeMu <- struct{}{}
	writeToClient := func(pkt []byte) error {
		<-writeMu
		defer func() { writeMu <- struct{}{} }()
		_, werr := serverSide.Write(pkt)
		return werr
	}

	s2cDone := make(chan struct{})
	go func() {
		defer close(s2cDone)
		for {
			pkt, rerr := readSFTPPacket(pr)
			if rerr != nil || writeToClient(pkt) != nil {
				return
			}
		}
	}()

	c2sDone := make(chan struct{})
	go func() {
		defer close(c2sDone)
		defer func() { _ = c2sW.Close() }()
		for {
			pkt, rerr := readSFTPPacket(serverSide)
			if rerr != nil {
				return
			}
			if len(pkt) >= 9 && pkt[4] == 200 { // SSH_FXP_EXTENDED
				reqID := binary.BigEndian.Uint32(pkt[5:9])
				if extName, ok := readSFTPString(pkt[9:]); ok && extName == "hardlink@openssh.com" {
					_ = writeToClient(buildSFTPStatusPacket(reqID, statusCode, message))
					continue
				}
			}
			if _, werr := c2sW.Write(pkt); werr != nil {
				return
			}
		}
	}()

	client, err := sftp.NewClientPipe(clientConn, clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = clientConn.Close()
		_ = serverSide.Close()
		_ = pr.Close()
		_ = pw.Close()
		_ = c2sR.Close()
		_ = c2sW.Close()
		<-c2sDone
		<-s2cDone
		<-served
	})
	return NewSFTPFS(client)
}

type rwPair struct {
	r io.Reader
	w io.Writer
}

func (p *rwPair) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *rwPair) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *rwPair) Close() error                { return nil }

func newPacketFilterReader(r io.Reader, fn func([]byte) []byte) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		defer func() { _ = pw.Close() }()
		for {
			pkt, err := readSFTPPacket(r)
			if err != nil {
				return
			}
			pkt = fn(pkt)
			if _, werr := pw.Write(pkt); werr != nil {
				return
			}
		}
	}()
	return pr
}

func readSFTPPacket(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	pkt := make([]byte, 4+n)
	copy(pkt[:4], hdr[:])
	if _, err := io.ReadFull(r, pkt[4:]); err != nil {
		return nil, err
	}
	return pkt, nil
}

func readSFTPString(b []byte) (string, bool) {
	if len(b) < 4 {
		return "", false
	}
	n := int(binary.BigEndian.Uint32(b[:4]))
	if len(b) < 4+n {
		return "", false
	}
	return string(b[4 : 4+n]), true
}

func buildSFTPStatusPacket(reqID, code uint32, msg string) []byte {
	bodyLen := 1 + 4 + 4 + 4 + len(msg) + 4
	pkt := make([]byte, 4+bodyLen)
	binary.BigEndian.PutUint32(pkt[0:4], uint32(bodyLen))
	pkt[4] = 101 // SSH_FXP_STATUS
	binary.BigEndian.PutUint32(pkt[5:9], reqID)
	binary.BigEndian.PutUint32(pkt[9:13], code)
	binary.BigEndian.PutUint32(pkt[13:17], uint32(len(msg)))
	copy(pkt[17:17+len(msg)], msg)
	binary.BigEndian.PutUint32(pkt[17+len(msg):], 0) // lang tag
	return pkt
}

func stripSFTPVersionExtension(pkt []byte, drop string) []byte {
	if len(pkt) < 9 || pkt[4] != 2 {
		return pkt
	}
	var out bytes.Buffer
	out.Write(pkt[4:9]) // type(2) + version(4)
	rest := pkt[9:]
	for len(rest) >= 4 {
		kLen := int(binary.BigEndian.Uint32(rest[:4]))
		if len(rest) < 4+kLen+4 {
			return pkt
		}
		k := string(rest[4 : 4+kLen])
		vRest := rest[4+kLen:]
		vLen := int(binary.BigEndian.Uint32(vRest[:4]))
		pairLen := 4 + kLen + 4 + vLen
		if len(rest) < pairLen {
			return pkt
		}
		if k != drop {
			out.Write(rest[:pairLen])
		}
		rest = rest[pairLen:]
	}
	res := make([]byte, 4+out.Len())
	binary.BigEndian.PutUint32(res[:4], uint32(out.Len()))
	copy(res[4:], out.Bytes())
	return res
}
