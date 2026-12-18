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
	"os"
	"path"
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
	// installFaultRefuseRetire refuses to replace an installer-era loader: the
	// writes and renames whose target is `<home>/.nocx/shell-integration.*` are
	// answered as a permission-denied mount, and nothing else is touched. It is
	// the state a legacy host is in when the retirement cannot run while its
	// shell, its launch carrier and the bundle publish all still work.
	installFaultRefuseRetire installFault = "refuse-retire"
)

// parseInstallFault reads the switch, and refuses a spelling it does not know:
// a typo must fail the run rather than stage no fault at all and leave a spec
// asserting about a host nobody has.
func parseInstallFault(v string) (installFault, error) {
	switch f := installFault(v); f {
	case installFaultNone, installFaultDiskFull, installFaultNoExec, installFaultRefuseRetire:
		return f, nil
	default:
		return "", fmt.Errorf("unknown -install-fault %q: want %q, %q or %q",
			v, installFaultDiskFull, installFaultNoExec, installFaultRefuseRetire)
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
	tokens, ok := splitShellTokens(command)
	if !ok || len(tokens) == 0 {
		return "", false
	}
	root := filepath.Join(accountHome(), ".nocx") + string(filepath.Separator)
	if isProgramUnderRoot(tokens[0], root) {
		return tokens[0], true
	}
	return laneSelectorProgramUnder(tokens, root)
}

func isProgramUnderRoot(program, root string) bool {
	return filepath.IsAbs(program) && strings.HasPrefix(program, root)
}

func laneSelectorProgramUnder(tokens []string, root string) (string, bool) {
	if len(tokens) != 21 ||
		tokens[0] != "if" || tokens[1] != "[" || tokens[2] != "!" || tokens[3] != "-L" ||
		tokens[5] != "]" || tokens[6] != "&&" || tokens[7] != "[" ||
		tokens[9] != "-ef" || tokens[11] != "];" || tokens[12] != "then" ||
		tokens[13] != "exec" || tokens[16] != "fi;" || tokens[17] != "exec" {
		return "", false
	}
	bridge, binary := tokens[4], tokens[10]
	if tokens[8] != bridge || tokens[14] != bridge || tokens[18] != binary {
		return "", false
	}
	if !isProgramUnderRoot(bridge, root) || !isProgramUnderRoot(binary, root) {
		return "", false
	}
	bridgeInfo, lerr := os.Lstat(bridge)
	binInfo, serr := os.Stat(binary)
	if lerr == nil && serr == nil && bridgeInfo.Mode()&os.ModeSymlink == 0 && os.SameFile(bridgeInfo, binInfo) {
		return bridge, true
	}
	return binary, true
}

func splitShellTokens(s string) ([]string, bool) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' {
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
			continue
		}
		inToken = true
		if c == '\'' {
			inSingle = true
			continue
		}
		if c == '\\' && i+1 < len(s) {
			i++
			cur.WriteByte(s[i])
			continue
		}
		cur.WriteByte(c)
	}
	if inSingle {
		return nil, false
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, true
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

// The SFTP opcodes and status this filter judges. Only two requests are
// refused; OPEN and the server's HANDLE answer are read for one reason — a
// WRITE names a handle, never a path, so the file behind it is learned from the
// pair that opened it in the first place.
const (
	sftpFxpOpen            = 3   // SSH_FXP_OPEN, where a handle's filename is stated
	sftpFxpRename          = 18  // SSH_FXP_RENAME, how the retirement puts a file in place
	sftpFxpHandle          = 102 // SSH_FXP_HANDLE, the server's answer to OPEN
	sftpFxpExtended        = 200 // SSH_FXP_EXTENDED, the shape posix-rename travels in
	sftpFxPermissionDenied = 3   // SSH_FX_PERMISSION_DENIED, what a mount answers
)

// posixRenameExtension is rename(2)'s replacement semantics as an extension.
//
// THE RETIREMENT USES IT, not SSH_FXP_RENAME: pkg/sftp's server advertises
// posix-rename@openssh.com, internal/ssh's SFTPFS asks HasExtension and calls
// PosixRename for an existing destination (its Rename says why: SSH_FXP_RENAME
// is only portable when the destination is absent). A filter that judged only
// SSH_FXP_RENAME would let the real retirement through and stage nothing.
const posixRenameExtension = "posix-rename@openssh.com"

// retireRefusingSFTP refuses to replace the installer-era loader's targets and
// passes everything else through untouched.
//
// WHY IT IS NOT A MOUNT. A real host can have `.nocx/shell-integration.*` on a
// read-only or immutable path while the rest of the account works; the fixture
// stages that with the two requests the retirement performs — a WRITE to the
// target (a direct write, as an older publish made) and a RENAME onto it (the
// synced temporary file the current retirement renames into place) — and leaves
// the bundle publish, the launch carrier, the helper upload, reads, stats and
// every command alone. A fixture that failed the whole subsystem would stage
// "no host", which is a different criterion.
//
// THE REFUSAL IS THE SERVER'S, so a caller reads it where it reads every other
// refusal: an SFTP status with SSH_FX_PERMISSION_DENIED and the errno's own
// sentence. Each refusal is also announced as INSTALLFAULTREFUSED=<n>, counting
// up, so a spec can assert the retirement was ATTEMPTED and refused rather than
// infer it from a file that did not change.
type retireRefusingSFTP struct {
	io.ReadWriteCloser

	// home is the account home the targets live under, resolved per request so
	// a relative path from the server's working directory resolves the same way.
	home string

	// mu guards the two maps below, which the request goroutine reads while the
	// server's own writer records what it minted. It is separate from writeMu
	// and never taken while that one is held in the other order: the refusal
	// takes writeMu only after the maps are released.
	mu sync.Mutex
	// writeMu serializes every byte this wrapper puts on the channel: the
	// refusal is written from the goroutine reading requests while the server
	// writes its own answers, and x/crypto's channel output buffer is not for
	// two writers.
	writeMu sync.Mutex
	// pending is a request frame the server has not read yet.
	pending []byte
	// respPending is the tail of the server's byte stream that does not yet
	// form a whole response frame.
	respPending []byte
	// openNames maps an OPEN request's id to the filename it named, until the
	// server answers with a handle or a status.
	openNames map[uint32]string
	// handles maps the handle the server minted to that filename.
	handles map[string]string
	// refused counts the requests this host refused.
	refused atomic.Int64
}

func newRetireRefusingSFTP(rwc io.ReadWriteCloser, home string) *retireRefusingSFTP {
	return &retireRefusingSFTP{
		ReadWriteCloser: rwc,
		home:            home,
		openNames:       map[uint32]string{},
		handles:         map[string]string{},
	}
}

// Refused is how many write and rename requests this host answered as a
// permission-denied path.
func (f *retireRefusingSFTP) Refused() int64 { return f.refused.Load() }

// isRetireTarget answers whether p is one of the installer-era loader's files:
// `<home>/.nocx/shell-integration.<shell>`.
func (f *retireRefusingSFTP) isRetireTarget(p string) bool {
	clean := path.Clean(p)
	if !path.IsAbs(clean) {
		clean = path.Join(f.home, clean)
	}
	return path.Dir(clean) == path.Join(f.home, ".nocx") &&
		strings.HasPrefix(path.Base(clean), "shell-integration.")
}

func (f *retireRefusingSFTP) Read(p []byte) (int, error) {
	for len(f.pending) == 0 {
		header, body, err := readSFTPFrame(f.ReadWriteCloser)
		if err != nil {
			return 0, err
		}
		if !f.judge(body) {
			continue
		}
		// THE SERVER READS A FRAME, NOT A BODY: the length prefix is part of
		// the stream, and delivering the body alone made the library read its
		// own payload as a length ("packet too long").
		f.pending = append(append(f.pending[:0], header...), body...)
	}
	n := copy(p, f.pending)
	f.pending = f.pending[n:]
	return n, nil
}

func (f *retireRefusingSFTP) Write(p []byte) (int, error) {
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	// Delivery of a HANDLE lets the client immediately issue WRITE. Record the
	// mapping first so that request cannot outrun its response's observation.
	f.observeResponses(p)
	return f.ReadWriteCloser.Write(p)
}

// judge decides one request: true forwards it, false answers it here.
func (f *retireRefusingSFTP) judge(frame []byte) bool {
	if len(frame) < 1 {
		return true
	}
	switch frame[0] {
	case sftpFxpOpen:
		if id, name, ok := parseOpen(frame); ok {
			f.mu.Lock()
			f.openNames[id] = name
			f.mu.Unlock()
		}
	case sftpFxpWrite:
		if id, handle, ok := parseWriteHandle(frame); ok {
			f.mu.Lock()
			name, known := f.handles[handle]
			f.mu.Unlock()
			if known && f.isRetireTarget(name) {
				f.refuse(id)
				return false
			}
		}
	case sftpFxpRename:
		if id, oldPath, newPath, ok := parseRename(frame); ok {
			if f.isRetireTarget(newPath) || f.isRetireTarget(oldPath) {
				f.refuse(id)
				return false
			}
		}
	case sftpFxpExtended:
		if id, oldPath, newPath, ok := parseExtendedRename(frame); ok {
			if f.isRetireTarget(newPath) || f.isRetireTarget(oldPath) {
				f.refuse(id)
				return false
			}
		}
	}
	return true
}

// observeResponses learns the handles the server minted, and forgets the ids it
// answered with a status instead. Write observes the frame before forwarding it.
func (f *retireRefusingSFTP) observeResponses(p []byte) {
	f.respPending = append(f.respPending, p...)
	for {
		frame, rest, ok := splitSFTPFrame(f.respPending)
		if !ok {
			f.respPending = rest
			return
		}
		f.respPending = rest
		if len(frame) < 5 {
			continue
		}
		id := binary.BigEndian.Uint32(frame[1:5])
		switch frame[0] {
		case sftpFxpHandle:
			if handle, ok := readSFTPString(frame, 5); ok {
				f.mu.Lock()
				if name, tracked := f.openNames[id]; tracked {
					f.handles[handle] = name
					delete(f.openNames, id)
				}
				f.mu.Unlock()
			}
		case sftpFxpStatus:
			f.mu.Lock()
			delete(f.openNames, id)
			f.mu.Unlock()
		}
	}
}

// refuse answers one request with a status a mount produces, and announces the
// count so the far side's own record says the retirement was attempted.
func (f *retireRefusingSFTP) refuse(id uint32) {
	const message = "Permission denied"
	frame := make([]byte, 0, 4+1+4+4+4+len(message)+4)
	frame = binary.BigEndian.AppendUint32(frame, uint32(1+4+4+4+len(message)+4))
	frame = append(frame, sftpFxpStatus)
	frame = binary.BigEndian.AppendUint32(frame, id)
	frame = binary.BigEndian.AppendUint32(frame, sftpFxPermissionDenied)
	frame = binary.BigEndian.AppendUint32(frame, uint32(len(message)))
	frame = append(frame, message...)
	frame = binary.BigEndian.AppendUint32(frame, 0) // language tag, empty
	f.writeMu.Lock()
	_, _ = f.ReadWriteCloser.Write(frame)
	f.writeMu.Unlock()
	n := f.refused.Add(1)
	printLine(fmt.Sprintf("INSTALLFAULTREFUSED=%d", n))
}

// readSFTPFrame reads one length-prefixed packet, answering its four-byte
// length and the body the fault judges.
func readSFTPFrame(r io.Reader) (header, body []byte, err error) {
	var prefix [4]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil {
		return nil, nil, err
	}
	length := binary.BigEndian.Uint32(prefix[:])
	if length < 5 || length > sftpMaxPacket {
		return nil, nil, fmt.Errorf("sftp packet of %d bytes is not a request this fixture serves", length)
	}
	body = make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, nil, err
	}
	return prefix[:], body, nil
}

