package main

// The install faults of design §10's "Shell:" row — a host whose disk is full,
// and a host that cannot execute what it accepted — staged by the server rather
// than by the wire.
//
// WHY THE SERVER. C9 says the helper installs in the background and never on the
// way to a shell; Q7 and C2 say the raw terminal takes input in every fault
// scenario. The sentence those two share is "the host is unwell in one half
// while the shell it granted works", so the fault belongs to the host, and the
// product meets it through the path it actually uses:
//
//   - disk-full answers every SFTP write as the kernel answers ENOSPC. The
//     helper install writes its bundle there, so the background install fails;
//     the shell channel is another channel on the same connection and is
//     untouched.
//   - noexec refuses to execute a program under the account's `.nocx` directory,
//     which is where the installed helper lives. That is what a `noexec` mount
//     does: the file is there, readable and complete, and execve answers EACCES.
//
// WHAT IS DELIBERATELY NOT FAULTED. The fixture keeps serving ordinary sessions,
// ordinary SFTP for anything else, and the script integration (its launcher runs
// as `bash --rcfile …`, not as a program inside `.nocx`). A fixture that broke
// every channel would stage "no shell at all", which is a different criterion,
// and a spec asserting Q7 over it would be asserting nothing.

import (
	"encoding/binary"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	gossh "golang.org/x/crypto/ssh"
)

// installFault is one way the account's own install cannot happen while its
// shell still can.
type installFault string

const (
	// installFaultNone stages nothing, which is every run that does not ask.
	installFaultNone installFault = ""
	// installFaultDiskFull answers every SFTP write as a full disk.
	installFaultDiskFull installFault = "disk-full"
	// installFaultNoExec refuses to execute the installed helper binary.
	installFaultNoExec installFault = "noexec"
)

// parseInstallFault reads the switch, and refuses a spelling it does not know:
// a typo must fail the run rather than stage no fault at all and leave a spec
// asserting about a host nobody has.
func parseInstallFault(v string) (installFault, error) {
	switch f := installFault(v); f {
	case installFaultNone, installFaultDiskFull, installFaultNoExec:
		return f, nil
	default:
		return "", fmt.Errorf("unknown -install-fault %q: want %q or %q", v, installFaultDiskFull, installFaultNoExec)
	}
}

// SFTP version 3 has no status code of its own for a full disk, and OpenSSH's
// sftp-server answers ENOSPC as SSH_FX_FAILURE with the errno's own sentence —
// which is what these constants mirror, and why the code below builds the
// status packet itself instead of leaving it to the server library (whose
// predefined codes stop at OP_UNSUPPORTED).
const (
	sftpFxpWrite  = 6   // SSH_FXP_WRITE, the client's only way to put bytes on the host
	sftpFxpStatus = 101 // SSH_FXP_STATUS
	sftpFxFailure = 4   // SSH_FX_FAILURE
	// sftpMaxPacket bounds one framed packet. pkg/sftp's own client never sends
	// more than 256 KiB, and a length beyond this is a broken peer rather than a
	// large write.
	sftpMaxPacket = 1 << 20
)

// diskFullSFTP sits between the SFTP server and the channel and answers every
// WRITE the client sends as a full disk, passing everything else through
// unchanged — the server still serves logins, stats, renames and reads, which is
// what "the disk is full, not the host" means.
//
// THE REPLY IS THE FIXTURE'S, so the server library never sees the request: a
// packet the wrapper consumes is a write that never reached a file, and the
// client gets the status a real sftp-server sends when the kernel said ENOSPC.
type diskFullSFTP struct {
	io.ReadWriteCloser

	// writeMu serializes every byte this wrapper puts on the channel. It is not
	// tidiness: x/crypto's ssh channel keeps a per-channel output buffer that
	// two concurrent Write calls race on (its own comment on WriteExtended), and
	// the injected status is written from the goroutine that is reading while
	// the server writes its own answers.
	writeMu sync.Mutex
	// pending is a packet the server has not read yet: a whole frame, because a
	// request is judged only once its id is in hand.
	pending []byte
	// refused counts the writes this host refused, for the fixture's own test.
	refused atomic.Int64
}

