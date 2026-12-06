//go:build linux && nocx_sudo_acceptance && !release

package main

import (
	"os"
	"os/user"
)

func sudoAcceptanceEnabled() bool {
	account := os.Getenv("NOCX_E2E_SUDO_ACCOUNT")
	current, err := user.Current()
	return err == nil && account != "" && current.Username == account && current.Uid != "0"
}