// splitSFTPFrame takes one whole packet off buf, answering what was consumed
// when a whole one is there.
func splitSFTPFrame(buf []byte) (frame, rest []byte, ok bool) {
	if len(buf) < 4 {
		return nil, buf, false
	}
	length := binary.BigEndian.Uint32(buf[:4])
	if length < 5 || length > sftpMaxPacket || len(buf)-4 < int(length) {
		return nil, buf, false
	}
	return buf[4 : 4+length], buf[4+length:], true
}

// readSFTPString reads a uint32 length and that many bytes at offset in frame.
func readSFTPString(frame []byte, offset int) (string, bool) {
	if len(frame) < offset+4 {
		return "", false
	}
	length := int(binary.BigEndian.Uint32(frame[offset : offset+4]))
	start := offset + 4
	if length < 0 || len(frame) < start+length {
		return "", false
	}
	return string(frame[start : start+length]), true
}

// parseOpen answers an OPEN request's id and filename.
func parseOpen(frame []byte) (uint32, string, bool) {
	if len(frame) < 5 {
		return 0, "", false
	}
	name, ok := readSFTPString(frame, 5)
	if !ok {
		return 0, "", false
	}
	return binary.BigEndian.Uint32(frame[1:5]), name, true
}

// parseWriteHandle answers a WRITE request's id and the handle it names.
func parseWriteHandle(frame []byte) (uint32, string, bool) {
	if len(frame) < 5 {
		return 0, "", false
	}
	handle, ok := readSFTPString(frame, 5)
	if !ok {
		return 0, "", false
	}
	return binary.BigEndian.Uint32(frame[1:5]), handle, true
}

