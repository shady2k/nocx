//go:build nocx_local_ssh

package ssh

// A known_hosts file that does not parse is NOT an empty store.
//
// The read path used to degrade a file knownhosts.New refuses into
// unknownHostKeyError, which is the same answer a host nobody has trusted gets:
// every host on the machine reads as first contact, so nocx offers the mild
// "new host" accept for a store whose meaning it never established. These are
// the two half-tests that end that: with a malformed line anywhere in the file
// the dial fails closed with a typed error naming the file and the line, and it
// sends no sign-in attempt; with a store that parses, the recorded key verifies
// and the connection is made normally.
//
// The failure is counted at the server, not inferred from the error: a host-key
// decision inside the key exchange ends the handshake before the first
// SSH_MSG_USERAUTH_REQUEST, so "zero auth signatures" is a number the peer
// observed.

import (
	"context"
	"errors"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// dialFixtureOnce dials srv through the callback this client's store yields,
// exactly as the helper's dial does, and answers the dial's error.
func dialFixtureOnce(t *testing.T, client *RealClient, srv *testSSHServer) error {
	t.Helper()
	cb, err := client.hostKeyCallbackFor("")
	if err != nil {
		return err
	}
	host, portText, err := net.SplitHostPort(srv.addr)
	if err != nil {
		t.Fatalf("split %q: %v", srv.addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("port %q: %v", portText, err)
	}
	conn, err := client.DialAuth(context.Background(), PooledSpec{
		Host: host,
		Port: port,
		User: "test",
		Config: &gossh.ClientConfig{
			User:            "test",
			Auth:            []gossh.AuthMethod{gossh.PublicKeys(srv.userSigner)},
			HostKeyCallback: cb,
			Timeout:         10 * time.Second,
		},
	})
	if err != nil {
		return err
	}
	return conn.Close()
}

// TestDialRefusesUnparseableKnownHosts is the failure half: the target's key IS
// recorded and valid, and a malformed line for another host makes the whole
// store meaningless. The dial must refuse, name the file and the line, and
// never ask a person to trust anything — an accepted key would be recorded into
// the same file that cannot be read.
func TestDialRefusesUnparseableKnownHosts(t *testing.T) {
	srv := startTestSSHServer(t)
	defer srv.close()

	store := sshHome(t)
	valid := knownhosts.Line([]string{srv.addr}, srv.hostSigner.PublicKey())
	malformed := "db.example.com ssh-ed25519 not-base64!!"
	if err := os.WriteFile(store, []byte(valid+"\n"+malformed+"\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", store, err)
	}
	client := newTrustClient(t)

	err := dialFixtureOnce(t, client, srv)
	if err == nil {
		t.Fatal("a known_hosts file that does not parse was read as a store")
	}

	var parseErr *ErrKnownHostsParse
	if !errors.As(err, &parseErr) {
		t.Fatalf("dial failed with %T (%v), want *ErrKnownHostsParse", err, err)
	}
	if parseErr.Path != store {
		t.Errorf("parse error names %q, want %q", parseErr.Path, store)
	}
	if parseErr.Line != 2 {
		t.Errorf("parse error names line %d, want 2 (the malformed line)", parseErr.Line)
	}
	if !errors.Is(err, parseErr) {
		t.Errorf("the error does not carry the typed parse error as its cause: %v", err)
	}

	// THE PROMPT THIS REPLACES. First contact is a question for a person; a
	// store nobody can read is not, and answering it with the accept sheet is
	// how a parse error turned every host into a new one.
	var unknown *ErrUnknownHostKey
	if errors.As(err, &unknown) {
		t.Fatalf("a parse error was reported as first contact: %v", unknown)
	}

	// FAIL CLOSED BEFORE AUTHENTICATION: the server judged no key, so no
	// signature for this connection ever left the client.
	if got := srv.authAttemptCount(); got != 0 {
		t.Fatalf("the server judged %d sign-in attempts over an unreadable store, want 0", got)
	}
}

// TestDialVerifiesTheRecordedKeyWithAValidStore is the paired normal case: the
// same dial, the same fixture server, a store that parses. The recorded key is
// the host's, so the connection is made — which is what proves the refusal
// above is about the malformed line and not about dialing at all.
func TestDialVerifiesTheRecordedKeyWithAValidStore(t *testing.T) {
	srv := startTestSSHServer(t)
	defer srv.close()

	store := sshHome(t)
	line := knownhosts.Line([]string{srv.addr}, srv.hostSigner.PublicKey())
	if err := os.WriteFile(store, []byte(line+"\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", store, err)
	}
	client := newTrustClient(t)

	if err := dialFixtureOnce(t, client, srv); err != nil {
		t.Fatalf("the recorded key did not verify: %v", err)
	}
	if got := srv.authAttemptCount(); got == 0 {
		t.Fatal("the connection was made without the server judging a sign-in")
	}
}

// TestCheckHostKeyReportsAnUnreadableStore is the coordinator's half, asserted
// directly: CheckHostKey is what answers a helper's verify-host-key ask, and a
// store that does not parse must come back as the typed error rather than as
// ErrUnknownHostKey — the helper decides "prompt a person" from exactly that
// distinction.
func TestCheckHostKeyReportsAnUnreadableStore(t *testing.T) {
	store := sshHome(t)
	offered := generateSigner(t).PublicKey()
	valid := knownhosts.Line([]string{"127.0.0.1"}, offered)
	if err := os.WriteFile(store, []byte(valid+"\n"+"broken-line-with-no-fields *\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", store, err)
	}
	client := newTrustClient(t)

	err := client.CheckHostKey("127.0.0.1:22", offered.Marshal())
	var parseErr *ErrKnownHostsParse
	if !errors.As(err, &parseErr) {
		t.Fatalf("CheckHostKey answered %T (%v), want *ErrKnownHostsParse", err, err)
	}
	if parseErr.Path != store || parseErr.Line != 2 {
		t.Fatalf("parse error names %s:%d, want %s:2", parseErr.Path, parseErr.Line, store)
	}
}
