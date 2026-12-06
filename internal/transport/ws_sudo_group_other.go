//go:build !linux

package transport

func processInGroup(_, _ int) bool { return false }
