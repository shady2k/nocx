package ssh

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/shady2k/nocx/internal/log"
	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// RealClientOption configures the RealClient constructor.
type RealClientOption func(*RealClient)

// WithConfigResolver sets the SSH config resolver for the RealClient.
// When set, ~/.ssh/config HostName resolution and config merging use the
// injected resolver instead of running ssh -G internally. Tests use a
// stub resolver; production uses NewSSHConfigResolver.
func WithConfigResolver(resolver ConfigResolver) RealClientOption {
	return func(rc *RealClient) { rc.configResolver = resolver }
}

// RealClient is this package's ssh client, and which half of it a build links
// is decided by a build tag.
//
// WHAT EVERY BUILD CARRIES: the resolution of a destination (ssh -G through
// ~/.ssh/config, the credential binding, the authorization check), the
// host-key DECISION — the known_hosts read a verdict comes from and the one
// write path that accepts a new key — and the two seams a caller with no
// connection of its own asks (CheckHostKey, SignWithStoredKey). None of that
// is a connection, and all of it is the coordinator's job.
//
// WHAT nocx_local_ssh CARRIES: the connection pool AD-4 requires, the dial and
// the interactive shell channel — ssh_real_dial.go, pool.go, ssh_dial.go,
// ssh_channel.go and ssh_pooled.go, every one of them tagged, none of them
// reaching cmd/nocx-server. The owner's invariant (plan 2026-09-13 §1, §3) is
// that every ssh connection is made by the LOCAL helper and the coordinator
// holds no client at all; the two are built from this one repository and one
// binary's bytes are both deployed to somebody else's host and installed here,
// so a build tag is the only thing that can tell them apart. A forgotten flag
// costs a local helper that cannot dial, which is the direction the mistake is
// allowed to point.
//
// `dial` is a POINTER to a type declared once per build (dial_state_local.go,
// dial_state_absent.go) because a struct's fields cannot be selected by a tag
// and this type exists in both builds. The coordinator's declaration is an
// empty struct whose constructor answers nil: nothing to hold a connection
// in, rather than a connection-shaped hole. Nothing outside the tagged half
// ever reads it.
type RealClient struct {
	log            log.Logger
	knownHostsFile string
	configResolver ConfigResolver

	// dial is the state only a dialing build has. Nil — and its type empty —
	// wherever nocx_local_ssh is absent.
	dial *dialState
}

// NewReal creates a RealClient with the given options.
//
// The host-key store is $HOME/.ssh/known_hosts, resolved here and never
// passed in: this process's home is the answer production has, and a path
// option existed only for tests — a test hook living in the product, deleted
// with the rest of the dead code (nocx-oalo1.3.2). A test that wants its own
// store gives the client its own $HOME, as a person does.
func NewReal(logger log.Logger, opts ...RealClientOption) (*RealClient, error) {
	rc := &RealClient{
		log: logger.With("module", "ssh"),
	}
	home, _ := os.UserHomeDir()
	rc.knownHostsFile = filepath.Join(home, ".ssh", "known_hosts")

	for _, o := range opts {
		o(rc)
	}

	// If no resolver was injected, create a default ssh -G resolver pointing
	// at ~/.ssh/config with an empty sshPath (look up "ssh" on PATH).
	if rc.configResolver == nil {
		sshConfigPath := filepath.Join(home, ".ssh", "config")
		rc.configResolver = NewSSHConfigResolver(rc.log, sshConfigPath, "")
	}

	// The dial half, decided by the build tag and not by the caller: the
	// helper's build gets the pool everything dials through, and a build
	// without the tag gets nothing (dial_state_*.go).
	rc.dial = newDialState(logger)
	return rc, nil
}

