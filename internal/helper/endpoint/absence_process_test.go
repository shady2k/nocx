package endpoint_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/waittest"
)

// Build the regular command with only its absence clock and sweep cadence
// replaced. The observed clock stays frozen until the last socket is closed.
const absenceClockFixture = `package session

import (
	"os"
	"path/filepath"
	"time"
)

const unclaimedSessionTTLDefault = 3 * 24 * time.Hour
const defaultSweepInterval = 10 * time.Millisecond

func defaultAbsenceNow() time.Time {
	start := time.Unix(1800000000, 0)
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), "expire-session")); err == nil {
		return start.Add(unclaimedSessionTTLDefault)
	}
	return start
}
`

func absenceClockOverlay(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	clockSource := filepath.Join(dir, "absence.go")
	if err := os.WriteFile(clockSource, []byte(absenceClockFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	original, resolveErr := filepath.Abs("../session/absence.go")
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	replacements, marshalErr := json.Marshal(struct{ Replace map[string]string }{Replace: map[string]string{original: clockSource}})
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, replacements, 0o600); err != nil {
		t.Fatal(err)
	}
	return overlay
}

func TestServeExitsWhenItsLastUnattachedSessionExpires(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "nocx-helper")
	generation, buildErr := buildHelperBinary(t, bin, "-overlay", absenceClockOverlay(t))
	if buildErr != nil {
		t.Fatal(buildErr)
	}

	home := helperHome(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, endpoint.ServeCommand) //nolint:gosec // test-built helper
	cmd.Env = append(os.Environ(), "HOME="+home, "SHELL=/bin/sh")
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 2 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var exitErr error
	go func() {
		exitErr = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		cancel()
		<-exited
		if t.Failed() {
			t.Logf("helper exit = %v\n%s", exitErr, stderr.String())
		}
	})

	var conn net.Conn
	waittest.WaitFor(t, "helper socket to accept a connection", func() bool {
		conn, _ = endpoint.Dial(ctx, endpoint.Dir(home), generation)
		return conn != nil
	})
	socket := client.NewSocketConn(conn)
	t.Cleanup(func() { _ = socket.Close() })
	local, dialErr := client.Dial(ctx, client.Config{Exec: socket, ExpectHash: string(generation)})
	if dialErr != nil {
		t.Fatal(dialErr)
	}
	t.Cleanup(func() { _ = local.Close() })

	var spawned proto.SpawnResult
	if err := local.Call(ctx, proto.ServiceSession, proto.OpSpawn, proto.SpawnParams{Cols: 80, Rows: 24, Cwd: home}, &spawned); err != nil {
		t.Fatal(err)
	}
	if _, err := local.Attach(ctx, proto.AttachParams{
		Session: spawned.Entry.Session, Subscriber: "0123456789abcdef0123456789abcdef", Fresh: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := socket.Stdin().Close(); err != nil {
		t.Fatal(err)
	}
	// The server closes its end after the Serve handler returns, including
	// releasing its session attachment. EOF is the barrier before advancing.
	select {
	case <-local.Done():
	case <-ctx.Done():
		t.Fatal("helper did not close the last connection")
	}
	select {
	case <-exited:
		t.Fatal("helper exited before the clock reached the absence deadline")
	default:
	}
	if err := os.WriteFile(filepath.Join(home, "expire-session"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		if exitErr != nil {
			t.Fatalf("helper did not exit successfully: %v", exitErr)
		}
		if !bytes.Contains(stderr.Bytes(), []byte("reason=unattached-ttl")) {
			t.Fatal("helper exited without expiring the unattended session")
		}
	case <-ctx.Done():
		t.Fatal("helper stayed alive after its last unattached session expired")
	}
	path, err := endpoint.Path(endpoint.Dir(home), generation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected the helper to remove its socket on exit, lstat = %v", err)
	}
}
