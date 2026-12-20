//go:build linux || darwin

// Command sandboxprobe checks the host's native offline launcher with disposable fixtures.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/shady2k/nocx/internal/sandbox"
)

func main() {
	if err := sandbox.Probe(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_, _ = fmt.Fprintln(os.Stdout, "PASS: native shell, private HOME and TMPDIR, file grants, IPv4 and IPv6 host TCP denial")
}
