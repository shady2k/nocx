package app

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/hostmode"
)

func TestLocalNetworkOpenRefusalOverTheWireConformsToContract(t *testing.T) {
	for _, tc := range []struct {
		name    string
		details json.RawMessage
		waits   bool
	}{
		{name: "direct LAN TCP refusal", details: json.RawMessage(`{"directLocalNetwork":true}`), waits: true},
		{name: "ordinary unreachable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stand := newHelperOpenStand(t, hostOnThisMachine, true, hostmode.Raw)
			stand.localSpawner.refuseSSH(&proto.Refusal{
				Code: string(proto.ProbeUnreachable), Message: "dial tcp: connect: no route to host", Details: tc.details,
			})
			conn, paneID := seedPane(t, stand.app)
			spec := stand.openSpec(paneID)
			spec.Host = "nas.home.arpa"
			var release *gateArm
			if tc.waits {
				release = stand.localGate.arm(proto.OpReleaseConnection)
				defer release.releaseNow()
			}
			writeOpenOverWS(t, conn, spec, 3)
			if release != nil {
				select {
				case releasedPane := <-release.entered:
					if releasedPane != paneID {
						t.Fatalf("released the hold for %q, want %q", releasedPane, paneID)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the failed open left its provisional helper hold in place")
				}
				release.releaseNow()
			}
			if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			for {
				kind, raw, readErr := conn.ReadMessage()
				if readErr != nil {
					t.Fatal(readErr)
				}
				if kind != websocket.TextMessage {
					continue
				}
				var answer struct {
					ID    int             `json:"id"`
					Error json.RawMessage `json:"error"`
				}
				if decodeErr := json.Unmarshal(raw, &answer); decodeErr != nil || answer.ID != 3 {
					continue
				}
				var data struct {
					Code int `json:"code"`
					Data struct {
						Reason string `json:"reason"`
					} `json:"data"`
				}
				if decodeErr := json.Unmarshal(answer.Error, &data); decodeErr != nil {
					t.Fatalf("open did not return an error: %s (%v)", raw, decodeErr)
				}
				if !tc.waits {
					if data.Code == -32016 || data.Data.Reason == "local-network-unreachable" {
						t.Fatalf("ordinary unreachable response acquired a wait: %s", answer.Error)
					}
					return
				}
				if data.Code != -32016 || data.Data.Reason != "local-network-unreachable" {
					t.Fatalf("open lost the helper's local-network refusal: %s", answer.Error)
				}
				compiler := jsonschema.NewCompiler()
				schema, compileErr := compiler.Compile(filepath.Join("..", "..", "contracts", "open.localNetwork.schema.json"))
				if compileErr != nil {
					t.Fatal(compileErr)
				}
				var payload any
				if decodeErr := json.Unmarshal(answer.Error, &payload); decodeErr != nil {
					t.Fatal(decodeErr)
				}
				if validationErr := schema.Validate(payload); validationErr != nil {
					t.Fatalf("open error %s: %v", answer.Error, validationErr)
				}
				return
			}
		})
	}
}
