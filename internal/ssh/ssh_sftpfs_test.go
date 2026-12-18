package ssh

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"net"
	"os"
	"path/filepath"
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
	dir := t.TempDir()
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

	// Server status failures for hardlink: "operation not supported" maps to
	// ErrLinkUnsupported when target is absent, whereas EPERM / I/O error are preserved.
	for _, tc := range []struct {
		name            string
		statusCode      uint32
		message         string
		wantUnsupported bool
	}{
		{name: "op-unsupported-status", statusCode: 8, message: "unsupported", wantUnsupported: true},
		{name: "failure-eopnotsupp", statusCode: 4, message: "operation not supported", wantUnsupported: true},
		{name: "failure-permission", statusCode: 3, message: "permission denied", wantUnsupported: false},
		{name: "failure-io", statusCode: 4, message: "input/output error", wantUnsupported: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsStatus := startSFTPFSWithHardlinkStatus(t, dir, tc.statusCode, tc.message)
			err := fsStatus.Link(bin, filepath.Join(dir, "status-"+tc.name))
			if tc.wantUnsupported {
				if !errors.Is(err, deploy.ErrLinkUnsupported) {
					t.Fatalf("err = %v, want deploy.ErrLinkUnsupported", err)
				}
			} else if err == nil || errors.Is(err, deploy.ErrLinkUnsupported) {
				t.Fatalf("err = %v, must preserve non-unsupported failure", err)
			}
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
