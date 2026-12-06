//go:build !linux && !darwin

package sudoask

import "errors"

// There is no sudo askpass channel on a platform whose peer credentials this
// repository does not read: every ticket is refused rather than trusted blind.
func ownerUID(string) (uint32, error) { return 0, errors.New("sudoask: unsupported platform") }
