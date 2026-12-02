package app

// The verdict half of restart reconciliation (nocx-k6p18.5), tested where the
// verdict is DECIDED. The store's half — what each verdict does to the rows —
// is internal/content/reconcile_test.go.
//
// The assertion that matters here is a negative and it is asserted PER FAILURE
// MODE rather than once: a refused connection, a timeout, a sealed vault and an
// unreachable host each leave the session unreconciled, and none of them
// produces `absent`. `absent` deletes a recording and closes a block, so a
// single wrong classification here is destroyed work; `unknown` costs a week of
// disk that the age bound then reclaims.

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/log/logtest"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/vault"
)

func quietLogger(t testing.TB) *slog.Logger {
	return logtest.Slog(t)
}

// recordingReconciler is the store's seam as a double: it remembers the
// judgements it was handed, so a test can assert on the VERDICT rather than on
// its consequences.
type recordingReconciler struct {
	pending   []content.PendingSession
	applied   []content.SessionJudgement
	sweptWith []time.Duration
	dropped   []string
	applyErr  error
	dropErr   error
}

func (r *recordingReconciler) Pending(context.Context) ([]content.PendingSession, error) {
	return r.pending, nil
}

func (r *recordingReconciler) Apply(_ context.Context, j content.SessionJudgement) error {
	r.applied = append(r.applied, j)
	return r.applyErr
}

func (r *recordingReconciler) SweepStale(_ context.Context, age time.Duration) (int, error) {
	r.sweptWith = append(r.sweptWith, age)
	return 0, nil
}

// DropSpawnClaim is the store's claim half as a double: it records what was
// settled, so a test asserts on the removal rather than on the row a double
// does not have.
func (r *recordingReconciler) DropSpawnClaim(_ context.Context, id string) error {
	r.dropped = append(r.dropped, id)
	return r.dropErr
}

// stubInventory owns one id space and answers with whatever it was given.
type stubInventory struct {
	owns map[string]bool
	live map[string]struct{}
	err  error
}

func (s stubInventory) Owns(id string) bool { return s.owns[id] }
func (s stubInventory) LiveSessions(context.Context) (map[string]struct{}, error) {
	return s.live, s.err
}

// timeoutErr is a net.Error that times out, which is how a dial reports one.
type timeoutErr struct{}

func (timeoutErr) Error() string { return "i/o timeout" }
func (timeoutErr) Timeout() bool { return true }
func (timeoutErr) Temporary() bool {
	return true
}

var _ net.Error = timeoutErr{}

const aSession = "session-carried-over"

func onePending() []content.PendingSession {
	return []content.PendingSession{{SessionID: aSession, Since: time.Now().Add(-time.Hour)}}
}

// THE assertion, per failure mode. Every one of these is a real way for the
// ask to fail, and not one of them is an answer.
func TestNoFailureModeEverProducesAbsent(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		cause content.UnreconciledCause
	}{
		{"a refused connection", syscall.ECONNREFUSED, content.CauseConnectionRefused},
		{"a refused connection reported as prose", errors.New(
			"dial unix /run/nocx/helper.sock: connect: connection refused"), content.CauseConnectionRefused},
		{"a timeout", timeoutErr{}, content.CauseTimedOut},
		{"a deadline that passed", context.DeadlineExceeded, content.CauseTimedOut},
		{"a sealed vault", vault.ErrVaultSealed, content.CauseVaultSealed},
		{"a vault nobody is there to unlock", vault.ErrNoUnlockClient, content.CauseVaultSealed},
		// The SAME cause, reconstructed from a REMOTE session's own reverse
		// ask (nocx-xn63t.6.10, round 2): a lane's credential fetch crosses
		// this machine's local helper daemon and back, and nothing on that
		// round trip is a Go error by the time it reaches causeFor — only
		// its message, verbatim from session_readopt.go's own wrap
		// ("connect the helper holding this session: %w") around what the
		// lane's client reconstructed from the reverse handler's refusal.
		// errors.Is never matches this; the string-match branch must.
		{"the same, with no Go sentinel left to match (a remote lane's own reverse ask)", errors.New(
			"helper lane for 127.0.0.1: ssh: open a channel to 127.0.0.1: " +
				"helper: internal: no client connected to show unlock prompt"), content.CauseVaultSealed},
		{"an unreachable host", errors.New("ssh: no route to host"), content.CauseHostUnreachable},
		{"something this build cannot classify", errors.New("¯\\_(ツ)_/¯"), content.CauseHostUnreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordingReconciler{pending: onePending()}
			inv := stubInventory{owns: map[string]bool{aSession: true}, err: tc.err}
			reconcileSessions(context.Background(), rec, []sessionInventory{inv}, nil, time.Hour, quietLogger(t))

			if len(rec.applied) != 1 {
				t.Fatalf("judgements = %+v, want exactly one", rec.applied)
			}
			got := rec.applied[0]
			if got.Verdict == content.VerdictAbsent {
				t.Fatalf("%s produced ABSENT — a failure is not an answer, and absent deletes "+
					"the recording and closes the block", tc.name)
			}
			if got.Verdict != content.VerdictUnknown {
				t.Fatalf("verdict = %q, want unknown", got.Verdict)
			}
			if got.Cause != tc.cause {
				t.Fatalf("cause = %q, want %q — the product says WHY nobody could be asked",
					got.Cause, tc.cause)
			}
			if got.Detail == "" {
				t.Fatal("no detail was carried — a bug report needs the error's own words")
			}
		})
	}
}

