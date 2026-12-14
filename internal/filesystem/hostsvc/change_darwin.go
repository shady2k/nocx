package hostsvc

import "syscall"

func statChangeTime(stat *syscall.Stat_t) int64 { return stat.Ctimespec.Nano() }
