//go:build unix && !linux && !darwin

package hostsvc

import "syscall"

func statChangeTime(*syscall.Stat_t) int64 { return 0 }
