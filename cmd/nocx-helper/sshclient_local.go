//go:build nocx_local_ssh

package main

import (
	"log/slog"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/session"
	"github.com/shady2k/nocx/internal/helper/sshconn"
	"github.com/shady2k/nocx/internal/helper/sshdial"
	"github.com/shady2k/nocx/internal/helper/sshsvc"
	nocxlog "github.com/shady2k/nocx/internal/log"
)

const supportsSSH = true

// holdSSHClient opens the ssh client this daemon holds and answers the seam
// that serves it, for a build that has one: nocx_local_ssh is the tag
// `make helper-local` passes, and it is what the client's own package is gated
// on (internal/helper/sshdial) and what the service is gated on
// (internal/helper/sshsvc).
//
// The client is opened here, beside the sessions and out of the accept loop,
// for the same reason they are: one pool serves every host this machine hosts
// for the daemon's whole life (AD-4), and the service that dials through it is
// process-scoped for the same reason — a connection ending releases that
// connection's protocol engine, and every credential it asked about survives
// it.
//
// This is the widening nocx-50w7p.1 deliberately left to the bead that
// implemented the service: the seam used to answer a release and nothing else,
// because nothing dialed. It now also answers how the service reaches a
// connection, which is the same two-part shape sessions uses (construct once,
// Bind per connection).
//
// It takes no tool endpoint, and it used to (nocx-50w7p.18): that is a fact
// about the caller that opens a pane, so it arrives on each spawn request
// rather than being frozen here at the daemon's start.
func holdSSHClient(log *slog.Logger, admission ...*daemonAdmission) (sshSeam, error) {
	client, err := sshdial.New(log)
	if err != nil {
		return sshSeam{}, err
	}
	// THE CARRIER, and the one place it is chosen (design §5.1.2): the
	// service asks a connection supervisor for every pooled connection, and
	// what that supervisor dials is this line. A second transport is a package
	// and a different constructor here.
	svc := sshsvc.New(sshconn.New(client, nocxlog.NewSlogAdapter(log)), log)
	if len(admission) != 0 {
		svc.SetAdmission(func() (func(), error) { return admission[0].sessions.AdmitSSH() })
	}
	log.Info("ssh service: this helper dials; the artifact it came from was built with nocx_local_ssh")
	return sshSeam{
		register: func(h *host.Host) { h.Register(svc) },
		release:  func() { _ = client.Close() },
		// The session service's half of the same client: a pane whose process
		// is a shell channel on a connection THIS daemon dialed. It is built
		// here, over the service that already owns the pool, because the two
		// must share ONE pool — a second client would be a second connection
		// per host, which is what AD-4's ref-counted pool exists to prevent.
		sessionSpawner: session.NewSSHSpawner(svc, log),
	}, nil
}