// And the paired positive, without which the negative above is satisfiable by
// a function that always answers unknown: an inventory that owns the id and
// ANSWERS produces live for what it reports and absent for what it does not.
func TestAnInventoryThatAnswersProducesBothVerdicts(t *testing.T) {
	const gone = "session-the-host-does-not-hold"
	rec := &recordingReconciler{pending: []content.PendingSession{
		{SessionID: aSession}, {SessionID: gone},
	}}
	inv := stubInventory{
		owns: map[string]bool{aSession: true, gone: true},
		live: map[string]struct{}{aSession: {}},
	}
	reconcileSessions(context.Background(), rec, []sessionInventory{inv}, nil, time.Hour, quietLogger(t))

	if len(rec.applied) != 2 {
		t.Fatalf("judgements = %+v, want one per session", rec.applied)
	}
	byID := map[string]content.SessionVerdict{}
	for _, j := range rec.applied {
		byID[j.SessionID] = j.Verdict
	}
	if byID[aSession] != content.VerdictLive {
		t.Fatalf("a session the host reports = %q, want live", byID[aSession])
	}
	if byID[gone] != content.VerdictAbsent {
		t.Fatalf("a session the host was asked about and does not hold = %q, want absent", byID[gone])
	}
}

// An inventory may only judge the id space it owns. Without this rule a helper
// asked about a session it never spawned answers "I do not hold that" — which
// is TRUE — and the answer deletes somebody else's live work.
func TestAnInventoryNeverJudgesAnIdSpaceItDoesNotOwn(t *testing.T) {
	rec := &recordingReconciler{pending: onePending()}
	inv := stubInventory{owns: map[string]bool{}, live: map[string]struct{}{}}
	reconcileSessions(context.Background(), rec, []sessionInventory{inv}, nil, time.Hour, quietLogger(t))

	if len(rec.applied) != 1 {
		t.Fatalf("judgements = %+v, want exactly one", rec.applied)
	}
	if got := rec.applied[0]; got.Verdict != content.VerdictUnknown || got.Cause != content.CauseNoInventory {
		t.Fatalf("a session no inventory owns = %q/%q, want unknown/noInventory — an inventory that "+
			"does not own the id was asked anyway", got.Verdict, got.Cause)
	}
}

type countingGenerationInventory struct {
	generation string
	live       map[string]struct{}
	calls      int
}

func (i *countingGenerationInventory) Generation() string { return i.generation }
func (i *countingGenerationInventory) Owns(string) bool   { return true }
func (i *countingGenerationInventory) LiveSessions(context.Context) (map[string]struct{}, error) {
	i.calls++
	return i.live, nil
}

type targetGenerationInventory struct {
	generation string
	host       string
	account    string
	live       map[string]struct{}
	calls      int
}

func (i *targetGenerationInventory) Generation() string { return i.generation }
func (i *targetGenerationInventory) Host() string       { return i.host }
func (i *targetGenerationInventory) Account() string    { return i.account }
func (i *targetGenerationInventory) Owns(string) bool   { return true }
func (i *targetGenerationInventory) LiveSessions(context.Context) (map[string]struct{}, error) {
	i.calls++
	return i.live, nil
}

