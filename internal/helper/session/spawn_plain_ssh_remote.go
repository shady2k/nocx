//go:build !nocx_local_ssh

package session

import (
	"errors"

	"github.com/shady2k/nocx/internal/helper/proto"
)

var errPlainSSHLocalOnly = errors.New("system SSH is only available on this machine's helper")

func validatePlainSpawn(p proto.SpawnParams) error {
	if p.PlainSSH != nil {
		return errPlainSSHLocalOnly
	}
	return nil
}

func (*LocalSpawner) spawnPlainSSH(SpawnRequest) (Process, error) {
	return nil, errPlainSSHLocalOnly
}
