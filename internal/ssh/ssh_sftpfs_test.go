package ssh

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/pkg/sftp"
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
