//go:build !linux || (!nocx_sudo_acceptance && !release)

package main

func sudoAcceptanceEnabled() bool { return false }
