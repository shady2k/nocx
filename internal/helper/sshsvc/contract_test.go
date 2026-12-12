//go:build nocx_local_ssh

package sshsvc_test

// The third contract check, applied to the ssh service: the payloads OFF THE
// WIRE, not the structs a test built.
//
// The difference is the whole point of the check (contracts/helper/README.md):
// a test that marshals its own value proves the struct is well-formed, while
// this takes the bytes each side actually sent — through the real framing, the
// real writer mutexes, the real response envelopes — and validates THOSE. Both
// directions are checked, because this service speaks both: `probe` is a
// request the coordinator sends and a result the helper answers, and the four
// reverse ops are the same two frames the other way round.
//
// The schema loader mirrors internal/helper/client's (the package that owns the
// other half of this ABI's validation). It is duplicated rather than shared for
// the reason this package's ssh fixture is: those symbols live in another
// package's `_test.go` file, and Go does not export those.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	gossh "golang.org/x/crypto/ssh"

	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/ssh"
)

const helperContractDir = "../../../contracts/helper"

func loadHelperSchema(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	entries, err := os.ReadDir(helperContractDir)
	if err != nil {
		t.Fatalf("read contracts/helper: %v", err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".schema.json") {
			continue
		}
		f, openErr := os.Open(filepath.Join(helperContractDir, e.Name())) //nolint:gosec // test-only path under contracts/
		if openErr != nil {
			t.Fatalf("open %s: %v", e.Name(), openErr)
		}
		doc, parseErr := jsonschema.UnmarshalJSON(f)
		_ = f.Close()
		if parseErr != nil {
			t.Fatalf("parse %s: %v", e.Name(), parseErr)
		}
		if addErr := c.AddResource("https://nocx.local/contracts/helper/"+e.Name(), doc); addErr != nil {
			t.Fatalf("add %s: %v", e.Name(), addErr)
		}
	}
	s, err := c.Compile("https://nocx.local/contracts/helper/" + name)
	if err != nil {
		t.Fatalf("compile %s: %v", name, err)
	}
	return s
}

func validateHelperJSON(s *jsonschema.Schema, raw []byte) error {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	return s.Validate(doc)
}

// framesOf collects the payloads of one frame type from a recorded direction.
//
// The recording starts mid-handshake — its first bytes are the sentinel LINE,
// which is not a frame — and the decoder's own resync is what gets past it,
// exactly as the shipping client's pump does. That is not a convenience
// borrowed from the decoder: it is the same behaviour a real peer depends on.
func framesOf(t *testing.T, raw []byte, want proto.FrameType) [][]byte {
	t.Helper()
	var out [][]byte
	dec := proto.NewDecoder(func(ty proto.FrameType, _, _ uint32, payload []byte) {
		if ty == want {
			out = append(out, append([]byte(nil), payload...))
		}
	}, func(int) {})
	if err := dec.Feed(raw); err != nil {
		t.Fatalf("decode recorded frames: %v", err)
	}
	return out
}

