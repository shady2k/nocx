package main

// The install faults of design §10's "Shell:" row, asserted where the fixture
// decides them: a host whose disk is full, and a host that will not execute what
// it accepted.
//
// WHAT THESE TESTS ARE FOR. Q7, C2 and C9 are statements about the product —
// the shell a person gets still takes input, and the background install is the
// only thing that broke. What has to hold HERE is the premise: that the fixture
// really is a host of that shape. A switch that names a full disk and then
// serves every write, or a noexec host whose binary runs anyway, would let a
// spec assert about a host nobody has, which is the failure the fixture's own
// tests exist to catch.
//
// Every assertion below is an observable the fault produces: the client's own
// error for the write, the far side's recorded refusal, the exit status and the
// command that still runs. Nothing sleeps and then reads a value.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pkg/sftp"
	gossh "golang.org/x/crypto/ssh"
)

type handleObservationChannel struct {
	input   *bytes.Reader
	onWrite func([]byte)
	onRead  func()
}

func (c *handleObservationChannel) Read(p []byte) (int, error) {
	n, err := c.input.Read(p)
	if n > 0 && c.onRead != nil && c.input.Len() == 0 {
		c.onRead()
	}
	return n, err
}
func (*handleObservationChannel) Close() error { return nil }
func (c *handleObservationChannel) Write(p []byte) (int, error) {
	c.onWrite(p)
	return len(p), nil
}

func sftpTestFrame(kind byte, id uint32, value string) []byte {
	body := append([]byte{kind}, binary.BigEndian.AppendUint32(nil, id)...)
	body = binary.BigEndian.AppendUint32(body, uint32(len(value))) // #nosec G115 -- test fixture values are short path and handle literals
	body = append(body, value...)
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...) // #nosec G115 -- test fixture bodies contain only short literals
}

func TestRetireRefusingSFTPObservesHandleBeforeDelivery(t *testing.T) {
	open := sftpTestFrame(sftpFxpOpen, 1, "/home/test/.nocx/shell-integration.bash")
	write := sftpTestFrame(sftpFxpWrite, 2, "handle")
	channel := &handleObservationChannel{input: bytes.NewReader(append(open, write...))}
	fault := newRetireRefusingSFTP(channel, "/home/test")
	forwarded := make([]byte, len(open))
	if _, err := io.ReadFull(fault, forwarded); err != nil || !bytes.Equal(forwarded, open) {
		t.Fatalf("OPEN forwarded = %x, error = %v", forwarded, err)
	}
	result := make(chan []byte, 1)
	requestRead := make(chan struct{})
	channel.onRead = func() { close(requestRead) }
	var response []byte
	channel.onWrite = func(p []byte) {
		if p[4] == sftpFxpHandle {
			go func() {
				buf := make([]byte, len(write))
				n, _ := fault.Read(buf)
				result <- buf[:n]
			}()
			<-requestRead
			fault.mu.Lock()
			_, known := fault.handles["handle"]
			fault.mu.Unlock()
			if !known {
				// With the old ordering the request passes judge immediately;
				// force that interleaving before allowing HANDLE delivery to return.
				got := <-result
				result <- got
			}
		} else {
			response = append([]byte(nil), p...)
		}
	}
	if _, err := fault.Write(sftpTestFrame(sftpFxpHandle, 1, "handle")); err != nil {
		t.Fatal(err)
	}
	if got := <-result; len(got) != 0 {
		t.Fatalf("WRITE reached server: %x", got)
	}
	if len(response) < 13 || response[4] != sftpFxpStatus || binary.BigEndian.Uint32(response[5:9]) != 2 || binary.BigEndian.Uint32(response[9:13]) != sftpFxPermissionDenied {
		t.Fatalf("WRITE response = %x, want permission denied", response)
	}
}