func TestTargetMatchPreventsAskingTheWrongSameGenerationHost(t *testing.T) {
	const other = "session-on-host-b"
	rec := &recordingReconciler{pending: []content.PendingSession{
		{SessionID: other, Host: "host-b", Account: "deploy", Generation: "generation-a"},
	}}
	hostA := &targetGenerationInventory{
		generation: "generation-a", host: "host-a", account: "deploy",
		live: map[string]struct{}{other: {}},
	}
	hostB := &targetGenerationInventory{
		generation: "generation-a", host: "host-b", account: "deploy",
		live: map[string]struct{}{},
	}
	wrongAccount := &targetGenerationInventory{
		generation: "generation-a", host: "host-b", account: "root",
		live: map[string]struct{}{other: {}},
	}

	reconcileSessions(context.Background(), rec, []sessionInventory{hostA, wrongAccount, hostB}, nil, time.Hour, quietLogger(t))

	if hostA.calls != 0 || wrongAccount.calls != 0 || hostB.calls != 1 {
		t.Fatalf("inventory calls = %d/%d/%d, want host-a 0, host-b/root 0 and host-b/deploy 1",
			hostA.calls, wrongAccount.calls, hostB.calls)
	}
	if len(rec.applied) != 1 || rec.applied[0].Verdict != content.VerdictAbsent {
		t.Fatalf("judgement = %+v, want absent from host-b/deploy's answered empty inventory", rec.applied)
	}
}

func TestGenerationMatchPreventsAskingTheWrongInventory(t *testing.T) {
	const other = "session-other-generation"
	rec := &recordingReconciler{pending: []content.PendingSession{
		{SessionID: aSession, Generation: "generation-a"},
		{SessionID: other, Generation: "generation-b"},
	}}
	first := &countingGenerationInventory{generation: "generation-a", live: map[string]struct{}{aSession: {}}}
	second := &countingGenerationInventory{generation: "generation-b", live: map[string]struct{}{other: {}}}
	unrelated := &countingGenerationInventory{generation: "generation-c", live: map[string]struct{}{}}

	reconcileSessions(context.Background(), rec, []sessionInventory{first, second, unrelated}, nil, time.Hour, quietLogger(t))

	if first.calls != 1 || second.calls != 1 || unrelated.calls != 0 {
		t.Fatalf("inventory calls = %d/%d/%d, want one call to each matching generation and none to generation-c", first.calls, second.calls, unrelated.calls)
	}
	if len(rec.applied) != 2 || rec.applied[0].Verdict != content.VerdictLive || rec.applied[1].Verdict != content.VerdictLive {
		t.Fatalf("judgements = %+v, want both matching sessions live", rec.applied)
	}
}

func TestAmbiguousInventoryOwnershipLeavesSessionUnknown(t *testing.T) {
	const generation = "generation-a"
	rec := &recordingReconciler{pending: []content.PendingSession{
		{SessionID: aSession, Generation: generation},
	}}
	first := &countingGenerationInventory{
		generation: generation, live: map[string]struct{}{aSession: {}},
	}
	second := &countingGenerationInventory{
		generation: generation, live: map[string]struct{}{aSession: {}},
	}

	reconcileSessions(context.Background(), rec, []sessionInventory{first, second}, nil, time.Hour, quietLogger(t))

	if len(rec.applied) != 1 {
		t.Fatalf("judgements = %+v, want exactly one", rec.applied)
	}
	got := rec.applied[0]
	if got.Verdict != content.VerdictUnknown || got.Cause != content.CauseAmbiguousInventory {
		t.Fatalf("judgement = %q/%q, want unknown/ambiguousInventory", got.Verdict, got.Cause)
	}
	if first.calls != 0 || second.calls != 0 {
		t.Fatalf("ambiguous inventories were queried %d/%d times, want zero", first.calls, second.calls)
	}
}

