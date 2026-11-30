//go:build !nocx_local_ssh

package session

import (
	"errors"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestRemoteHelperRefusesPlainSSHBeforeAllocatingASession(t *testing.T) {
	params := proto.SpawnParams{
		PlainSSH: &proto.PlainSSHLaunch{Alias: "workbox", Port: 2222},
	}
	if err := validatePlainSpawn(params); !errors.Is(err, errPlainSSHLocalOnly) {
		t.Fatalf("remote helper accepted system SSH: %v", err)
	}
	if _, err := (&LocalSpawner{}).Spawn(SpawnRequest{PlainSSH: params.PlainSSH}); !errors.Is(err, errPlainSSHLocalOnly) {
		t.Fatal("remote helper started a system SSH process")
	}
}
