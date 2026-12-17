//go:build linux || darwin

package local_test

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/storage/storagetest"
)

func TestRetiringOldLocalHelpersClearsOnlyKnownDeadSockets(t *testing.T) {
	home := storagetest.SocketDir(t)
	dir := endpoint.Dir(home)
	current := local.Installed{
		Binary:     deploy.InstalledPath(home, local.Platform(), strings.Repeat("1", 64)),
		Generation: proto.GenerationID(strings.Repeat("1", 64)),
	}
	for _, digit := range []string{"1", "2", "3"} {
		generation := proto.GenerationID(strings.Repeat(digit, 64))
		binary := deploy.InstalledPath(home, local.Platform(), string(generation))
		if digit != "3" {
			if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		listener, err := endpoint.Listen(dir, generation)
		if err != nil {
			t.Fatal(err)
		}
		socket, ok := listener.(*net.UnixListener)
		if !ok {
			t.Fatal("helper is not listening on a Unix socket")
		}
		socket.SetUnlinkOnClose(false)
		if err := socket.Close(); err != nil {
			t.Fatal(err)
		}
	}

	local.RetireStale(t.Context(), home, current)
	for _, digit := range []string{"1", "2", "3"} {
		path, err := endpoint.Path(dir, proto.GenerationID(strings.Repeat(digit, 64)))
		if err != nil {
			t.Fatal(err)
		}
		_, err = os.Lstat(path)
		if digit == "2" {
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("dead socket for the old installation still exists: %v", err)
			}
		} else if err != nil {
			t.Errorf("the current or unknown socket %s was changed: %v", path, err)
		}
	}
}