// hostKeyCallbackFor builds a HostKeyCallback whose lookup identity may differ
// from the dial address. A jump target uses a stable route identity so its key
// can coexist with the key presented by the same hostname on a direct route.
// The error still names the real target address; KnownHostsAddr is the opaque
// value the trust path must write back.
//
// # Three answers, and a store that is not a store
//
// A host with no record is first contact, and that is a question for a person.
// A host whose record disagrees is the mismatch warning. A file knownhosts
// REFUSES is neither: nobody can say what it records, so there is no first
// contact to offer and no match to report, and the callback answers
// *ErrKnownHostsParse instead. Answering unknownHostKeyError there — which this
// did — turned one malformed line into a fresh first-contact prompt for every
// host on the machine.
//
// A MISSING file stays first contact, and deliberately: it is an empty store,
// the ordinary state of a machine that has never connected anywhere, and
// TrustHostKey creates it. Only a store that exists and cannot be understood
// is a refusal.
func (rc *RealClient) hostKeyCallbackFor(knownHostsAddr string) (gossh.HostKeyCallback, error) {
	cb, err := knownhosts.New(rc.knownHostsFile)
	var storeErr *ErrKnownHostsParse
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		storeErr = knownHostsParseError(rc.knownHostsFile, err)
	}
	return func(addr string, remote net.Addr, key gossh.PublicKey) error {
		lookupAddr := knownHostsAddr
		if lookupAddr == "" {
			lookupAddr = addr
		}
		if storeErr != nil {
			// FAIL CLOSED, AND BEFORE AUTHENTICATION: the host-key decision
			// is inside the key exchange, so answering it with an error ends
			// the handshake before the first sign-in attempt is made.
			return storeErr
		}
		if cb == nil {
			return unknownHostKeyError(addr, lookupAddr, key)
		}
		if checkErr := cb(lookupAddr, remote, key); checkErr != nil {
			var keyErr *knownhosts.KeyError
			if !errors.As(checkErr, &keyErr) {
				return checkErr
			}
			if len(keyErr.Want) == 0 {
				return unknownHostKeyError(addr, lookupAddr, key)
			}
			expected := make([]string, 0, len(keyErr.Want))
			for _, k := range keyErr.Want {
				expected = append(expected, gossh.FingerprintSHA256(k.Key))
			}
			return &ErrHostKeyMismatch{
				Addr:           addr,
				KnownHostsAddr: lookupAddr,
				KeyAlgo:        key.Type(),
				Fingerprint:    gossh.FingerprintSHA256(key),
				Expected:       strings.Join(expected, ","),
				Key:            key.Marshal(),
			}
		}
		return nil
	}, nil
}

func unknownHostKeyError(addr, knownHostsAddr string, key gossh.PublicKey) error {
	return &ErrUnknownHostKey{
		Addr:           addr,
		KnownHostsAddr: knownHostsAddr,
		KeyAlgo:        key.Type(),
		Fingerprint:    gossh.FingerprintSHA256(key),
		Key:            key.Marshal(),
	}
}

// knownHostsParseError types a knownhosts.New failure against the store it was
// reading, naming the offending line when the library named one.
//
// The line is TAKEN FROM THE LIBRARY'S OWN REPORT rather than found by a second
// parse here. knownhosts.Read formats it as "knownhosts: <path>:<line>: <detail>"
// for every per-line failure, and the detail is the library's (a base64 error, a
// missing field, a key type that is not the key's); re-deriving "which line is
// wrong" would be the second answer to one question that AD-8 forbids, and it
// would disagree with the library exactly where the format is unusual. A
// failure that is not per-line — the file could not be opened, a directory sits
// in its place — keeps Line zero and is reported as a store that cannot be
// read.
func knownHostsParseError(path string, err error) *ErrKnownHostsParse {
	parseErr := &ErrKnownHostsParse{Path: path, Err: err}
	rest, ok := strings.CutPrefix(fmt.Sprint(err), "knownhosts: "+path+":")
	if !ok {
		return parseErr
	}
	number, _, ok := strings.Cut(rest, ":")
	if !ok {
		return parseErr
	}
	line, convErr := strconv.Atoi(number)
	if convErr != nil || line < 1 {
		return parseErr
	}
	parseErr.Line = line
	return parseErr
}

