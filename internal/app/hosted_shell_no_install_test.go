package app

import (
	"context"
	"testing"
)

func TestHostedOpenWithoutAHelperConnectionDoesNotSpawnOrInstall(t *testing.T) {
	stand := startFarPaneStand(t)
	provider, ok := stand.reg.install.(*fakeLaneProvider)
	if !ok {
		t.Fatalf("install provider = %T, want *fakeLaneProvider", stand.reg.install)
	}
	opened, selected, err := stand.reg.OpenHosted(context.Background(), farPaneConfig(), "no-install")
	if err == nil || !selected || opened.Session != nil {
		t.Fatalf("selected=%v session=%v err=%v, want a refused helper open", selected, opened.Session, err)
	}
	provider.mu.Lock()
	fs := provider.install
	provider.mu.Unlock()
	if fs != nil && fs.uploadCount() != 0 {
		t.Errorf("opening without an installed helper uploaded %d payloads before the shell existed", fs.uploadCount())
	}
}
