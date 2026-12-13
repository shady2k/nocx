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

// THE FLOOR IS THE V5 PAIR'S (ADR-dtdpvvyb, ALX-3802). This build's bridge
// speaks `davish-panel-v6` with the shared transport; the component that speaks
// `davish-panel-v3` over its one operation must be REPLACED by the cache, not
// launched and refused at the handshake. A build that never opens a panel on a
// machine with the old copy has a floor that lets that copy through, and the
// user sees a panel that does not start.
func TestTheFloorRefusesComponentsBeforeV5(t *testing.T) {
	t.Parallel()
	if MinimumComponent != "1.16.2-panel.8" {
		t.Fatalf("MinimumComponent = %q, want the clean-line component 1.16.2-panel.8", MinimumComponent)
	}
	if componentAtLeast("1.16.2-panel.7", MinimumComponent) {
		t.Fatal("the v5 component passes the v6 floor")
	}
	if componentAtLeast("1.16.0-panel.2", MinimumComponent) {
		t.Fatalf("the v3 component 1.16.0-panel.2 passes the floor %q; it must be replaced", MinimumComponent)
	}
	if componentAtLeast("1.16.1-panel.1", MinimumComponent) {
		t.Fatal("the first v4 build predates the embedded module bindings")
	}
	if componentAtLeast("1.16.1-panel.2", MinimumComponent) {
		t.Fatal("panel.2 passes the floor; it is the copy the design findings describe and must be replaced")
	}
	if componentAtLeast("1.16.1-panel.3", MinimumComponent) {
		t.Fatal("panel.3 passes the floor; its macOS artifact was the desktop application and must be replaced")
	}
	if componentAtLeast("1.16.1-panel.4", MinimumComponent) {
		t.Fatal("panel.4 passes the floor; it cannot use the v5 file transfer bridge")
	}
	if componentAtLeast("1.16.1-panel.5", MinimumComponent) {
		t.Fatal("panel.5 passes the floor; it was built from the retired fork tree and must be replaced")
	}
	if !componentAtLeast(MinimumComponent, MinimumComponent) {
		t.Fatalf("the floor %q does not admit itself", MinimumComponent)
	}
}

// THE FLOOR MAY BE ABSENT, AND AN UNNAMED VERSION IS NOT A PASS
// (nocx-e6kmg.44). A build with no delivery channel has no floor, so it refuses
// nothing; a copy that cannot name its own version has no answer to compare and
// is answered "too old", because the download is the only thing that can
// replace it.
func TestTheFloorRefusesAnUnnamedVersionAndOnlyWhenItExists(t *testing.T) {
	t.Parallel()
	if componentTooOld("1.16.0-panel.1", "") {
		t.Fatal("a build with no floor refused an old copy")
	}
	if componentTooOld("", "") {
		t.Fatal("a build with no floor refused a copy with no name")
	}
	if !componentTooOld("", MinimumComponent) {
		t.Fatal("a copy that cannot name its version passed a floor it cannot be compared with")
	}
	if componentTooOld(MinimumComponent, MinimumComponent) {
		t.Fatalf("the floor %q does not admit itself", MinimumComponent)
	}
	if !componentTooOld("1.16.2-panel.6", MinimumComponent) {
		t.Fatal("the previous clean-line copy passed the floor")
	}
	if componentTooOld("1.16.2-panel.10", MinimumComponent) {
		t.Fatal("a later copy on the same line was refused")
	}
}