// knownHostsTargetAddr returns the storage identity for a target's host key.
// Direct routes keep the real OpenSSH-compatible address. Jump routes use a
// hostname-safe SHA-256 digest of the target endpoint and every hop endpoint.
// Authentication material and profile IDs are intentionally absent: changing
// a credential must not invalidate trust in the same network route.
func knownHostsTargetAddr(targetAddr string, cfg *ConnectConfig) string {
	if cfg == nil || (cfg.JumpHost == "" && cfg.JumpConfig == nil) {
		return targetAddr
	}

	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "nocx-known-hosts-route-v1\ntarget=%s\n", knownhosts.Normalize(targetAddr))
	for current := cfg; current != nil && (current.JumpHost != "" || current.JumpConfig != nil); {
		port := current.JumpPort
		if port <= 0 && current.JumpConfig != nil {
			port = current.JumpConfig.Port
		}
		if port <= 0 {
			port = 22
		}
		hopAddr := net.JoinHostPort(current.JumpHost, fmt.Sprintf("%d", port))
		_, _ = fmt.Fprintf(hash, "jump=%s\n", knownhosts.Normalize(hopAddr))
		current = current.JumpConfig
	}

	encoded := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(hash.Sum(nil))
	routeHost := "nocx-v1-" + strings.ToLower(encoded)
	return net.JoinHostPort(routeHost, "22")
}

// KnownHostsFingerprintsFor answers the SHA-256 fingerprints this machine's
// known_hosts holds for a destination, resolved exactly as a dial resolves it:
// the alias through ~/.ssh/config, the port from the config or the profile,
// and — when the route has jumps — the route identity the key is stored under
// (knownHostsTargetAddr). That last part is why this lives here rather than at
// a caller: the storage identity has one owner, and a second derivation would
// agree with this one everywhere anyone looked.
//
// An empty answer is NOT a fault. A host nobody has trusted has no key, which
// is the state "not yet answered" the connection editor shows as auto. A
// missing known_hosts file is the same answer for the same reason. A file that
// does not parse IS a fault and is reported: the dial refuses such a store
// rather than pretending it is empty (TrustHostKey says why), and a caller that
// silently read it as empty would hide a broken store behind an innocent
// "nobody answered".
func (rc *RealClient) KnownHostsFingerprintsFor(ctx context.Context, host string, cfg *ConnectConfig) ([]string, error) {
	resolved, err := rc.resolveConfig(ctx, host, cfg)
	if err != nil {
		return nil, err
	}
	addr := knownHostsTargetAddr(
		net.JoinHostPort(resolved.hostName, strconv.Itoa(resolved.port)), cfg)
	return rc.knownHostsFingerprints(addr)
}

// knownHostsFingerprints answers the fingerprints of every key covering addr.
func (rc *RealClient) knownHostsFingerprints(addr string) ([]string, error) {
	keys, err := rc.knownHostKeys(addr)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(keys))
	for _, entry := range keys {
		out = append(out, gossh.FingerprintSHA256(entry.Key))
	}
	return out, nil
}

// knownHostKeys uses a key that cannot match so knownhosts returns every entry
// it would check for the address, including hashed names and port-specific entries.
func (rc *RealClient) knownHostKeys(addr string) ([]knownhosts.KnownKey, error) {
	cb, err := knownhosts.New(rc.knownHostsFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, knownHostsParseError(rc.knownHostsFile, err)
	}
	checkErr := cb(addr, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}, knownHostsProbe{})
	if checkErr == nil {
		return nil, nil
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(checkErr, &keyErr) {
		return nil, fmt.Errorf("known_hosts lookup for %s: %w", addr, checkErr)
	}
	return keyErr.Want, nil
}

