package assistant

import (
	"slices"
	"testing"
)

func TestLocalSudoArguments(t *testing.T) {
	for _, tc := range []struct {
		line  string
		args  []string
		quiet bool
	}{
		{"sudo id -u", []string{"id", "-u"}, false},
		{"sudo printf '%s' 'a b' 2>/dev/null", []string{"printf", "%s", "a b"}, true},
		{"/usr/bin/sudo id -u", []string{"id", "-u"}, false},
		{"sudo -S id -u", nil, false},
		{"sudo -k id -u", nil, false},
		{"sudo -n id -u", nil, false},
		{"sudo id -u | sort", nil, false},
		{"sudo id -u &", nil, false},
		{"sudo printf $USER", nil, false},
		{"sudo id -u </tmp/password", nil, false},
		{"sudo id -u 2>/tmp/error", nil, false},
		{"env sudo id -u", nil, false},
		{"./sudo id -u", nil, false},
	} {
		t.Run(tc.line, func(t *testing.T) {
			got, quiet := LocalSudoArguments(tc.line)
			if !slices.Equal(got, tc.args) || quiet != tc.quiet {
				t.Fatalf("got %q, quiet=%t; want %q, quiet=%t", got, quiet, tc.args, tc.quiet)
			}
		})
	}
}

func TestRemoteSudoCommandIsExplicitAndLiteral(t *testing.T) {
	for command, want := range map[string]bool{
		"sudo -A id":                         true,
		"/usr/bin/sudo -A id -u 2>/dev/null": true,
		"sudo id":                            false,
		"sudo id -A":                         false,
		"sudo -A -u root id":                 false,
		"sudo -A id; true":                   false,
		"sudo -A id$(true)":                  false,
		"ssh host sudo -A id":                false,
	} {
		if got := IsRemoteSudoCommand(command); got != want {
			t.Errorf("IsRemoteSudoCommand(%q) = %v, want %v", command, got, want)
		}
	}
}