// homeWithAccount points HOME at a fresh directory for one test, which is where
// the fixture resolves the account home (and therefore `.nocx`) from.
func homeWithAccount(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

// installedHelperBinary plants a file where the helper install puts it: an
// absolute path under the account's `.nocx`, which is what a noexec mount stops
// from being executed.
func installedHelperBinary(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, ".nocx", "helper", "1-linux-amd64-deadbeef")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create the helper directory: %v", err)
	}
	path := filepath.Join(dir, "nocx-helper")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho the installed helper ran\n"), 0o700); err != nil { //nolint:gosec // the execute bit is the fixture: a noexec mount is what the test refuses
		t.Fatalf("write the helper binary: %v", err)
	}
	return path
}

// TestInstallFault_DiskFullRefusesEverySftpWriteAndKeepsTheShell is the premise
// of C9's background install on a host with no space: the upload fails, and the
// session the same connection serves is untouched.
//
// The READ half is asserted too, and deliberately: "the disk is full" means
// writes are refused, not that the host stopped serving SFTP. A fixture that
// closed the subsystem would stage a different fault, and the pass a spec
// asserts over it would prove the wrong thing.
func TestInstallFault_DiskFullRefusesEverySftpWriteAndKeepsTheShell(t *testing.T) {
	home := homeWithAccount(t)
	addr, hostKey, userSigner := startFixtureWithFaults(t, serverFaults{installFault: installFaultDiskFull})
	client := dial(t, addr, hostKey, userSigner)

	fs, err := sftp.NewClient(client)
	if err != nil {
		t.Fatalf("open the sftp subsystem: %v", err)
	}
	t.Cleanup(func() { _ = fs.Close() })

	file, err := fs.Create(filepath.Join(home, "bundle"))
	if err != nil {
		t.Fatalf("a full disk still lets a file be created; the write is what fails: %v", err)
	}
	_, writeErr := file.Write([]byte("the helper bundle the install would have written"))
	_ = file.Close()
	if writeErr == nil {
		t.Fatal("the sftp write was accepted on a host staged as a full disk")
	}
	var status *sftp.StatusError
	if !errors.As(writeErr, &status) {
		t.Fatalf("the write was refused as %v; want an SFTP status, which is how a server reports a full disk", writeErr)
	}
	if status.FxCode() != sftp.ErrSSHFxFailure {
		t.Fatalf("the write was refused as %v (code %d); a real sftp-server answers ENOSPC as SSH_FX_FAILURE", writeErr, status.Code)
	}
	if !strings.Contains(writeErr.Error(), "no space left on device") {
		t.Fatalf("the refusal says %q; the kernel's own sentence for ENOSPC is what a server carries back", writeErr)
	}

	// The read side is the host, not the fault: a file already there is served.
	seeded := filepath.Join(home, "already-here")
	if err = os.WriteFile(seeded, []byte("readable"), 0o600); err != nil {
		t.Fatalf("seed a file to read: %v", err)
	}
	body, readErr := fs.Open(seeded)
	if readErr != nil {
		t.Fatalf("a full disk must not take the read side away: %v", readErr)
	}
	got, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil || string(got) != "readable" {
		t.Fatalf("read back %q (err %v), want %q", got, err, "readable")
	}

	// And the session the same host grants still runs what the person types.
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session on a full disk: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	out, err := sess.Output("printf 'RAN%s' \"$((6*7))\"")
	if err != nil {
		t.Fatalf("the shell on a full disk failed: %v", err)
	}
	if string(out) != "RAN42" {
		t.Fatalf("the shell on a full disk printed %q, want %q", out, "RAN42")
	}
}