// parseExtendedRename answers a posix-rename extension request's id and both
// paths; any other extension is not this filter's business.
func parseExtendedRename(frame []byte) (uint32, string, string, bool) {
	if len(frame) < 5 {
		return 0, "", "", false
	}
	name, ok := readSFTPString(frame, 5)
	if !ok || name != posixRenameExtension {
		return 0, "", "", false
	}
	oldPath, ok := readSFTPString(frame, 5+4+len(name))
	if !ok {
		return 0, "", "", false
	}
	newPath, ok := readSFTPString(frame, 5+4+len(name)+4+len(oldPath))
	if !ok {
		return 0, "", "", false
	}
	return binary.BigEndian.Uint32(frame[1:5]), oldPath, newPath, true
}

// parseRename answers a RENAME request's id and both paths.
func parseRename(frame []byte) (uint32, string, string, bool) {
	if len(frame) < 5 {
		return 0, "", "", false
	}
	oldPath, ok := readSFTPString(frame, 5)
	if !ok {
		return 0, "", "", false
	}
	next := 5 + 4 + len(oldPath)
	newPath, ok := readSFTPString(frame, next)
	if !ok {
		return 0, "", "", false
	}
	return binary.BigEndian.Uint32(frame[1:5]), oldPath, newPath, true
}
