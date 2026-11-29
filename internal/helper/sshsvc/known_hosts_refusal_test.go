//go:build nocx_local_ssh

package sshsvc

// The coordinator's "the store does not parse" refusal is REBUILT here as the
// typed error this package's carrier refuses on.
//
// It is the mirror of internal/app's hostKeyErrorFromHelperRefusal, and the
// stakes are the same: Go values do not cross the helper's wire, so the fact
// arrives as a code. A helper that forwarded the refusal unchanged would fail
// its handshake with an opaque error, the carrier would read that as a lost
// link, and a file nobody can read would be re-dialled until somebody stopped
// it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/ssh"
)

func TestAKnownHostsRefusalIsRebuiltAsTheTypedError(t *testing.T) {
	details, err := json.Marshal(proto.KnownHostsFailure{Path: "/home/dev/.ssh/known_hosts", Line: 7})
	if err != nil {
		t.Fatalf("details: %v", err)
	}
	refusal := &proto.Refusal{
		Code:    proto.ErrCodeKnownHostsInvalid,
		Message: "known_hosts /home/dev/.ssh/known_hosts:7 does not parse: illegal base64 data",
		Details: details,
	}

	got := knownHostsErrorFromRefusal(fmt.Errorf("ssh: handshake failed: %w", refusal))
	var typed *ssh.ErrKnownHostsParse
	if !errors.As(got, &typed) {
		t.Fatalf("answer is %T (%v), want *ssh.ErrKnownHostsParse", got, got)
	}
	if typed.Path != "/home/dev/.ssh/known_hosts" || typed.Line != 7 {
		t.Fatalf("typed error names %s:%d, want /home/dev/.ssh/known_hosts:7", typed.Path, typed.Line)
	}
	// The coordinator's sentence survives, so the pane's own message can name
	// the line a person edits.
	if typed.Error() == "" {
		t.Fatal("the rebuilt error says nothing")
	}
	// AND IT IS NOT THE OTHER ANSWER: first contact is a question for a
	// person, and this must never raise that sheet.
	var unknown *ssh.ErrUnknownHostKey
	if errors.As(got, &unknown) {
		t.Fatal("an unreadable store was rebuilt as first contact")
	}
}

func TestEveryOtherRefusalIsLeftAlone(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"another code", &proto.Refusal{Code: proto.ErrCodeNoAuthChannel, Message: "nowhere to ask"}},
		{"no code at all", &proto.Refusal{Message: "something else"}},
		{"not a refusal", errors.New("ssh: handshake failed: connection reset")},
	}
	for _, tc := range cases {
		got := knownHostsErrorFromRefusal(tc.err)
		var typed *ssh.ErrKnownHostsParse
		if errors.As(got, &typed) {
			t.Errorf("%s: became a known_hosts parse error (%v)", tc.name, got)
		}
		if !errors.Is(got, tc.err) {
			t.Errorf("%s: the error was replaced rather than returned: %v", tc.name, got)
		}
	}
}