// knownHostKeyAlgorithms prefers trusted raw key formats. Certificates keep
// their precedence because a known_hosts CA entry can authorize a certificate
// of a different type from the CA key itself.
func (rc *RealClient) knownHostKeyAlgorithms(addr string) []string {
	keys, err := rc.knownHostKeys(addr)
	if err != nil || len(keys) == 0 {
		// The handshake's verification callback reports an unreadable trust store.
		return nil
	}
	trusted := make(map[string]bool, len(keys))
	for _, entry := range keys {
		trusted[entry.Key.Type()] = true
	}
	var certificates, preferred, rest []string
	for _, algorithm := range gossh.SupportedAlgorithms().HostKeys {
		if strings.HasSuffix(algorithm, "-cert-v01@openssh.com") {
			certificates = append(certificates, algorithm)
			continue
		}
		keyType := algorithm
		if algorithm == gossh.KeyAlgoRSASHA256 || algorithm == gossh.KeyAlgoRSASHA512 {
			keyType = gossh.KeyAlgoRSA
		}
		if trusted[keyType] {
			preferred = append(preferred, algorithm)
		} else {
			rest = append(rest, algorithm)
		}
	}
	if len(preferred) == 0 {
		return nil
	}
	// This library also offers its legacy algorithms by default. Keep them
	// available at the end so the verifier can report a changed legacy key.
	algorithms := append(certificates, preferred...)
	algorithms = append(algorithms, rest...)
	return append(algorithms, gossh.InsecureAlgorithms().HostKeys...)
}

