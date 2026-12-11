package app

// A REFUSAL'S WORDS COME FROM THE STEP THE DIAL NAMED (ALX-3630 review).
//
// The end-to-end tests drive a real route and read the sentence a person would
// get; this one pins the two things they cannot separate on a route whose hops
// hold the same kind of credential: WHICH step the position selects, and WHICH
// arm's words describe it. The third hop here holds a key FILE and the first a
// stored password, so a position that resolves to the wrong step says so in the
// vocabulary as well as in the number.

import (
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/ssh"
)

func routeWithTwoDifferentHops() *ssh.ConnectConfig {
	return &ssh.ConnectConfig{
		User: "dev", AuthMode: "publicKey", KeySecretID: "sec:key:destination",
		JumpHost: "first.example",
		JumpConfig: &ssh.ConnectConfig{
			User: "j1", AuthMode: "password", SecretID: "sec:password:first",
			JumpHost: "second.example",
			JumpConfig: &ssh.ConnectConfig{
				User: "j2", AuthMode: "publicKey", KeyFile: "/home/j2/.ssh/id_ed25519",
			},
		},
	}
}

func TestARouteRefusalTakesItsWordsFromTheStepTheDialNamed(t *testing.T) {
	cfg := routeWithTwoDifferentHops()
	for _, test := range map[string]struct {
		failed *ssh.ErrAuthFailed
		want   []string
		deny   []string
	}{
		"the first hop, which holds a password": {
			failed: &ssh.ErrAuthFailed{User: "j1", Host: "first.example", Jump: 1},
			want:   []string{"for j1@first.example, the first jump host of this route", "the password stored in the Vault was not accepted"},
			deny:   []string{"the second jump host", "the key file this connection names"},
		},
		"the second hop, reached through it": {
			failed: &ssh.ErrAuthFailed{User: "j2", Host: "second.example", Jump: 2},
			want:   []string{"for j2@second.example, the second jump host of this route", "the key file this connection names"},
			deny:   []string{"the first jump host", "the password stored in the Vault"},
		},
		"the destination": {
			failed: &ssh.ErrAuthFailed{User: "dev", Host: "web.example"},
			want:   []string{"for dev@web.example — the key stored in the Vault was not accepted"},
			deny:   []string{"jump host of this route"},
		},
	} {
		ctx, _ := logtest.New(t)
		got := paneAuthRejection(ctx, cfg, "dev", "web.example", test.failed).Error()
		for _, part := range test.want {
			if !strings.Contains(got, part) {
				t.Errorf("%s: the sentence does not say %q: %s", t.Name(), part, got)
			}
		}
		for _, part := range test.deny {
			if strings.Contains(got, part) {
				t.Errorf("%s: the sentence says %q, which belongs to another step: %s", t.Name(), part, got)
			}
		}
	}
}
