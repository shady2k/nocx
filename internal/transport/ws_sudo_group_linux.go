package transport

import "golang.org/x/sys/unix"

func processInGroup(pid, want int) bool {
	actual, err := unix.Getpgid(pid)
	return err == nil && actual == want
}