// TrustHostKey records the offered public key for addr in known_hosts. It is
// the one write path this package owns for the host key store, and the only
// operation that ever touches it.
//
// It REPLACES rather than merely appends, and that distinction is the whole
// security value of the operation. A key that has changed is answered by
// pressing "trust the new key"; appending the new line and leaving the old one
// in place would keep the old key valid too, because knownhosts accepts a
// presented key that matches any line for the host — so the party holding the
// key the user has just rejected would still pass.
//
// # Which lines cover the host is knownhosts' question to answer, not ours
//
// The file format is OpenSSH's: host fields carry `*`/`?` wildcards, may list
// several comma-separated patterns, may negate one with `!`, and may be hashed.
// knownhosts implements all of that, and it is the same package that VERIFIES
// the key on the next connection (hostKeyCallbackFor). This function therefore
// asks it rather than deciding for itself: a second derivation of "does this
// line cover this host" is what nocx-9224 was — the two agreed everywhere
// anybody looked and disagreed on wildcards, so a `*.example.com` line survived
// the write and went on verifying the key the user had just rejected.
//
// The query is a probe with a key that cannot be in any file (knownHostsProbe),
// which makes knownhosts report EVERY covering line instead of stopping at the
// first that matches, with the line numbers to act on.
//
// # What happens to each covering line
//
//   - A line naming only this host (one exact pattern, or one hashed pattern —
//     a hash names exactly one host) is REMOVED.
//   - A wildcard, or a list naming other hosts too, is NARROWED: `!<addr>` is
//     appended to its pattern list, which stops the line covering this host and
//     leaves every sibling it was written for untouched. Deleting it instead
//     would silently revoke trust for hosts the user never asked about.
//   - `@cert-authority` is LEFT ALONE. It authorises host certificates, which is
//     a different trust mechanism from the raw key that was rejected.
//   - `@revoked` cannot appear: knownhosts indexes revocations by key, globally,
//     and never puts them among the host lines. That is load-bearing — deleting
//     one would re-enable a deliberately banned key for every host.
//
// Every algorithm goes, not just the presented one. A changed host identity that
// left the host's old RSA key valid would still admit whoever holds it, which is
// the attack the mismatch warning exists to report; `ssh-keygen -R` removes all
// of a host's entries for the same reason.
//
// # Refusing
//
// A file knownhosts cannot parse is one whose meaning we cannot establish, so
// the write refuses and names the file. Appending to it would report a trust
// that was not achieved — and the read path currently degrades such a file to
// "host unknown" on every connection, so the user is already not being verified.
//
// A missing file is not that case: it is an empty store, created 0600 under
// parents created 0700.
//
// # Atomicity
//
// A rewrite goes to a temp file in the same directory, is VALIDATED there, and
// only then renamed — validating after the rename would leave a bad file in
// place while returning an error. The postcondition is asserted, not assumed:
// exactly one raw-key line covers the host afterwards, it carries the accepted
// key, and the only other survivors are the same `@cert-authority` lines as
// before. An existing file keeps its own mode, which is the user's to choose.
//
// keyBlob is the wire-format marshalled public key (gossh.PublicKey.Marshal),
// as carried by ErrUnknownHostKey.Key / ErrHostKeyMismatch.Key. addr is the
// address exactly as the host key callback saw it, so the written line matches
// the next probe's known_hosts lookup (knownhosts.Line normalizes host:22 →
// host and host:2222 → [host]:2222 for us).
func (rc *RealClient) TrustHostKey(addr string, keyBlob []byte) (fingerprint string, err error) {
	key, parseErr := gossh.ParsePublicKey(keyBlob)
	if parseErr != nil {
		return "", fmt.Errorf("trust host key: invalid public key: %w", parseErr)
	}
	line := knownhosts.Line([]string{addr}, key) + "\n"

	dir := filepath.Dir(rc.knownHostsFile)
	if mkdirErr := os.MkdirAll(dir, 0o700); mkdirErr != nil {
		return "", fmt.Errorf("trust host key: create directory %s: %w", dir, mkdirErr)
	}

	existing, readErr := os.ReadFile(rc.knownHostsFile)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return "", fmt.Errorf("trust host key: read %s: %w", rc.knownHostsFile, readErr)
	}
	if errors.Is(readErr, os.ErrNotExist) || len(existing) == 0 {
		f, openErr := os.OpenFile(rc.knownHostsFile, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if openErr != nil {
			return "", fmt.Errorf("trust host key: open %s: %w", rc.knownHostsFile, openErr)
		}
		defer func() { _ = f.Close() }()
		if _, writeErr := f.WriteString(line); writeErr != nil {
			return "", fmt.Errorf("trust host key: append to %s: %w", rc.knownHostsFile, writeErr)
		}
		return gossh.FingerprintSHA256(key), nil
	}

	covering, coverErr := coveringLines(dir, string(existing), addr)
	if coverErr != nil {
		return "", fmt.Errorf("trust host key: %s: %w", rc.knownHostsFile, coverErr)
	}
	if len(covering) == 0 {
		f, openErr := os.OpenFile(rc.knownHostsFile, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if openErr != nil {
			return "", fmt.Errorf("trust host key: open %s: %w", rc.knownHostsFile, openErr)
		}
		defer func() { _ = f.Close() }()
		if _, writeErr := f.WriteString(line); writeErr != nil {
			return "", fmt.Errorf("trust host key: append to %s: %w", rc.knownHostsFile, writeErr)
		}
		return gossh.FingerprintSHA256(key), nil
	}

	rewritten, authorities := revokeCoveringLines(string(existing), covering, addr)
	if err := rc.replaceKnownHosts(rewritten+line, addr, key, authorities); err != nil {
		return "", err
	}
	return gossh.FingerprintSHA256(key), nil
}

// knownHostsProbe is a public key no known_hosts line can carry. knownhosts
// compares keys by their marshalled bytes and never verifies a signature on
// this path, and a parsed key always marshals to a length-prefixed type name —
// so a one-byte blob matches nothing that parsed. Probing with it makes the
// library enumerate every line covering a host instead of stopping at the first
// whose key matches, which is how this package asks "which lines cover this
// host" without owning a second answer to the question.
type knownHostsProbe struct{}

func (knownHostsProbe) Type() string    { return "nocx-known-hosts-probe" }
func (knownHostsProbe) Marshal() []byte { return []byte{0} }
func (knownHostsProbe) Verify([]byte, *gossh.Signature) error {
	return errors.New("nocx: the known_hosts probe key never verifies anything")
}

// coveringLines returns the 1-based physical line numbers of every entry in
// content that knownhosts would consult when verifying addr, in ascending
// order. The snapshot is written to a temp file beside the store and parsed
// from there, so the numbers describe the bytes this operation is about to
// rewrite rather than whatever the file says by the time we look again.
func coveringLines(dir, content, addr string) ([]int, error) {
	snapshot, createErr := os.CreateTemp(dir, ".known_hosts-probe-*")
	if createErr != nil {
		return nil, fmt.Errorf("create probe snapshot in %s: %w", dir, createErr)
	}
	name := snapshot.Name()
	defer func() { _ = os.Remove(name) }()
	if _, writeErr := snapshot.WriteString(content); writeErr != nil {
		_ = snapshot.Close()
		return nil, fmt.Errorf("write probe snapshot: %w", writeErr)
	}
	if closeErr := snapshot.Close(); closeErr != nil {
		return nil, fmt.Errorf("close probe snapshot: %w", closeErr)
	}
	return coveringLinesInFile(name, addr)
}

// coveringLinesInFile is coveringLines against a file that already exists.
func coveringLinesInFile(path, addr string) ([]int, error) {
	cb, newErr := knownhosts.New(path)
	if newErr != nil {
		// The verifier cannot read this file either. Say so rather than
		// appending to something whose meaning is unknown.
		return nil, fmt.Errorf("known_hosts does not parse: %w", newErr)
	}
	err := cb(addr, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}, knownHostsProbe{})
	if err == nil {
		// Unreachable: the probe key cannot equal a parsed key. Treated as
		// "nothing covers the host" rather than trusted silently.
		return nil, nil
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) {
		return nil, fmt.Errorf("known_hosts lookup: %w", err)
	}
	lines := make([]int, 0, len(keyErr.Want))
	for _, want := range keyErr.Want {
		lines = append(lines, want.Line)
	}
	sort.Ints(lines)
	return lines, nil
}

