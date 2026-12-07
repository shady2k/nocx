package main

import (
	"context"
	"os"
	"runtime"

	"github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/sudoask"
)

func openSudoBroker(ctx context.Context, exe string) (*sudoask.Broker, func()) {
	if runtime.GOOS != "linux" || coordinator.SelfUID() == 0 || exe == "" {
		return nil, func() {}
	}
	dir, err := os.MkdirTemp("", "nocx-sudo-")
	if err != nil {
		log.From(ctx).Warn("sudo ticket directory unavailable", "error", err)
		return nil, func() {}
	}
	broker, err := sudoask.New(sudoask.Config{
		Dir: dir, UID: coordinator.SelfUID(), Exe: exe, Peers: coordinator.SystemPeerCredentials{},
	})
	if err != nil {
		_ = os.Remove(dir)
		log.From(ctx).Warn("sudo ticket broker unavailable", "error", err)
		return nil, func() {}
	}
	return broker, func() {
		broker.Close()
		_ = os.Remove(dir)
	}
}
