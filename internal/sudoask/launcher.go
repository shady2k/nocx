package sudoask

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	launcherPrefix = "sudo-launch-"
	maxLaunchBytes = 64 * 1024
)

// LauncherFromArgv0 identifies the per-ticket launcher entry point.
func LauncherFromArgv0(argv0 string) (string, bool) {
	id, found := strings.CutPrefix(filepath.Base(argv0), launcherPrefix)
	return id, found && validID(id)
}

// LaunchArguments receives the authorized literal arguments for this
// invocation. The launch line in the existing shell carries only the entry
// point's path. The helper uses the returned argv without a shell parse.
func LaunchArguments(ctx context.Context, argv0 string, peers PeerCredentials, self uint32) ([]string, error) {
	id, ok := LauncherFromArgv0(argv0)
	if !ok {
		return nil, ErrRefused
	}
	ctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	conn, err := dialTicket(ctx, filepath.Dir(argv0), id, peers, self, ownerUID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, helloErr := fmt.Fprintf(conn, "{\"v\":%d,\"plan\":%q,\"launch\":true}\n", WireVersion, id); helloErr != nil {
		return nil, ErrRefused
	}
	line, err := bufio.NewReader(io.LimitReader(conn, maxLaunchBytes)).ReadBytes('\n')
	if err != nil {
		return nil, ErrRefused
	}
	var args []string
	if json.Unmarshal(line, &args) != nil || len(args) == 0 {
		return nil, ErrRefused
	}
	return args, nil
}

type launchPeer interface {
	PeerPID(*net.UnixConn) (int, error)
}

type launchPlan struct {
	deadline  time.Time
	arguments []string
	authorize func(int, <-chan struct{}) bool
}

func prepareLaunch(plan Plan, peers PeerCredentials) (*launchPlan, error) {
	if len(plan.Arguments) == 0 {
		return nil, nil
	}
	if plan.AuthorizeLaunch == nil {
		return nil, errors.New("sudoask: a launcher requires an attempt verifier")
	}
	if _, ok := peers.(launchPeer); !ok {
		return nil, errors.New("sudoask: a launcher requires kernel process identity")
	}
	for _, arg := range plan.Arguments {
		if strings.ContainsRune(arg, 0) {
			return nil, errors.New("sudoask: an argument contains NUL")
		}
	}
	payload, err := json.Marshal(plan.Arguments)
	if err != nil || len(payload)+1 > maxLaunchBytes {
		return nil, errors.New("sudoask: launcher arguments exceed the ticket budget")
	}
	return &launchPlan{arguments: slices.Clone(plan.Arguments), authorize: plan.AuthorizeLaunch}, nil
}

func (b *Broker) sendLaunch(t *Ticket, conn *net.UnixConn) {
	peer, ok := b.cfg.Peers.(launchPeer)
	if t.launch == nil || !ok {
		return
	}
	pid, err := peer.PeerPID(conn)
	if err != nil || pid <= 0 || !t.launch.authorize(pid, t.Done()) {
		return
	}
	b.mu.Lock()
	if t.revoked || t.launched || (!t.launch.deadline.IsZero() && !time.Now().Before(t.launch.deadline)) {
		b.mu.Unlock()
		return
	}
	t.launched = true
	t.onUnclaimed = nil
	if t.launchTimer != nil {
		t.launchTimer.Stop()
	}
	b.mu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(deliverTimeout))
	_ = json.NewEncoder(conn).Encode(t.launch.arguments)
}