func newDiskFullSFTP(rwc io.ReadWriteCloser) *diskFullSFTP {
	return &diskFullSFTP{ReadWriteCloser: rwc}
}

// Refused is how many writes this host answered as a full disk.
func (f *diskFullSFTP) Refused() int64 { return f.refused.Load() }

func (f *diskFullSFTP) Read(p []byte) (int, error) {
	for len(f.pending) == 0 {
		var header [4]byte
		if _, err := io.ReadFull(f.ReadWriteCloser, header[:]); err != nil {
			return 0, err
		}
		length := binary.BigEndian.Uint32(header[:])
		if length < 5 || length > sftpMaxPacket {
			return 0, fmt.Errorf("sftp packet of %d bytes is not a request this fixture serves", length)
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(f.ReadWriteCloser, body); err != nil {
			return 0, err
		}
		if body[0] == sftpFxpWrite {
			f.refuse(binary.BigEndian.Uint32(body[1:5]))
			continue
		}
		f.pending = append(append(f.pending, header[:]...), body...)
	}
	n := copy(p, f.pending)
	f.pending = f.pending[n:]
	return n, nil
}

func (f *diskFullSFTP) Write(p []byte) (int, error) {
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	return f.ReadWriteCloser.Write(p)
}

// refuse answers one write with the status a full disk produces.
func (f *diskFullSFTP) refuse(id uint32) {
	const message = "no space left on device"
	frame := make([]byte, 0, 4+1+4+4+4+len(message)+4)
	frame = binary.BigEndian.AppendUint32(frame, uint32(1+4+4+4+len(message)+4))
	frame = append(frame, sftpFxpStatus)
	frame = binary.BigEndian.AppendUint32(frame, id)
	frame = binary.BigEndian.AppendUint32(frame, sftpFxFailure)
	frame = binary.BigEndian.AppendUint32(frame, uint32(len(message)))
	frame = append(frame, message...)
	frame = binary.BigEndian.AppendUint32(frame, 0) // language tag, empty
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	// Through the embedded writer, not through Write above: the lock is this
	// wrapper's, and taking it twice is a deadlock rather than a race.
	_, _ = f.ReadWriteCloser.Write(frame)
	f.refused.Add(1)
}

// refusedProgram answers the program this host will not execute, and whether
// there is one at all.
//
// The rule is the mount's, not a substring match on the command: an absolute
// program path under the account's `.nocx` directory is a file the mount does
// not allow execve on. Everything the fixture starts for a person — the plain
// `exec bash -i` and the script integration's `bash --rcfile …` — is `bash`
// itself, which a noexec home does not stop; the installed helper binary is the
// only thing there that a session runs.
func (f installFault) refusedProgram(command string) (string, bool) {
	if f != installFaultNoExec {
		return "", false
	}
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return "", false
	}
	program := fields[0]
	if !filepath.IsAbs(program) {
		return "", false
	}
	root := filepath.Join(accountHome(), ".nocx") + string(filepath.Separator)
	if !strings.HasPrefix(program, root) {
		return "", false
	}
	return program, true
}

// refuseExec answers a session's command as the kernel would on a noexec mount:
// the shell that tried to start it reports EACCES and exits 126, and the session
// is otherwise served normally — which is the state Q7 is stated in, because the
// plain shell on that host is a different channel.
func refuseExec(ch gossh.Channel, st *sessionState, program string) {
	// The far side's own account of the refusal, so a spec asserts the fault
	// happened rather than inferring it from a shell that quietly worked.
	printLine("INSTALLFAULTEXEC=" + program)
	if st.sawPtyReq() {
		// On a pty the shell's complaint reaches the terminal like any other
		// line, and the tty would have ended it with CRLF.
		_, _ = ch.Write([]byte("bash: " + program + ": Permission denied\r\n"))
	} else {
		// The helper's own lane is a pipe channel, and bash writes this to
		// stderr; stdout stays the binary protocol's own stream.
		_, _ = ch.Stderr().Write([]byte("bash: " + program + ": Permission denied\n"))
	}
	_, _ = ch.SendRequest("exit-status", false, gossh.Marshal(struct{ Status uint32 }{Status: 126}))
	_ = ch.Close()
}
