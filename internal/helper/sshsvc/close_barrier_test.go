//go:build nocx_local_ssh

package sshsvc

import (
	"bytes"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/host"
)

type stalledRemoteClose struct {
	entered chan struct{}
	release chan struct{}
}

func (*stalledRemoteClose) Read([]byte) (int, error)    { return 0, io.EOF }
func (*stalledRemoteClose) Write(p []byte) (int, error) { return len(p), nil }
func (e *stalledRemoteClose) Close() error {
	close(e.entered)
	<-e.release
	return nil
}

func TestCloseChannelKeepsIDUntilFarCloseCompletes(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := &Service{log: logger}
	id, err := mintChannelID()
	if err != nil {
		t.Fatal(err)
	}
	end := &stalledRemoteClose{entered: make(chan struct{}), release: make(chan struct{})}
	peer := host.New(bytes.NewReader(nil), io.Discard, "hash", "instance", logger)
	c := &openChannel{id: id, conn: peer, end: end}
	if err := s.registerChannel(c); err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			close(end.release)
		}
	}()
	replies := make(chan error, 2)
	go func() { _, err := s.closeChannel(id); replies <- err }()
	select {
	case <-end.entered:
	case <-time.After(time.Second):
		t.Fatal("remote close did not start")
	}
	// Identity retention is the deterministic premise a concurrent retry
	// uses. Without it the retry would return unknown-channel success.
	if s.channel(id) != c {
		t.Fatal("channel disappeared before remote close acknowledgement")
	}
	go func() { _, err := s.closeChannel(id); replies <- err }()
	select {
	case err := <-replies:
		t.Errorf("close returned while remote end was blocked: %v", err)
	default:
	}
	close(end.release)
	released = true
	for range 2 {
		select {
		case err := <-replies:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("close not acknowledged after release")
		}
	}
	if got := s.channel(id); got != nil {
		t.Fatal("closed channel was not forgotten")
	}
}
