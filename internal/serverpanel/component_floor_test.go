package serverpanel

// THE COMPARISON THE FLOOR RESTS ON (ALX-3470). It is small on purpose, and it
// is the only place a component version is ordered: a version that compares
// wrongly either refuses a copy this build could run or launches one it cannot,
// and both failures are silent until a person opens the panel.

import "testing"

func TestComponentAtLeast(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		have, floor string
		want        bool
	}{
		{"1.16.0-panel.2", "1.16.0-panel.2", true},
		{"1.16.0-panel.3", "1.16.0-panel.2", true},
		{"1.16.0-panel.10", "1.16.0-panel.2", true}, // numbers, not text
		{"1.16.0-panel.1", "1.16.0-panel.2", false},
		{"1.16.0-panel", "1.16.0-panel.2", false},  // a version that runs out first is older
		{"1.16.1-panel.0", "1.16.0-panel.2", true}, // the patch beats the label
		{"2.0.0", "1.16.0-panel.2", true},
		{"1.9.9", "1.16.0", false},    // 9 is less than 16
		{"1.16.0-rc", "1.16.0", true}, // a word where the floor has nothing
		{"", "1.16.0-panel.2", false},
	} {
		if got := componentAtLeast(tc.have, tc.floor); got != tc.want {
			t.Fatalf("componentAtLeast(%q, %q) = %v, want %v", tc.have, tc.floor, got, tc.want)
		}
	}
}