// TestTheSSHServiceOpsConformToTheirContractsOverTheWire drives one password
// probe, one key probe and one keyboard-interactive probe — between them every
// op this generation added, forward and reverse — and validates every params and
// every result that crossed, in both directions.
func TestTheSSHServiceOpsConformToTheirContractsOverTheWire(t *testing.T) {
	key := newTestKey(t)
	f := newFixture(t, "pw", key.signer)
	// The fixture offers the keyboard-interactive rung too, so the `prompt`
	// reverse op is exercised on the wire rather than merely declared: an op
	// whose contract is never checked is an op nobody would notice changing.
	f.kbdPassword = "pw"
	coord := &coordinator{
		password: "pw", signer: key.signer,
		verdict: proto.HostKeyUnknown, fingerprint: f.hostKeyFingerprint(),
		expected:      "SHA256:stored",
		promptAnswers: []string{"pw"},
	}
	stand := newStand(t, coord)

	// The password probe first; the key probe follows. BOTH accept on trust,
	// because the scripted coordinator answers `unknown` — first contact — and
	// that is what makes all four reverse ops part of one run: verify, then
	// trust, then the material each auth kind needs.
	password := passwordProbeParams(t, f)
	password.AcceptOnTrust = true
	if _, err := stand.probe(t, password); err != nil {
		t.Fatalf("password probe: %v", err)
	}
	withKey := keyProbeParams(t, f, key.signer)
	withKey.AcceptOnTrust = true
	if _, err := stand.probe(t, withKey); err != nil {
		t.Fatalf("key probe: %v", err)
	}
	// The interactive rung last, and it is the only one that carries no
	// credential at all: its identity is the shape the `prompt` op answers.
	withPrompt := interactiveProbeParams(t, f)
	withPrompt.AcceptOnTrust = true
	if _, err := stand.probe(t, withPrompt); err != nil {
		t.Fatalf("keyboard-interactive probe: %v", err)
	}
	// A SECOND fixture that offers no keyboard-interactive rung at all (no
	// kbdPassword set): a bare `password` challenge, which the interactive
	// rung answers through the DIFFERENT reverse op `password-prompt`
	// (nocx-y6fh7 item 4, round 3) rather than `prompt`.
	f2 := newFixture(t, "pw", key.signer)
	withPassword := interactiveProbeParams(t, f2)
	withPassword.AcceptOnTrust = true
	if _, err := stand.probe(t, withPassword); err != nil {
		t.Fatalf("password-only interactive probe: %v", err)
	}

	// ── what the COORDINATOR sent ──────────────────────────────────────
	probeParams := loadHelperSchema(t, "ssh.probe.params.schema.json")
	probes := 0
	for _, payload := range framesOf(t, stand.toCoord.bytes(), proto.TypeRequest) {
		req := decodeRequest(t, payload)
		if req.Service != proto.ServiceSSH || req.Op != proto.OpProbe {
			t.Fatalf("the coordinator sent %s.%s, want only the probe", req.Service, req.Op)
		}
		if err := validateHelperJSON(probeParams, req.Params); err != nil {
			t.Errorf("probe params off the wire do not satisfy their contract:\n%v\n\npayload was:\n%s", err, req.Params)
		}
		probes++
	}
	if probes != 4 {
		t.Fatalf("recorded %d probe requests, want 4 (password, key, keyboard-interactive, password-only interactive)", probes)
	}

	// ── what the HELPER answered, forward direction ────────────────────
	probeResult := loadHelperSchema(t, "ssh.probe.schema.json")
	results := 0
	for _, payload := range framesOf(t, stand.toHelper.bytes(), proto.TypeResponse) {
		resp := decodeResponse(t, payload)
		if err := validateHelperJSON(probeResult, resp.Result); err != nil {
			t.Errorf("the probe result off the wire does not satisfy its contract:\n%v\n\npayload was:\n%s", err, resp.Result)
		}
		results++
	}
	if results != 4 {
		t.Fatalf("recorded %d probe results, want 4 (password, key, keyboard-interactive, password-only interactive)", results)
	}

	// ── what the HELPER asked, reverse direction ───────────────────────
	// Each request's id is what its answer will carry, so the ops are matched
	// by CORRELATION and not by guessing which result shape a payload looks
	// like.
	reverseParams := map[string]*jsonschema.Schema{
		proto.OpSecret:         loadHelperSchema(t, "ssh.secret.params.schema.json"),
		proto.OpSign:           loadHelperSchema(t, "ssh.sign.params.schema.json"),
		proto.OpVerifyHostKey:  loadHelperSchema(t, "ssh.verify-host-key.params.schema.json"),
		proto.OpTrustHostKey:   loadHelperSchema(t, "ssh.trust-host-key.params.schema.json"),
		proto.OpPrompt:         loadHelperSchema(t, "ssh.prompt.params.schema.json"),
		proto.OpPasswordPrompt: loadHelperSchema(t, "ssh.password-prompt.params.schema.json"),
	}
	reverseResults := map[string]*jsonschema.Schema{
		proto.OpSecret:         loadHelperSchema(t, "ssh.secret.schema.json"),
		proto.OpSign:           loadHelperSchema(t, "ssh.sign.schema.json"),
		proto.OpVerifyHostKey:  loadHelperSchema(t, "ssh.verify-host-key.schema.json"),
		proto.OpTrustHostKey:   loadHelperSchema(t, "ssh.trust-host-key.schema.json"),
		proto.OpPrompt:         loadHelperSchema(t, "ssh.prompt.schema.json"),
		proto.OpPasswordPrompt: loadHelperSchema(t, "ssh.password-prompt.schema.json"),
	}
	opByID := map[uint64]string{}
	asked := map[string]bool{}
	for _, payload := range framesOf(t, stand.toHelper.bytes(), proto.TypeRequest) {
		req := decodeRequest(t, payload)
		schema, ok := reverseParams[req.Op]
		if !ok {
			t.Fatalf("the helper asked %s.%s, which is not one of this service's reverse ops", req.Service, req.Op)
		}
		if err := validateHelperJSON(schema, req.Params); err != nil {
			t.Errorf("%s params off the wire do not satisfy their contract:\n%v\n\npayload was:\n%s", req.Op, err, req.Params)
		}
		opByID[req.ID] = req.Op
		asked[req.Op] = true
	}
	for op := range reverseParams {
		if !asked[op] {
			t.Errorf("no %s request was recorded, so its contract was never checked on the wire", op)
		}
	}

	// ── what the COORDINATOR answered, reverse direction ───────────────
	answered := map[string]bool{}
	for _, payload := range framesOf(t, stand.toCoord.bytes(), proto.TypeResponse) {
		resp := decodeResponse(t, payload)
		op, ok := opByID[resp.ID]
		if !ok {
			t.Fatalf("the coordinator answered reverse request %d, which the helper never sent", resp.ID)
		}
		if resp.Error != nil {
			t.Fatalf("%s was refused: %s", op, resp.Error.Message)
		}
		if err := validateHelperJSON(reverseResults[op], resp.Result); err != nil {
			t.Errorf("%s result off the wire does not satisfy its contract:\n%v\n\npayload was:\n%s", op, err, resp.Result)
		}
		answered[op] = true
	}
	for op := range reverseResults {
		if !answered[op] {
			t.Errorf("no %s result was recorded, so its contract was never checked on the wire", op)
		}
	}
}