func TestExactlyOneInventoryMatchStillProducesLiveAndAbsent(t *testing.T) {
	const generation = "generation-a"
	const gone = "session-not-reported"
	rec := &recordingReconciler{pending: []content.PendingSession{
		{SessionID: aSession, Generation: generation},
		{SessionID: gone, Generation: generation},
	}}
	matching := &countingGenerationInventory{
		generation: generation, live: map[string]struct{}{aSession: {}},
	}
	nonmatching := &countingGenerationInventory{
		generation: "generation-b", live: map[string]struct{}{gone: {}},
	}

	reconcileSessions(context.Background(), rec, []sessionInventory{matching, nonmatching}, nil, time.Hour, quietLogger(t))

	if len(rec.applied) != 2 {
		t.Fatalf("judgements = %+v, want one per session", rec.applied)
	}
	byID := map[string]content.SessionJudgement{}
	for _, judgement := range rec.applied {
		byID[judgement.SessionID] = judgement
	}
	if byID[aSession].Verdict != content.VerdictLive || byID[gone].Verdict != content.VerdictAbsent {
		t.Fatalf("judgements = %+v, want live and absent from the one matching inventory", byID)
	}
	if matching.calls != 1 || nonmatching.calls != 0 {
		t.Fatalf("inventory calls = %d/%d, want one matching call and no nonmatching call",
			matching.calls, nonmatching.calls)
	}
}

// The same with no inventories at all, which is what the composition root
// passes today, and the age bound still runs — because removing the startup
// delete without replacing the bound is what must never ship.
func TestWithNothingToAskEverySessionIsUnknownAndTheAgeBoundStillRuns(t *testing.T) {
	rec := &recordingReconciler{pending: onePending()}
	reconcileSessions(context.Background(), rec, nil, nil, 42*time.Hour, quietLogger(t))

	if len(rec.applied) != 1 || rec.applied[0].Verdict != content.VerdictUnknown {
		t.Fatalf("judgements = %+v, want one unknown", rec.applied)
	}
	if len(rec.sweptWith) != 1 || rec.sweptWith[0] != 42*time.Hour {
		t.Fatalf("the age bound ran %v, want once at the configured age", rec.sweptWith)
	}
}

// A verdict that cannot be written is not a startup failure and does not
// consume the session: the pass logs it, goes on, and the next pass repeats it.
func TestAVerdictThatCannotBeWrittenLeavesThePassRunning(t *testing.T) {
	rec := &recordingReconciler{pending: onePending(), applyErr: errors.New("disk is on fire")}
	reconcileSessions(context.Background(), rec, nil, nil, time.Hour, quietLogger(t))
	if len(rec.sweptWith) != 1 {
		t.Fatalf("the age bound did not run after a failed verdict: %v", rec.sweptWith)
	}
}

// retryReconciler filters by a FIXED id set, decided once, never by
// re-reading a session's CURRENT cause (nocx-xn63t.6.10, round 2). A session
// this run's retry is polling keeps being offered even after ONE of its own
// attempts times out and gets reclassified to something other than
// vaultSealed — causeFor's own last-resort string match cannot always tell a
// retry attempt's timeout waiting on the vault from a genuinely unreachable
// host, and re-filtering by cause on every poll would drop the session the
// first time that happened. Measured directly against the real container:
// exactly this, one retry attempt short of working.
func TestRetryReconciler_KeepsAnIDRegardlessOfALaterCause(t *testing.T) {
	rec := &recordingReconciler{pending: []content.PendingSession{
		// As if an earlier poll already reclassified "a"'s own row away from
		// vaultSealed — retryReconciler must not read that and drop it.
		{SessionID: "a", Cause: content.CauseHostUnreachable},
		{SessionID: "c", Cause: content.CauseVaultSealed}, // not in the id set: must not appear
	}}
	retry := retryReconciler{rec, map[string]struct{}{"a": {}}}

	got, err := retry.Pending(context.Background())
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(got) != 1 || got[0].SessionID != "a" {
		t.Fatalf("Pending = %+v, want exactly session %q regardless of its current cause", got, "a")
	}
}

// vaultSealedSessionIDs is the ONE read that decides the retry's fixed set —
// exactly the sessions CauseVaultSealed, nothing an unreachable host or a
// timeout left pending.
func TestVaultSealedSessionIDs_OnlyTheVaultSealedCause(t *testing.T) {
	rec := &recordingReconciler{pending: []content.PendingSession{
		{SessionID: "a", Cause: content.CauseVaultSealed},
		{SessionID: "b", Cause: content.CauseHostUnreachable},
	}}
	ids := vaultSealedSessionIDs(context.Background(), rec, quietLogger(t))
	if _, ok := ids["a"]; !ok || len(ids) != 1 {
		t.Fatalf("ids = %v, want exactly {a}", ids)
	}
}
