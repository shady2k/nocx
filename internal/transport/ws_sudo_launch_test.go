package transport

import "testing"

func TestSudoLaunchWaitsForAuthenticatedStart(t *testing.T) {
	for _, tc := range []struct {
		name       string
		nextOpen   bool
		revoke     bool
		foreground bool
		want       bool
	}{
		{name: "start then matching foreground", nextOpen: true, foreground: true, want: true},
		{name: "start then different foreground", nextOpen: true},
		{name: "attempt closed first", foreground: true},
		{name: "ticket revoked first", nextOpen: true, revoke: true, foreground: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			revoked := make(chan struct{})
			reads := 0
			got := awaitSudoLaunch(revoked, func() (bool, bool) {
				reads++
				if reads == 1 {
					if tc.revoke {
						close(revoked)
					}
					return true, false
				}
				return tc.nextOpen, tc.nextOpen
			}, func() bool {
				if reads < 2 {
					t.Error("foreground checked before the authenticated start")
				}
				return tc.foreground
			})
			if got != tc.want {
				t.Errorf("launch allowed = %t, want %t", got, tc.want)
			}
		})
	}
}
