package serverpanel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The protocol ADR-95c7kv0s decided, spelled once here. A version bump is a
// deliberate act: it moves bridgeVersion and this line together, and the
// decision that authorized it.
const decidedProtocol = "davish-panel-v4"

// ComponentProtocol is what a downloaded component must declare in its signed
// manifest; bridgeVersion is what the bridge authenticates its child with. They
// are two ends of ONE protocol, and they disagreed once: the bridge spoke v3
// while component.go still announced v2, so a v3 component was refused at
// install and a v2 component was refused at `hello` — the panel could not work
// either way (ALX-3333). This test is the single place that says the ends meet.
//
// It fails if either spelling drifts: ComponentProtocol alone (a literal coming
// back into component.go), or bridgeVersion alone (a version bump nobody
// decided), because both are checked against the same recorded decision.
func TestComponentProtocolIsTheBridgeProtocol(t *testing.T) {
	t.Parallel()

	if bridgeVersion != decidedProtocol {
		t.Errorf("bridgeVersion = %q, want %q", bridgeVersion, decidedProtocol)
	}
	if ComponentProtocol != decidedProtocol {
		t.Errorf("ComponentProtocol = %q, want %q", ComponentProtocol, decidedProtocol)
	}
}

// The wire contract is the third spelling of the same protocol, and a schema is
// data: nothing in the compiler compares it with the constant the bridge sends.
// A `const` that disagrees with the code that produces the frame describes a
// protocol no build speaks, which is how the two literals above started.
func TestBridgeContractDeclaresTheBridgeProtocol(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "serverpanel", "bridge.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	// shady2k/davish panel-v1.16.1-panel.2 (20e900174689aec3b094c216b1cb69ba02a91a33).
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != "3c31b46c5dd93b9fd5e1e935bad0b9b036afbe5d629f18c7a7b85db2125fb60b" {
		t.Fatalf("vendored Davish bridge schema digest = %s", got)
	}
	var schema struct {
		Defs map[string]struct {
			Properties struct {
				Version struct {
					Const string `json:"const"`
				} `json:"version"`
			} `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}

	for _, def := range []string{"helloRequest", "helloResponse"} {
		got := schema.Defs[def].Properties.Version.Const
		if got != ComponentProtocol {
			t.Errorf("contracts/serverpanel/bridge.schema.json %s.version = %q, want %q", def, got, ComponentProtocol)
		}
	}
}