func TestSSHSignAttemptOverTheWireConformsToContract(t *testing.T) {
	key := newTestKey(t)
	f := newFixture(t, "", key.signer)
	stand := newStand(t, &coordinator{
		signer: key.signer, verdict: proto.HostKeyTrusted, fingerprint: f.hostKeyFingerprint(),
	})
	d := keyProbeParams(t, f, key.signer).Destination
	d.ConnectionName, d.ProfileID, d.SignAttemptID = "macmini", "profile-1", "pane-open-1"
	d.HostKeyAlgorithms = []string{gossh.KeyAlgoED25519, gossh.KeyAlgoECDSA256}
	lease, err := stand.client.AcquireProbeLease(t.Context(), proto.LeaseParams{Destination: d})
	if err != nil {
		t.Fatalf("acquire the SSH lease: %v", err)
	}
	defer func() { _ = lease.Close() }()

	leaseSchema := loadHelperSchema(t, "ssh.lease.params.schema.json")
	leases := 0
	for _, payload := range framesOf(t, stand.toCoord.bytes(), proto.TypeRequest) {
		req := decodeRequest(t, payload)
		if req.Op != proto.OpLease {
			continue
		}
		if err := validateHelperJSON(leaseSchema, req.Params); err != nil {
			t.Fatalf("ssh.lease: %v", err)
		}
		var params proto.LeaseParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			t.Fatal(err)
		}
		if got := params.Destination.HostKeyAlgorithms; !slices.Equal(got, d.HostKeyAlgorithms) {
			t.Fatalf("ssh.lease algorithms = %v, want %v", got, d.HostKeyAlgorithms)
		}
		leases++
	}
	if leases != 1 {
		t.Fatalf("recorded %d lease requests, want one", leases)
	}

	schema := loadHelperSchema(t, "ssh.sign.params.schema.json")
	want := proto.SignAttempt{
		ID: d.SignAttemptID, Connection: d.ConnectionName, ProfileID: d.ProfileID,
		Host: d.Host, Port: d.Port, User: d.User, Interactive: true,
	}
	signs := 0
	for _, payload := range framesOf(t, stand.toHelper.bytes(), proto.TypeRequest) {
		req := decodeRequest(t, payload)
		if req.Op != proto.OpSign {
			continue
		}
		if err := validateHelperJSON(schema, req.Params); err != nil {
			t.Fatalf("ssh.sign: %v", err)
		}
		var got proto.SignParams
		if err := json.Unmarshal(req.Params, &got); err != nil {
			t.Fatal(err)
		}
		if got.Attempt == nil || *got.Attempt != want {
			t.Fatalf("ssh.sign attempt = %+v, want %+v", got.Attempt, want)
		}
		signs++
	}
	if signs != 1 {
		t.Fatalf("recorded %d sign requests, want one", signs)
	}
}