// revokeCoveringLines rewrites the numbered lines so none of them covers addr,
// and reports the @cert-authority lines it deliberately left in place — the
// only entries allowed to still cover the host afterwards.
//
// Untouched lines are preserved byte for byte, including their line endings and
// whether the file ends in a newline, because this is the user's file.
func revokeCoveringLines(content string, covering []int, addr string) (rewritten string, authorities []string) {
	target := make(map[int]bool, len(covering))
	for _, n := range covering {
		target[n] = true
	}
	negation := "!" + knownhosts.Normalize(addr)

	var b strings.Builder
	for i, physical := range strings.SplitAfter(content, "\n") {
		lineNo := i + 1
		if !target[lineNo] {
			b.WriteString(physical)
			continue
		}
		body := strings.TrimSuffix(physical, "\n")
		if isCertAuthorityLine(body) {
			authorities = append(authorities, strings.TrimSpace(body))
			b.WriteString(physical)
			continue
		}
		narrowed, keep := narrowHostField(body, knownhosts.Normalize(addr), negation)
		if !keep {
			continue
		}
		b.WriteString(narrowed)
		if strings.HasSuffix(physical, "\n") {
			b.WriteString("\n")
		}
	}
	rewritten = b.String()
	if rewritten != "" && !strings.HasSuffix(rewritten, "\n") {
		rewritten += "\n"
	}
	return rewritten, authorities
}

// isCertAuthorityLine reports whether a line declares a host certificate
// authority rather than a raw host key.
func isCertAuthorityLine(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), "@cert-authority")
}

// narrowHostField stops a line covering one host. A line whose pattern list is
// only that host is dropped (keep=false) rather than left as a contradiction;
// anything else keeps its key and gains a negation, so the hosts it was written
// for keep theirs.
func narrowHostField(line, normalized, negation string) (narrowed string, keep bool) {
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	rest := line[len(indent):]
	// Fields are separated by a space OR a tab, the same way knownhosts splits
	// them. Cutting on the space alone would leave a tab-separated line's key
	// inside the host field and write a pattern that matches nothing.
	sep := strings.IndexAny(rest, " \t")
	if sep < 0 {
		// No key on the line; knownhosts would not have parsed it, so this is
		// unreachable. Leave it alone rather than mangle it.
		return line, true
	}
	field, tail := rest[:sep], rest[sep+1:]
	separator := rest[sep : sep+1]
	patterns := strings.Split(field, ",")
	if len(patterns) == 1 && (patterns[0] == normalized || strings.HasPrefix(patterns[0], "|")) {
		return "", false
	}
	return indent + field + "," + negation + separator + tail, true
}

