//go:build unix

package ssh

import (
	"fmt"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
	"testing"
)

func startUnprivilegedOpenSSHSFTPFS(t *testing.T, serverBin, workDir string) (*SFTPFS, string) {
	t.Helper()
	acct, err := user.Lookup("nobody")
	if err != nil {
		return nil, fmt.Sprintf("unprivileged nobody user unavailable under root: %v", err)
	}
	uid, uerr := strconv.ParseUint(acct.Uid, 10, 32)
	gid, gerr := strconv.ParseUint(acct.Gid, 10, 32)
	if uerr != nil || gerr != nil || uid == 0 {
		return nil, fmt.Sprintf("invalid nobody uid/gid (%q/%q)", acct.Uid, acct.Gid)
	}
	fsys, startErr := startOpenSSHSFTPFSWithProcAttr(t, serverBin, workDir, func(cmd *exec.Cmd) {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{
				Uid: uint32(uid),
				Gid: uint32(gid),
			},
		}
	})
	if startErr != nil {
		return nil, fmt.Sprintf("cannot start unprivileged sftp-server under euid 0: %v", startErr)
	}
	return fsys, ""
}
