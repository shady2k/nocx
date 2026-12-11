//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package fsatomic

import (
	"errors"
	"os"
)

// LockExclusive is unavailable on platforms without the fallback identity store.
func LockExclusive(string) (*os.File, error) {
	return nil, errors.ErrUnsupported
}