// TestSignParamsAttemptConformsToContract validates the DTO a future deliverer
// would build for the widened sign request (ADR-zb1e12cx): the attempt is what
// binds the signature to the dial the coordinator has in flight, and a schema
// that accepted an attempt naming no address would let that binding be
// asserted against nothing.
func TestSignParamsAttemptConformsToContract(t *testing.T) {
	schema := loadHelperSchema(t, "ssh.sign.params.schema.json")
	raw, err := json.Marshal(proto.SignParams{
		Credential: proto.SSHCredential{Ref: "file:/home/shady/.ssh/id_rsa"},
		Challenge:  []byte("a challenge"),
		Algorithm:  "ssh-ed25519",
		Attempt: &proto.SignAttempt{
			ID: "pane-open-1", Connection: "macmini", ProfileID: "profile-1",
			Host: "macmini.local", Port: 22, User: "shady", Interactive: true,
		},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if validateErr := validateHelperJSON(schema, raw); validateErr != nil {
		t.Fatalf("the sign params DTO does not satisfy its contract:\n%v", validateErr)
	}

	// An attempt that names no address is not an attempt, and the schema says
	// so rather than leaving the coordinator to guess which dial was meant.
	raw, err = json.Marshal(proto.SignParams{
		Credential: proto.SSHCredential{Ref: "file:/home/shady/.ssh/id_rsa"},
		Challenge:  []byte("a challenge"),
		Algorithm:  "ssh-ed25519",
		Attempt:    &proto.SignAttempt{Host: "", Port: 22, User: "shady", Interactive: true},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if validateErr := validateHelperJSON(schema, raw); validateErr == nil {
		t.Fatal("an attempt with no host was accepted by the contract")
	}
}

// TestProbeOutcomeSpellingsMatchTheSSHVocabulary is the drift guard between the
// wire's closed set and the package that produces it.
//
// The spellings are declared twice on purpose — proto is the wire's leaf and
// may not import internal/ssh, whose x/crypto/ssh and pkg/sftp links would then
// reach the artifact deployed to somebody else's host — so the two are held
// together by a test rather than by luck. A member added to the ssh vocabulary
// without a wire spelling, or spelled differently, fails here.
func TestProbeOutcomeSpellingsMatchTheSSHVocabulary(t *testing.T) {
	fromSSH := []ssh.ProbeOutcome{
		ssh.OutcomeAccepted,
		ssh.OutcomeRejected,
		ssh.OutcomeUnreachable,
		ssh.OutcomeHostKeyUnknown,
		ssh.OutcomeHostKeyChanged,
		ssh.OutcomeNeedsInteractive,
	}
	onWire := map[proto.ProbeOutcome]bool{
		proto.ProbeAccepted:         true,
		proto.ProbeRejected:         true,
		proto.ProbeUnreachable:      true,
		proto.ProbeHostKeyUnknown:   true,
		proto.ProbeHostKeyChanged:   true,
		proto.ProbeNeedsInteractive: true,
	}
	if len(onWire) != len(fromSSH) {
		t.Fatalf("the wire spells %d outcomes and the ssh vocabulary has %d values", len(onWire), len(fromSSH))
	}
	for _, outcome := range fromSSH {
		if !onWire[proto.ProbeOutcome(outcome)] {
			t.Errorf("ssh spells the outcome %q and the wire does not", string(outcome))
		}
	}
}

// TestAVerdictThisHelperDoesNotKnowIsRefusedAsItsOwnFailure is the regression a
// mutation found: an unrecognised verdict used to come back as `rejected`,
// because x/crypto wraps whatever a callback returned as "handshake failed" and
// the dial seam reads that as an authentication failure. A protocol mistake in
// this process reported as "the server refused your credential" would send a
// person to check a host that is not the problem.
func TestAVerdictThisHelperDoesNotKnowIsRefusedAsItsOwnFailure(t *testing.T) {
	f := newFixture(t, "pw", newSigner(t))
	// A verb a generation nobody has written yet could answer with.
	coord := &coordinator{
		password: "pw", verdict: proto.HostKeyVerdict("probably-fine"), fingerprint: f.hostKeyFingerprint(),
	}
	stand := newStand(t, coord)

	result, err := stand.probe(t, passwordProbeParams(t, f))
	if err == nil {
		t.Fatalf("an unrecognised host-key verdict was answered as %q (%s)", result.Outcome, result.Detail)
	}
	if code := refusalCode(err); code != proto.ErrCodeInternal {
		t.Fatalf("refusal code = %q (err %v), want %q", code, err, proto.ErrCodeInternal)
	}
	if passwords, _ := f.authAttempts(); len(passwords) != 0 {
		t.Fatalf("the credential was offered despite the refused verdict: %q", passwords)
	}
}

// TestAProbeToAPortNothingListensOnIsUnreachable is the reachability half of
// the outcome vocabulary, end to end: the classification a coordinator sees
// from the helper is the one its own probe would have produced, and the reverse
// channel is not even consulted, because a connection that never opens has no
// key to ask about.
func TestAProbeToAPortNothingListensOnIsUnreachable(t *testing.T) {
	coord := &coordinator{
		password: "pw", verdict: proto.HostKeyTrusted, fingerprint: "SHA256:whatever",
	}
	stand := newStand(t, coord)

	params := proto.ProbeParams{
		Destination: proto.SSHDestination{
			// Reserved port 1 on loopback: nothing listens there, and the
			// failure is a refused connection rather than a timeout.
			Host: "127.0.0.1", Port: 1, User: "test",
			Identity: proto.SSHIdentity{
				Credential: &proto.SSHCredential{Ref: wantRef},
				Auth:       proto.SSHAuthPassword,
			},
		},
	}
	result, err := stand.probe(t, params)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if result.Outcome != proto.ProbeUnreachable {
		t.Fatalf("outcome = %q (%s), want unreachable", result.Outcome, result.Detail)
	}
	if asked := coord.asked(); len(asked) != 0 {
		t.Fatalf("the coordinator was asked %v by a connection that never opened", asked)
	}
}

func decodeRequest(t *testing.T, payload []byte) proto.Request {
	t.Helper()
	var req proto.Request
	if err := json.Unmarshal(payload, &req); err != nil {
		t.Fatalf("decode request from the wire: %v", err)
	}
	return req
}

func decodeResponse(t *testing.T, payload []byte) proto.Response {
	t.Helper()
	var resp proto.Response
	if err := json.Unmarshal(payload, &resp); err != nil {
		t.Fatalf("decode response from the wire: %v", err)
	}
	return resp
}

// TestTheChannelOpsConformToTheirContractsOverTheWire is the same check for the
// ops nocx-50w7p.3 added, driven the same way: a real open and a real close over
// the real framing, with every params and every result validated as it was
// actually sent rather than as a test built it.
//
// It is a test of its own and not another arm of the probe test because the two
// ops are the other half of this service's forward direction: `probe` is
// answered and forgotten, and `open` leaves a channel behind that `close` is
// what ends — so the flow has to be open, close, in that order, or the result
// under test is the answer to a question nobody asked.
func TestTheChannelOpsConformToTheirContractsOverTheWire(t *testing.T) {
	key := newTestKey(t)
	f := newFixture(t, "pw", key.signer)
	coord := &coordinator{
		password: "pw", signer: key.signer,
		verdict: proto.HostKeyTrusted, fingerprint: f.hostKeyFingerprint(),
	}
	stand := newStand(t, coord)
	t.Cleanup(stand.stop)

	stream, err := stand.openChannel(t, sftpParams(t, f))
	if err != nil {
		t.Fatalf("open an sftp channel: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("close the channel: %v", err)
	}

	params := map[string]*jsonschema.Schema{
		proto.OpOpen:  loadHelperSchema(t, "ssh.open.params.schema.json"),
		proto.OpClose: loadHelperSchema(t, "ssh.close.params.schema.json"),
	}
	results := map[string]*jsonschema.Schema{
		proto.OpOpen:  loadHelperSchema(t, "ssh.open.schema.json"),
		proto.OpClose: loadHelperSchema(t, "ssh.close.schema.json"),
	}

	// ── what the COORDINATOR sent ──────────────────────────────────────
	opByID := map[uint64]string{}
	sent := map[string]bool{}
	for _, payload := range framesOf(t, stand.toCoord.bytes(), proto.TypeRequest) {
		req := decodeRequest(t, payload)
		if req.Service != proto.ServiceSSH {
			t.Fatalf("the coordinator sent %s.%s, want the ssh service", req.Service, req.Op)
		}
		schema, ok := params[req.Op]
		if !ok {
			t.Fatalf("the coordinator sent %s.%s, which is not one of this generation's channel ops", req.Service, req.Op)
		}
		if err := validateHelperJSON(schema, req.Params); err != nil {
			t.Errorf("%s params off the wire do not satisfy their contract:\n%v\n\npayload was:\n%s", req.Op, err, req.Params)
		}
		opByID[req.ID] = req.Op
		sent[req.Op] = true
	}
	for op := range params {
		if !sent[op] {
			t.Errorf("no %s request was recorded, so its contract was never checked on the wire", op)
		}
	}

	// ── what the HELPER answered ───────────────────────────────────────
	answered := map[string]bool{}
	for _, payload := range framesOf(t, stand.toHelper.bytes(), proto.TypeResponse) {
		resp := decodeResponse(t, payload)
		op, ok := opByID[resp.ID]
		if !ok {
			t.Fatalf("the helper answered request %d, which the coordinator never sent", resp.ID)
		}
		if resp.Error != nil {
			t.Fatalf("%s was refused: %s", op, resp.Error.Message)
		}
		if err := validateHelperJSON(results[op], resp.Result); err != nil {
			t.Errorf("%s result off the wire does not satisfy its contract:\n%v\n\npayload was:\n%s", op, err, resp.Result)
		}
		answered[op] = true
	}
	for op := range results {
		if !answered[op] {
			t.Errorf("no %s result was recorded, so its contract was never checked on the wire", op)
		}
	}
}

// TestTheChannelDataPlaneIsOnItsOwnFrameType is the wire-level half of the
// identity decision: the bytes of a proxied channel must NOT arrive as session
// data, because the session service would decode them cleanly and then drop
// them against an inventory that has never heard of that id — a frame that
// decodes into the wrong router being worse than one that does not decode.
func TestTheChannelDataPlaneIsOnItsOwnFrameType(t *testing.T) {
	key := newTestKey(t)
	f := newFixture(t, "pw", key.signer)
	coord := &coordinator{
		password: "pw", signer: key.signer,
		verdict: proto.HostKeyTrusted, fingerprint: f.hostKeyFingerprint(),
	}
	stand := newStand(t, coord)
	t.Cleanup(stand.stop)

	stream, err := stand.openChannel(t, sftpParams(t, f))
	if err != nil {
		t.Fatalf("open an sftp channel: %v", err)
	}
	defer func() { _ = stream.Close() }()

	// A REAL sftp client writes the INIT, so the bytes on the wire are a valid
	// protocol's rather than a string this test invented: a fixture is free to
	// close a channel whose bytes it cannot parse, and a race between that
	// close and the assertion would make this test flaky about something it is
	// not asking.
	cl, err := sftp.NewClientPipe(stream, stream)
	if err != nil {
		t.Fatalf("sftp over the proxied stream: %v", err)
	}
	defer func() { _ = cl.Close() }()

	var sawChannel, sawSession bool
	dec := proto.NewDecoder(func(ty proto.FrameType, _, _ uint32, payload []byte) {
		switch ty {
		case proto.TypeChannelData:
			sawChannel = true
			if _, err := proto.DecodeChannelFrame(payload); err != nil {
				t.Errorf("a channel frame does not decode as one: %v", err)
			}
		case proto.TypeSessionData:
			sawSession = true
		}
	}, func(int) {})
	// toCoord records what THIS side (the coordinator) wrote — the direction a
	// keystroke takes — which is where the write above has to appear.
	if err := dec.Feed(stand.toCoord.bytes()); err != nil {
		t.Fatalf("decode the recorded wire: %v", err)
	}
	if !sawChannel {
		t.Fatal("no TypeChannelData frame was recorded: the channel's bytes went somewhere else")
	}
	if sawSession {
		t.Fatal("the channel's bytes arrived as TypeSessionData, which is the session service's identity and not a channel's")
	}
}