// replaceKnownHosts installs content atomically and only if it means what the
// caller intended. The candidate is written beside the store, VALIDATED there,
// and renamed last: validating after the rename would leave a file we know to
// be wrong in place while returning an error, which is the opposite of what an
// atomic write is for. An interrupt therefore leaves either the old file or the
// new one, never a truncated or a wrong one. The file keeps the mode it had.
//
// The postcondition is the security statement of the whole operation, so it is
// checked rather than believed: after the write, the accepted key verifies for
// addr, exactly one raw-key entry covers addr, and the only other entries that
// cover it are the same @cert-authority lines that covered it before.
func (rc *RealClient) replaceKnownHosts(content, addr string, key gossh.PublicKey, authorities []string) error {
	mode := os.FileMode(0o600)
	if info, statErr := os.Stat(rc.knownHostsFile); statErr == nil {
		mode = info.Mode().Perm()
	}
	dir := filepath.Dir(rc.knownHostsFile)
	tmp, createErr := os.CreateTemp(dir, ".known_hosts-*")
	if createErr != nil {
		return fmt.Errorf("trust host key: create temp in %s: %w", dir, createErr)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, writeErr := tmp.WriteString(content); writeErr != nil {
		_ = tmp.Close()
		return fmt.Errorf("trust host key: write %s: %w", tmpName, writeErr)
	}
	if closeErr := tmp.Close(); closeErr != nil {
		return fmt.Errorf("trust host key: close %s: %w", tmpName, closeErr)
	}
	if chmodErr := os.Chmod(tmpName, mode); chmodErr != nil {
		return fmt.Errorf("trust host key: chmod %s: %w", tmpName, chmodErr)
	}
	if err := validateTrustWrite(tmpName, content, addr, key, authorities); err != nil {
		return fmt.Errorf("trust host key: refusing to install %s: %w", rc.knownHostsFile, err)
	}
	if renameErr := os.Rename(tmpName, rc.knownHostsFile); renameErr != nil {
		return fmt.Errorf("trust host key: rename onto %s: %w", rc.knownHostsFile, renameErr)
	}
	return nil
}

// validateTrustWrite asks knownhosts what the candidate file means for addr and
// refuses anything but the intended outcome.
func validateTrustWrite(path, content, addr string, key gossh.PublicKey, authorities []string) error {
	cb, newErr := knownhosts.New(path)
	if newErr != nil {
		return fmt.Errorf("the rewritten file does not parse: %w", newErr)
	}
	remote := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
	if err := cb(addr, remote, key); err != nil {
		return fmt.Errorf("the accepted key would not verify: %w", err)
	}

	covering, coverErr := coveringLinesInFile(path, addr)
	if coverErr != nil {
		return coverErr
	}
	physical := strings.SplitAfter(content, "\n")
	rawKeyLines := 0
	survivingAuthorities := 0
	for _, lineNo := range covering {
		if lineNo < 1 || lineNo > len(physical) {
			return fmt.Errorf("line %d is outside the rewritten file", lineNo)
		}
		if isCertAuthorityLine(strings.TrimSuffix(physical[lineNo-1], "\n")) {
			survivingAuthorities++
			continue
		}
		rawKeyLines++
	}
	if rawKeyLines != 1 {
		return fmt.Errorf("%d raw host-key entries would still cover %s, want exactly the accepted one", rawKeyLines, addr)
	}
	if survivingAuthorities != len(authorities) {
		return fmt.Errorf("%d certificate-authority entries survived, want %d", survivingAuthorities, len(authorities))
	}
	return nil
}
