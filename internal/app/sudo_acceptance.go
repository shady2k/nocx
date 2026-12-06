package app

import (
	"fmt"
	"os"
	"runtime"

	coord "github.com/shady2k/nocx/internal/coordinator"
	"github.com/shady2k/nocx/internal/sudoask"
)

// WithSudoAcceptance enables only the opt-in, local Linux acceptance backend.
func WithSudoAcceptance(enabled bool) Option {
	return func(o *optionSet) { o.sudoAcceptance = enabled }
}

func (a *App) startSudoAcceptance() error {
	exe := a.localHelper.installedHelperBinary()
	if runtime.GOOS != "linux" || coord.SelfUID() == 0 || exe == "" {
		return fmt.Errorf("sudo acceptance requires a non-root Linux account and the installed helper")
	}
	dir, err := os.MkdirTemp("", "nocx-sudo-")
	if err != nil {
		return err
	}
	a.Transport.SetSudoPasswordBroker(func(p sudoask.Presenter) *sudoask.Broker {
		var broker *sudoask.Broker
		broker, err = sudoask.New(sudoask.Config{
			Dir: dir, UID: coord.SelfUID(), Exe: exe,
			Peers: coord.SystemPeerCredentials{}, Presenter: p,
		})
		return broker
	})
	if err != nil {
		_ = os.Remove(dir)
		return err
	}
	a.sudoTicketDir = dir
	return nil
}