// TestInstallFault_NoExecRefusesTheInstalledBinaryAndServesEverythingElse is the
// premise of Q7 on a home mounted noexec: the helper is on disk and complete,
// and starting it is the thing the kernel refuses — while a plain command on the
// same host runs.
func TestInstallFault_NoExecRefusesTheInstalledBinaryAndServesEverythingElse(t *testing.T) {
	home := homeWithAccount(t)
	program := installedHelperBinary(t, home)
	var mu sync.Mutex
	var announced []string
	addr, hostKey, userSigner := startFixtureWithFaults(t, serverFaults{
		installFault: installFaultNoExec,
		printLine: func(line string) {
			mu.Lock()
			announced = append(announced, line)
			mu.Unlock()
		},
	})
	takeAnnounced := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := append([]string(nil), announced...)
		announced = nil
		return out
	}
	client := dial(t, addr, hostKey, userSigner)

	// The helper's own lane: a session with no pty, whose stderr is where bash
	// writes its complaint.
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	var stderr strings.Builder
	sess.Stderr = &stderr
	runErr := sess.Run(program + " bridge")
	var exit *gossh.ExitError
	if !errors.As(runErr, &exit) {
		t.Fatalf("starting the installed helper on a noexec host answered %v, want an exit status", runErr)
	}
	if exit.ExitStatus() != 126 {
		t.Fatalf("the refusal exited %d, want 126 — the status a shell gives a command it cannot execute", exit.ExitStatus())
	}
	if !strings.Contains(stderr.String(), "Permission denied") {
		t.Fatalf("the refusal said %q; a shell names the kernel's answer, Permission denied", stderr.String())
	}
	if got := takeAnnounced(); !slices.Equal(got, []string{"INSTALLFAULTEXEC=" + program}) {
		t.Fatalf("announced = %q, want [%q]", got, "INSTALLFAULTEXEC="+program)
	}

	// The pty lane: the same program asked for on a terminal, which is the shape
	// an interactive session has.
	ptySess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new pty session: %v", err)
	}
	t.Cleanup(func() { _ = ptySess.Close() })
	if err = ptySess.RequestPty("xterm-256color", 24, 80, gossh.TerminalModes{}); err != nil {
		t.Fatalf("request pty: %v", err)
	}
	var screen strings.Builder
	ptySess.Stdout = &screen
	ptySess.Stderr = &screen
	ptyErr := ptySess.Run(program + " bridge")
	if !errors.As(ptyErr, &exit) || exit.ExitStatus() != 126 {
		t.Fatalf("the pty refusal answered %v, want exit status 126", ptyErr)
	}
	if !strings.Contains(screen.String(), "Permission denied") {
		t.Fatalf("the terminal showed %q, want the shell's Permission denied", screen.String())
	}
	if got := takeAnnounced(); !slices.Equal(got, []string{"INSTALLFAULTEXEC=" + program}) {
		t.Fatalf("pty announced = %q, want [%q]", got, "INSTALLFAULTEXEC="+program)
	}

	// Everything that is NOT a program inside `.nocx` still runs: the fault is
	// the mount's, and a host whose every command failed would stage "no shell".
	plain, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session for the plain command: %v", err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	out, err := plain.Output("printf 'RAN%s' \"$((6*7))\"")
	if err != nil {
		t.Fatalf("an ordinary command on a noexec host failed: %v", err)
	}
	if string(out) != "RAN42" {
		t.Fatalf("an ordinary command printed %q, want %q", out, "RAN42")
	}
	if got := takeAnnounced(); len(got) != 0 {
		t.Fatalf("ordinary command unexpectedly announced %q", got)
	}

	plainSH, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session for plain sh command: %v", err)
	}
	t.Cleanup(func() { _ = plainSH.Close() })
	outSH, err := plainSH.Output("sh -c 'exec /bin/echo plain-ok'")
	if err != nil || strings.TrimSpace(string(outSH)) != "plain-ok" {
		t.Fatalf("plain sh command = %q, %v; want plain-ok", outSH, err)
	}
	if got := takeAnnounced(); len(got) != 0 {
		t.Fatalf("plain sh command unexpectedly announced %q", got)
	}

	// Script integration's launch carrier lives directly under .nocx/ and must
	// remain executable and runnable while helper execution under .nocx/helper/
	// is refused.
	scriptLaunch := filepath.Join(home, ".nocx", "launch")
	if err = os.WriteFile(scriptLaunch, []byte("#!/bin/sh\necho script-launch-ok\n"), 0o700); err != nil { //nolint:gosec // fixture launch carrier whose +x must survive noexec
		t.Fatal(err)
	}

	// Single-quoted resolve-spawn and /bin/sh -c managed lane selectors run through the
	// real shell over SSH and trigger noexec via stripped permissions under .nocx/helper.
	genDir := filepath.Join(home, ".nocx", "helper", "59-linux-amd64-"+strings.Repeat("a", 64))
	if err = os.MkdirAll(genDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(genDir, "nocx-helper")
	bridge := filepath.Join(genDir, "nocx-ssh-bridge")
	if err = os.WriteFile(bin, []byte("#!/bin/sh\necho helper\n"), 0o700); err != nil { //nolint:gosec // fixture executable whose +x is stripped by noexec
		t.Fatal(err)
	}

	runRefusedSSH := func(t *testing.T, cmdLine, wantProgram string) {
		t.Helper()
		s, serr := client.NewSession()
		if serr != nil {
			t.Fatalf("new session: %v", serr)
		}
		t.Cleanup(func() { _ = s.Close() })
		var errBuf strings.Builder
		s.Stderr = &errBuf
		rerr := s.Run(cmdLine)
		var ee *gossh.ExitError
		if !errors.As(rerr, &ee) || ee.ExitStatus() != 126 {
			t.Fatalf("command %q exited %v, want 126 (stderr=%q)", cmdLine, rerr, errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "Permission denied") || !strings.Contains(errBuf.String(), wantProgram) {
			t.Fatalf("command %q stderr = %q, want Permission denied for %s", cmdLine, errBuf.String(), wantProgram)
		}
		if got := takeAnnounced(); !slices.Equal(got, []string{"INSTALLFAULTEXEC=" + wantProgram}) {
			t.Fatalf("command %q announced = %q, want [%q]", cmdLine, got, "INSTALLFAULTEXEC="+wantProgram)
		}
	}

	runRefusedSSH(t, "'"+bin+"' resolve-spawn", bin)

	selectorCmd := "/bin/sh -c 'if [ ! -L \"$1\" ] && [ \"$1\" -ef \"$2\" ]; then exec \"$1\" \"$3\"; fi; exec \"$2\" bridge \"$3\"' _ '" + bridge + "' '" + bin + "' 'gen'"
	if err = os.Chmod(bin, 0o700); err != nil { //nolint:gosec // fixture executable whose +x is stripped by noexec
		t.Fatal(err)
	}
	runRefusedSSH(t, selectorCmd, bin)

	if err = os.Chmod(bin, 0o700); err != nil { //nolint:gosec // fixture executable whose +x is stripped by noexec
		t.Fatal(err)
	}
	if err = os.Link(bin, bridge); err != nil {
		t.Fatal(err)
	}
	runRefusedSSH(t, selectorCmd, bridge)

	launchSess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session for script launch: %v", err)
	}
	t.Cleanup(func() { _ = launchSess.Close() })
	launchOut, err := launchSess.Output("'" + scriptLaunch + "'")
	if err != nil || strings.TrimSpace(string(launchOut)) != "script-launch-ok" {
		t.Fatalf("script launch carrier = %q, %v; want script-launch-ok", launchOut, err)
	}
	if info, statErr := os.Stat(scriptLaunch); statErr != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("script launch mode = %v (err=%v), want 0700", info, statErr)
	}
	if got := takeAnnounced(); len(got) != 0 {
		t.Fatalf("script launch unexpectedly announced %q", got)
	}
}

