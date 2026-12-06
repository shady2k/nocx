package sudoask

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
)

// maxSocketPath keeps a ticket's socket path under the smallest sun_path any
// supported OS has (104 on darwin, 108 on Linux) with room to spare. A path
// over it would not fail at Open on every OS, only on the shipped one.
const maxSocketPath = 100

// ErrRefused is the askpass side's only account of every refusal: the ticket
// is gone, the prompt was not allowed, or the person said no. It carries no
// reason on purpose.
var ErrRefused = errors.New("sudoask: no password was provided")

// ErrNotAskpass is an argv[0] that does not name a ticket's entry point.
var ErrNotAskpass = errors.New("sudoask: not a ticket entry point")

// TicketFromArgv0 reports whether this process was started as a ticket's entry
// point and, if so, which ticket. The helper's main calls it first: the answer
// is in the path sudo executed, not in anything sudo or the environment passes.
func TicketFromArgv0(argv0 string) (id string, ok bool) {
	base := filepath.Base(argv0)
	id, found := strings.CutPrefix(base, askpassPrefix)
	if !found || !validID(id) {
		return "", false
	}
	return id, true
}

// RunAskpass is the entry point's whole job: connect to the ticket's socket,
// say which ticket it is, wait for the person, and write the password and a
// newline to out — which is, under sudo, the private pipe sudo reads. It
// returns ErrRefused for every refusal and never writes a byte to out unless
// the full secret arrived.
//
// It refuses to speak to a socket it should not trust BEFORE it connects, and
// to a server it should not trust AFTER: the directory must be private to this
// user, the socket must be owned by this user, and the kernel must say the
// server's process is this user's. Without those, any process that could
// create a file at the right path could collect the password.
//
// peers answers the server's uid; self is this process's uid; owner may be nil.
func RunAskpass(ctx context.Context, argv0 string, out io.Writer, peers PeerCredentials, self uint32, owner func(string) (uint32, error)) error {
	id, ok := TicketFromArgv0(argv0)
	if !ok {
		return ErrNotAskpass
	}
	if owner == nil {
		owner = ownerUID
	}
	uc, err := dialTicket(ctx, filepath.Dir(argv0), id, peers, self, owner)
	if err != nil {
		return err
	}
	defer func() { _ = uc.Close() }()

	// Closing the connection on cancel is what lets the blocking read below
	// return when sudo is interrupted.
	stop := context.AfterFunc(ctx, func() { _ = uc.Close() })
	defer stop()

	if _, err := fmt.Fprintf(uc, "{\"v\":%d,\"plan\":%q}\n", WireVersion, id); err != nil {
		return ErrRefused
	}
	var head [2]byte
	if _, err := io.ReadFull(uc, head[:]); err != nil {
		return ErrRefused
	}
	n := int(binary.BigEndian.Uint16(head[:]))
	if n == 0 || n > MaxSecretBytes {
		return ErrRefused
	}
	secret := make([]byte, n+1)
	defer zero(secret)
	if _, err := io.ReadFull(uc, secret[:n]); err != nil {
		return ErrRefused
	}
	secret[n] = '\n'
	if _, err := out.Write(secret); err != nil {
		return fmt.Errorf("sudoask: write password to sudo: %w", err)
	}
	return nil
}

// dialTicket verifies the same UID boundary for both local entry points.
func dialTicket(ctx context.Context, dir, id string, peers PeerCredentials, self uint32, owner func(string) (uint32, error)) (*net.UnixConn, error) {
	if err := checkPrivateDir(dir, self, owner); err != nil {
		return nil, err
	}
	sock := filepath.Join(dir, id+socketSuffix)
	if got, err := owner(sock); err != nil || got != self {
		return nil, ErrRefused
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, ErrRefused
	}
	uc, isUnix := conn.(*net.UnixConn)
	if !isUnix {
		_ = conn.Close()
		return nil, ErrRefused
	}
	if uid, err := peers.PeerUID(uc); err != nil || uid != self {
		_ = uc.Close()
		return nil, ErrRefused
	}
	return uc, nil
}
