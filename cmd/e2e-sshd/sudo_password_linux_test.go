package main

import (
	"crypto/rand"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/shellintegration"
	gossh "golang.org/x/crypto/ssh"
)

// Run on a disposable Linux box, as an account that sudoers requires to
// authenticate. NOCX_SUDOASK_PW_FILE names a mode-0600 file with that account's
// PAM password. The SSH fixture runs commands as its own UID.
func TestFixtureSeparatesSSHAndRealSudoPasswords(t *testing.T) {
	if os.Getenv("NOCX_SUDOASK_REAL_SUDO") != "1" {
		t.Skip("requires a disposable account with password-authenticated sudo")
	}
	if os.Geteuid() == 0 {
		t.Fatal("the fixture must run as the unprivileged account")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	sudoSecret, err := os.ReadFile(os.Getenv("NOCX_SUDOASK_PW_FILE"))
	if err != nil {
		t.Fatal(err)
	}
	sudoPassword := strings.TrimSuffix(string(sudoSecret), "\n")
	loginPassword := rand.Text()
	if sudoPassword == "" || sudoPassword == loginPassword || strings.ContainsAny(sudoPassword, "\r\n\x00") {
		t.Fatal("the fixture requires a distinct one-line PAM password")
	}
	t.Setenv("LC_ALL", "C")

	hostSigner, _, _, err := signer()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go acceptor(listener, serverFaults{}, perConnection(newHostKeyRing(hostSigner), func(net.Conn) connConfig {
		return connConfig{
			password:      loginPassword,
			algorithms:    modernPubkeyAlgorithms,
			onAuthAttempt: func() {},
		}
	}))

	dialPassword := func(password string) (*gossh.Client, error) {
		return gossh.Dial("tcp", listener.Addr().String(), &gossh.ClientConfig{
			User:            account.Username,
			Auth:            []gossh.AuthMethod{gossh.Password(password)},
			HostKeyCallback: gossh.FixedHostKey(hostSigner.PublicKey()),
			Timeout:         5 * time.Second,
		})
	}
	// Establish that the fixture is reachable and trusts the pinned host key
	// before treating a failed handshake as evidence of password separation.
	client, err := dialPassword(loginPassword)
	if err != nil {
		t.Fatalf("SSH rejected its login password: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	rejected, err := dialPassword(sudoPassword)
	if err == nil {
		_ = rejected.Close()
		t.Fatal("SSH accepted the sudo password")
	}
	if !strings.Contains(err.Error(), "unable to authenticate") {
		t.Fatalf("wanted SSH authentication refusal, got %v", err)
	}

	run := func(t *testing.T, command string) (string, int) {
		t.Helper()
		session, sessionErr := client.NewSession()
		if sessionErr != nil {
			t.Fatal(sessionErr)
		}
		defer func() { _ = session.Close() }()
		raw, runErr := session.CombinedOutput(command)
		output := string(raw)
		if strings.Contains(output, loginPassword) || strings.Contains(output, sudoPassword) {
			t.Fatal("a test password reached SSH session output")
		}
		if runErr == nil {
			return output, 0
		}
		var exit *gossh.ExitError
		if !errors.As(runErr, &exit) {
			t.Fatalf("SSH command failed without a remote exit status: %v", runErr)
		}
		return output, exit.ExitStatus()
	}

	uid, status := run(t, "id -u")
	if status != 0 || strings.TrimSpace(uid) != account.Uid {
		t.Fatal("SSH fixture did not start the command as the PAM account")
	}
	if _, status := run(t, "sudo -n -k id -u"); status == 0 {
		t.Fatal("the fixture account can sudo without authenticating")
	}
	if output, status := run(t, "env -u SUDO_ASKPASS sudo -A -k id -u"); status != 1 ||
		!strings.Contains(output, "no askpass program specified") {
		t.Fatalf("expected sudo to refuse with no askpass program (exit %d)", status)
	}

	// These fixture-only askpass executables send their stdout to sudo's
	// private pipe. The SSH session carries only the command and its output.
	for _, tc := range []struct {
		name     string
		password string
		accept   bool
	}{
		{name: "pam", password: sudoPassword, accept: true},
		{name: "ssh login", password: loginPassword},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			passFile := filepath.Join(dir, "password")
			if writeErr := os.WriteFile(passFile, []byte(tc.password+"\n"), 0o600); writeErr != nil {
				t.Fatal(writeErr)
			}
			askpass := filepath.Join(dir, "askpass")
			// #nosec G306 -- sudo executes this script, which holds no secret.
			if writeErr := os.WriteFile(askpass, []byte("#!/bin/sh\nexec cat -- \"${0%/*}/password\"\n"), 0o700); writeErr != nil {
				t.Fatal(writeErr)
			}
			output, status := run(t, "SUDO_ASKPASS="+shellintegration.ShellQuote(askpass)+" sudo -A -k id -u")
			if tc.accept {
				if status != 0 || strings.TrimSpace(output) != "0" {
					t.Fatalf("sudo rejected its PAM password (exit %d)", status)
				}
			} else if status != 1 || !strings.Contains(output, "incorrect password") {
				t.Fatalf("expected PAM rejection of the SSH password (exit %d)", status)
			}
		})
	}
}
