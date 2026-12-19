//go:build !unix

package ssh

import "testing"

func startUnprivilegedOpenSSHSFTPFS(t *testing.T, _, _ string) (*SFTPFS, string) {
	t.Helper()
	return nil, "unprivileged UID isolation is unix-only"
}
