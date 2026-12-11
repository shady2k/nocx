package transport

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/ssh"
)

type helperPrunerFunc func(context.Context, HelperUninstallRoute, string, string) (int, int, error)

func (f helperPrunerFunc) PruneHelpers(ctx context.Context, route HelperUninstallRoute, fingerprint, path string) (int, int, error) {
	return f(ctx, route, fingerprint, path)
}

func TestShellFootprintHelperPrune_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "shell.footprint.helperPrune.schema.json")
	validateJSON(t, schema, mustMarshal(shellFootprintHelperPruneResult{}), "empty cleanup")
	validateJSON(t, schema, mustMarshal(shellFootprintHelperPruneResult{Removed: 11, Busy: 1}), "partial cleanup")
}

func TestShellFootprintHelperPrune_OverTheWireConformsToContract(t *testing.T) {
	const fingerprint = "SHA256:test"
	const path = "/home/pi/.nocx/helper/current"
	_, logger := logtest.New(t)
	ws := newSSHTestServer(logger, newRegWithStub(logger), WithProfileResolver(&openProfileResolver{host: "pi@192.0.2.93"}),
		WithRemoteHelperPruner(helperPrunerFunc(func(_ context.Context, route HelperUninstallRoute, fp, dir string) (int, int, error) {
			var cfg ssh.ConnectConfig
			for _, option := range route.Options {
				option(&cfg)
			}
			if fp != fingerprint || dir != path || route.Host != "pi@192.0.2.93" || cfg.User != "test" || cfg.HostKeyFingerprint != fingerprint {
				t.Errorf("wrong cleanup route: %q %q %q", route.Host, fp, dir)
			}
			return 10, 1, nil
		})))
	if err := ws.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Stop(context.Background()) })
	conn := connectWS(t, ws)
	defer func() { _ = conn.Close() }()
	resp := vaultCall(t, conn, "shell.footprint.helperPrune", map[string]any{
		"profileId": "p_01", "fingerprint": fingerprint, "path": path,
	}, 1)
	if resp.Error != nil {
		t.Fatalf("cleanup: %+v", resp.Error)
	}
	validateJSON(t, loadSchema(t, "shell.footprint.helperPrune.schema.json"), resp.Result, "cleanup over the socket")
	var got shellFootprintHelperPruneResult
	if err := json.Unmarshal(resp.Result, &got); err != nil || got.Removed != 10 || got.Busy != 1 {
		t.Fatalf("cleanup = %+v, %v", got, err)
	}
}