// TestInstallFault_RefuseRetireRefusesTheLoaderTargetsAndServesEverythingElse
// is the premise of C15's HELLO-then-refused row: a host where the
// installer-era loader cannot be replaced while its shell, its bundle publish
// and every other SFTP request still work. The retirement writes a synced
// temporary file and renames it onto the target, so BOTH halves are staged: a
// write to the target and a rename onto it are refused as a read-only path, and
// a write anywhere else under `.nocx` — the bundle, the carrier, the helper —
// goes through.
func TestInstallFault_RefuseRetireRefusesTheLoaderTargetsAndServesEverythingElse(t *testing.T) {
	home := homeWithAccount(t)
	target := filepath.Join(home, ".nocx", "shell-integration.bash")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatalf("create the integration directory: %v", err)
	}
	legacy := "#!/bin/sh\n# the installer-era loader, generation 43\n"
	if err := os.WriteFile(target, []byte(legacy), 0o600); err != nil {
		t.Fatalf("seed the installer-era loader: %v", err)
	}

	addr, hostKey, userSigner := startFixtureWithFaults(t, serverFaults{installFault: installFaultRefuseRetire})
	client := dial(t, addr, hostKey, userSigner)
	fs, err := sftp.NewClient(client)
	if err != nil {
		t.Fatalf("open the sftp subsystem: %v", err)
	}
	t.Cleanup(func() { _ = fs.Close() })

	// denied accepts the refusal in the shapes pkg/sftp hands it back: a
	// StatusError for a code it does not normalise, its own sentinel, and
	// os.ErrPermission, which is what it maps SSH_FX_PERMISSION_DENIED to (it
	// drops the server's sentence there, so the sentence is checked
	// case-insensitively).
	denied := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s was accepted on a host that refuses to replace the loader", what)
		}
		var status *sftp.StatusError
		switch {
		case errors.As(err, &status):
			if status.FxCode() != sftp.ErrSSHFxPermissionDenied {
				t.Fatalf("%s answered %v (code %d); a read-only path answers SSH_FX_PERMISSION_DENIED",
					what, err, status.Code)
			}
		case errors.Is(err, sftp.ErrSSHFxPermissionDenied), errors.Is(err, os.ErrPermission):
			// The library's own mapped error (it normalises the status to
			// os.ErrPermission): the code is the assertion, and the sentence
			// below is what a person reads.
		default:
			t.Fatalf("%s was refused as %v; want SSH_FX_PERMISSION_DENIED, which is how a mount answers", what, err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "permission denied") {
			t.Fatalf("%s says %q; the server's own sentence for EACCES is Permission denied", what, err)
		}
	}
	unchanged := func() {
		t.Helper()
		body, readErr := os.ReadFile(target) //nolint:gosec // a path the fixture just seeded under t.TempDir()
		if readErr != nil {
			t.Fatalf("read the loader target: %v", readErr)
		}
		if string(body) != legacy {
			t.Fatalf("the loader target changed to %q; the refusal must leave the file alone", body)
		}
	}

	// 1. A WRITE to the target, on a handle opened for writing WITHOUT
	// truncation: the file's bytes are the retirement's to replace, and the
	// mount is what says no.
	handle, err := fs.OpenFile(target, os.O_WRONLY)
	if err != nil {
		t.Fatalf("opening the loader target for writing must be allowed; the write is what a mount refuses: %v", err)
	}
	_, writeErr := handle.Write([]byte("a replacement the retirement wanted to put here"))
	_ = handle.Close()
	denied("a write to the loader target", writeErr)
	unchanged()

	// 2. The retirement's own shape: the staged temporary file writes fine, and
	// the RENAME onto the target is refused.
	staged := filepath.Join(home, ".nocx", "tmp", "retired-shell-integration.bash.abc")
	if err = os.MkdirAll(filepath.Dir(staged), 0o700); err != nil {
		t.Fatalf("create the staging directory: %v", err)
	}
	stage, err := fs.Create(staged)
	if err != nil {
		t.Fatalf("the staged file must be creatable: %v", err)
	}
	if _, err = stage.Write([]byte("retired stub")); err != nil {
		t.Fatalf("the staged write must be served: %v", err)
	}
	if err = stage.Close(); err != nil {
		t.Fatalf("close the staged file: %v", err)
	}
	denied("a rename onto the loader target", fs.Rename(staged, target))
	unchanged()

	// 2b. THE SHAPE THE PRODUCT ACTUALLY USES. pkg/sftp's server advertises
	// posix-rename@openssh.com, and internal/ssh's SFTPFS renames an existing
	// destination with it (SSH_FXP_EXTENDED), not with SSH_FXP_RENAME. A mount
	// that refused only the v3 request would let the real retirement through.
	posixStaged := filepath.Join(home, ".nocx", "tmp", "retired-shell-integration.bash.def")
	if err = os.WriteFile(posixStaged, []byte("retired stub"), 0o600); err != nil {
		t.Fatalf("stage the posix-rename source: %v", err)
	}
	denied("a posix-rename onto the loader target", fs.PosixRename(posixStaged, target))
	unchanged()

	// 3. Everything else under `.nocx` is served: the bundle publish writes the
	// generation files this way, and the launch carrier is written the same.
	other := filepath.Join(home, ".nocx", "integration", "gen-1", "nocx.bash")
	if err = os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
		t.Fatalf("create the generation directory: %v", err)
	}
	payload := "# the published generation\n"
	bundle, err := fs.Create(other)
	if err != nil {
		t.Fatalf("the bundle write must be served: %v", err)
	}
	if _, err = bundle.Write([]byte(payload)); err != nil {
		t.Fatalf("the bundle write must be served: %v", err)
	}
	if err = bundle.Close(); err != nil {
		t.Fatalf("close the bundle file: %v", err)
	}
	back, err := fs.Open(other)
	if err != nil {
		t.Fatalf("read the bundle back: %v", err)
	}
	got, err := io.ReadAll(back)
	_ = back.Close()
	if err != nil || string(got) != payload {
		t.Fatalf("the bundle read back %q (err %v), want %q", got, err, payload)
	}

	// 4. The read side is the host's: the untouched loader is still served.
	loader, err := fs.Open(target)
	if err != nil {
		t.Fatalf("the loader must still be readable: %v", err)
	}
	body, err := io.ReadAll(loader)
	_ = loader.Close()
	if err != nil || string(body) != legacy {
		t.Fatalf("the loader read back %q (err %v), want %q", body, err, legacy)
	}

	// 5. And the session the same host grants still runs what the person types.
	sess, err := client.NewSession()
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	out, err := sess.Output("printf 'RAN%s' \"$((6*7))\"")
	if err != nil {
		t.Fatalf("the shell on a host that refuses the retirement failed: %v", err)
	}
	if string(out) != "RAN42" {
		t.Fatalf("the shell printed %q, want %q", out, "RAN42")
	}
}

// TestParseInstallFault_RefusesAModeItDoesNotKnow keeps the switch honest: a
// typo must fail the run rather than stage no fault and leave a spec asserting
// about a host nobody has.
func TestParseInstallFault_RefusesAModeItDoesNotKnow(t *testing.T) {
	if _, err := parseInstallFault("diskfull"); err == nil {
		t.Fatal(`parseInstallFault accepted "diskfull"`)
	}
	got, err := parseInstallFault("")
	if err != nil {
		t.Fatalf("the empty mode must stage nothing, not fail: %v", err)
	}
	if got != installFaultNone {
		t.Fatalf("the empty mode parsed as %q, want none", got)
	}
	for _, mode := range []string{"disk-full", "noexec"} {
		if _, err := parseInstallFault(mode); err != nil {
			t.Fatalf("parseInstallFault(%q): %v", mode, err)
		}
	}
}
