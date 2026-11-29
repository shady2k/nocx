package app

import (
	"context"
	"testing"
)

func TestHostedOpenWithoutInstalledHelperDoesNotInstall(t *testing.T) {
	stand := startFarPaneStand(t)
	provider := stand.reg.install.(*fakeLaneProvider)
	opened, selected, err := stand.reg.OpenHosted(context.Background(), farPaneConfig(), "no-install")
	if opened.Session != nil {
		t.Cleanup(func() { _ = opened.Session.Close() })
	}
	provider.mu.Lock()
	fs := provider.install
	provider.mu.Unlock()
	if fs != nil && fs.uploadCount() != 0 {
		t.Errorf("opening without an installed helper uploaded %d payloads before the shell existed", fs.uploadCount())
	}
	if err != nil || selected {
		t.Errorf("missing helper should fall through to the local SSH shell: selected=%v err=%v", selected, err)
	}
}
