package farhelper

import (
	"testing"

	"github.com/shady2k/nocx/internal/hostconn"
)

func TestInstallAdmissionRequiresBothShellReadinessAndHealthyQuality(t *testing.T) {
	for _, tc := range []struct {
		name               string
		ready, slow, start bool
	}{
		{name: "pending shell"},
		{name: "slow confirmed shell", ready: true, slow: true},
		{name: "healthy confirmed shell", ready: true, start: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := decisionState{
				conn:     Connection{State: hostconn.Connected, ShellReady: tc.ready, Slow: tc.slow},
				haveConn: true, phase: phaseDeciding, platform: &Platform{}, found: true,
			}
			_, fx := transition(s, event{kind: eventTick})
			if fx.start != tc.start || (fx.start && fx.step != stepInstall) {
				t.Fatalf("decision effects = %+v, want start install = %v", fx, tc.start)
			}
		})
	}
}
