//go:build linux || darwin

package endpoint_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/deploy"
	"github.com/shady2k/nocx/internal/helper/endpoint"
	"github.com/shady2k/nocx/internal/helper/local"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/waittest"
)

func TestSupersededHelpersRefuseSpawnsOnOpenConnections(t *testing.T) {
	// All three builds come from the source under test. A running binary
	// from before the admission change cannot acquire the new behavior.
	sources := make(map[string]local.Installed)
	for _, name := range []string{"A", "B", "C"} {
		binary := filepath.Join(t.TempDir(), "nocx-helper")
		flags := []string{"-ldflags=-buildid=" + name}
		if name == "A" {
			flags = append(flags, "-overlay", absenceClockOverlay(t))
		}
		generation, err := buildHelperBinary(t, binary, flags...)
		if err != nil {
			t.Fatalf("build generation %s: %v", name, err)
		}
		sources[name] = local.Installed{Binary: binary, Generation: generation}
	}

	for _, order := range []string{"AB", "BA"} {
		t.Run("close-"+order, func(t *testing.T) {
			checkGenerationSwitch(t, sources, order, false)
		})
	}
	t.Run("close-B-then-expire-A", func(t *testing.T) {
		checkGenerationSwitch(t, sources, "BA", true)
	})
}

func checkGenerationSwitch(t *testing.T, sources map[string]local.Installed, closeOrder string, expireA bool) {
	t.Helper()
	home := helperHome(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	dir := endpoint.Dir(home)
	params := proto.SpawnParams{Cwd: home, Cols: 80, Rows: 24}
	a := installGenerationBuild(t, home, sources["A"])
	b := installGenerationBuild(t, home, sources["B"])
	c := installGenerationBuild(t, home, sources["C"])
	aProcess := startGenerationProcess(t, ctx, home, a)
	aPeer := openGenerationPeer(t, ctx, dir, a)
	aSession := spawnInGeneration(t, ctx, aPeer, params, a.Generation)

	bProcess := startGenerationProcess(t, ctx, home, b)
	bPeer := openGenerationPeer(t, ctx, dir, b)
	// Run the actual deployable helper's bridge through pipes, as an SSH
	// exec channel would. It must not be able to bypass the owner-side gate.
	bBridge := openGenerationBridge(t, ctx, home, b.Binary, b.Generation)
	bSession := spawnInGeneration(t, ctx, bBridge, params, b.Generation)
	assertGenerationPTY(t, ctx, "A-before", aPeer, aSession)
	assertGenerationPTY(t, ctx, "B-before", bBridge, bSession)

	// Merely installing C, or starting it when its endpoint cannot bind,
	// must leave B able to create new sessions through its original channel.
	local.RetireStale(ctx, home, c)
	blockedEndpoint, err := endpoint.Path(dir, c.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if writeErr := os.WriteFile(blockedEndpoint, nil, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	failed := startGenerationProcess(t, ctx, home, c)
	var exitErr *exec.ExitError
	if waitErr := waitGenerationExit(t, ctx, failed); !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("blocked generation C exited with %v, want failed startup", waitErr)
	}
	if removeErr := os.Remove(blockedEndpoint); removeErr != nil {
		t.Fatal(removeErr)
	}
	afterFailedStart := spawnInGeneration(t, ctx, bPeer, params, b.Generation)
	if closeErr := bPeer.CloseSession(ctx, afterFailedStart.HostSessionID); closeErr != nil {
		t.Fatal(closeErr)
	}

	firstC := startGenerationProcess(t, ctx, home, c)
	secondC := startGenerationProcess(t, ctx, home, c)
	cPeer := openGenerationPeer(t, ctx, dir, c)
	cSession := spawnInGeneration(t, ctx, cPeer, params, c.Generation)
	var cProcess *generationProcess
	select {
	case <-firstC.done:
		if firstC.err != nil {
			t.Fatalf("first candidate failed: %v", firstC.err)
		}
		cProcess = secondC
	case <-secondC.done:
		if secondC.err != nil {
			t.Fatalf("second candidate failed: %v", secondC.err)
		}
		cProcess = firstC
	case <-ctx.Done():
		t.Fatal("both C processes stayed alive after one acquired the endpoint")
	}
	local.RetireStale(ctx, home, c)

	_, err = aPeer.Spawn(ctx, params)
	assertDraining(t, "A Spawn", err)
	_, err = aPeer.SpawnSSH(ctx, proto.SSHSpawnParams{Destination: proto.SSHDestination{Host: "unused.invalid", Port: 22, User: "test"}})
	assertDraining(t, "A SpawnSSH", err)
	_, err = bBridge.Spawn(ctx, params)
	assertDraining(t, "B Spawn via its original bridge", err)
	assertOriginalGenerationSession(t, ctx, "A", aPeer, aSession)
	assertOriginalGenerationSession(t, ctx, "B", bPeer, bSession)

	// Reconnect through fresh carriers and write to each original PTY. A C
	// bridge reaching an older generation must join that generation's socket.
	aResumed := openGenerationPeer(t, ctx, dir, a)
	bResumed := openGenerationBridge(t, ctx, home, c.Binary, b.Generation)
	assertGenerationPTY(t, ctx, "A-after", aResumed, aSession)
	assertGenerationPTY(t, ctx, "B-after", bResumed, bSession)

	processes := map[byte]*generationProcess{'A': aProcess, 'B': bProcess, 'C': cProcess}
	peers := map[byte]*client.Client{'A': aResumed, 'B': bResumed, 'C': cPeer}
	sessions := map[byte]client.SessionEntry{'A': aSession, 'B': bSession, 'C': cSession}
	assertGenerationProcesses(t, processes, "ABC")
	for i := range len(closeOrder) {
		name := closeOrder[i]
		if name == 'A' && expireA {
			if err := os.WriteFile(filepath.Join(home, "expire-session"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		} else if err := peers[name].CloseSession(ctx, sessions[name].HostSessionID); err != nil {
			t.Fatalf("close %c: %v", name, err)
		}
		if err := waitGenerationExit(t, ctx, processes[name]); err != nil {
			t.Fatalf("generation %c did not retire cleanly: %v", name, err)
		}
		assertGenerationProcesses(t, processes, closeOrder[i+1:]+"C")
		if i == 0 {
			survivor := closeOrder[1]
			assertGenerationPTY(t, ctx, string(survivor)+"-after-close", peers[survivor], sessions[survivor])
		}
	}
	assertOriginalGenerationSession(t, ctx, "C", cPeer, cSession)
	for _, old := range []local.Installed{a, b} {
		restart := startGenerationProcess(t, ctx, home, old)
		if err := waitGenerationExit(t, ctx, restart); !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Fatalf("superseded build restart exited with %v, want refusal", err)
		}
	}
	spawnInGeneration(t, ctx, cPeer, params, c.Generation)
}

func assertDraining(t *testing.T, request string, err error) {
	t.Helper()
	var refused *client.RefusalError
	if !errors.As(err, &refused) || refused.Code != proto.ErrCodeDraining {
		t.Errorf("%s after C became ready: %v, want explicit draining refusal", request, err)
	}
}

func assertOriginalGenerationSession(t *testing.T, ctx context.Context, name string, peer *client.Client, original client.SessionEntry) {
	t.Helper()
	entries, err := peer.Sessions(ctx)
	if err != nil {
		t.Fatalf("list generation %s through original channel: %v", name, err)
	}
	if len(entries) != 1 {
		t.Fatalf("generation %s has %d sessions, want the original only", name, len(entries))
	}
	entry := entries[0]
	if entry.HostSessionID != original.HostSessionID || entry.Launch == nil || entry.Launch.Pid != original.Launch.Pid || entry.Exit != nil {
		t.Fatalf("generation %s lost the original shell: %+v", name, entry)
	}
}

func assertGenerationPTY(t *testing.T, ctx context.Context, name string, peer *client.Client, session client.SessionEntry) {
	t.Helper()
	attached, err := peer.Attach(ctx, proto.AttachParams{
		Session:    proto.HostSessionID{Generation: proto.GenerationID(session.HostSessionID.Generation), Session: session.HostSessionID.Session},
		Subscriber: "0123456789abcdef0123456789abcdef",
		Fresh:      true, RequestWrite: true,
	})
	if err != nil {
		t.Fatalf("attach %s: %v", name, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = peer.Close() })
	defer stop()
	defer func() { _ = attached.Close() }()
	if _, err := fmt.Fprintf(attached, "printf '%%s:%%s\\n' %s \"$$\"\n", name); err != nil {
		t.Fatalf("write to %s: %v", name, err)
	}
	want := fmt.Sprintf("%s:%d", name, session.Launch.Pid)
	reader := bufio.NewReader(attached)
	for {
		line, err := reader.ReadString('\n')
		if strings.HasSuffix(strings.TrimRight(line, "\r\n"), want) {
			return
		}
		if err != nil {
			t.Fatalf("read %s: waiting for %q from the original PTY: %v", name, want, err)
		}
	}
}

func spawnInGeneration(t *testing.T, ctx context.Context, peer *client.Client, params proto.SpawnParams, generation proto.GenerationID) client.SessionEntry {
	t.Helper()
	session, err := peer.Spawn(ctx, params)
	if err != nil {
		t.Fatalf("spawn on %s: %v", generation, err)
	}
	if session.HostSessionID.Generation != string(generation) || session.Launch == nil || session.Launch.Pid <= 0 {
		t.Fatalf("spawn on %s returned the wrong shell identity: %+v", generation, session)
	}
	return session
}

func openGenerationPeer(t *testing.T, ctx context.Context, dir string, installed local.Installed) *client.Client {
	t.Helper()
	var peer *client.Client
	var err error
	waittest.WaitForTimeoutDetail(t, "generation "+string(installed.Generation)+" handshake", 10*time.Second, func() string {
		return fmt.Sprint(err)
	}, func() bool {
		peer, err = local.Open(ctx, local.Config{Dir: dir, Generation: installed.Generation})
		return err == nil
	})
	t.Cleanup(func() { _ = peer.Close() })
	return peer
}

func openGenerationBridge(t *testing.T, ctx context.Context, home, binary string, generation proto.GenerationID) *client.Client {
	t.Helper()
	lane := newLane(t, binary, home, endpoint.BridgeCommand, string(generation))
	peer, err := client.Dial(ctx, client.Config{Exec: lane, ExpectHash: string(generation)})
	if err != nil {
		if lane.cmd.Process != nil {
			_ = lane.Close()
		}
		t.Fatalf("bridge to generation %s: %v", generation, err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	return peer
}

type generationProcess struct {
	done chan struct{}
	err  error
}

func startGenerationProcess(t *testing.T, ctx context.Context, home string, installed local.Installed, serveArgs ...string) *generationProcess {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, installed.Binary, append([]string{endpoint.ServeCommand}, serveArgs...)...) //nolint:gosec // test-built helper
	cmd.Env = append(os.Environ(), "HOME="+home, "SHELL=/bin/sh")
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	p := &generationProcess{done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		cancel()
		<-p.done
	})
	return p
}

func waitGenerationExit(t *testing.T, ctx context.Context, p *generationProcess) error {
	t.Helper()
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
		t.Fatal("helper process did not exit")
		return ctx.Err()
	}
}

func assertGenerationProcesses(t *testing.T, processes map[byte]*generationProcess, want string) {
	t.Helper()
	var live strings.Builder
	for _, name := range []byte("ABC") {
		select {
		case <-processes[name].done:
		default:
			live.WriteByte(name)
		}
	}
	if live.String() != want {
		t.Fatalf("serving generations = %q, want %q", live.String(), want)
	}
}

func installGenerationBuild(t *testing.T, home string, source local.Installed) local.Installed {
	t.Helper()
	data, err := os.ReadFile(source.Binary)
	if err != nil {
		t.Fatal(err)
	}
	binary := deploy.InstalledPath(home, local.Platform(), string(source.Generation))
	if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, data, 0o700); err != nil { //nolint:gosec // The test-built helper must be executable.
		t.Fatal(err)
	}
	return local.Installed{Binary: binary, Generation: source.Generation}
}
