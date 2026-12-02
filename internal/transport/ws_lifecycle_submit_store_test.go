package transport

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
	"github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/lifecycle"
	"github.com/shady2k/nocx/internal/lifecyclepub"
	"github.com/shady2k/nocx/internal/log/logtest"
	"github.com/shady2k/nocx/internal/pty"
	"github.com/shady2k/nocx/internal/session"
	"github.com/shady2k/nocx/internal/sessionruntime"
	"github.com/shady2k/nocx/internal/waittest"
)

// storeGate is the barrier: a call enters it and waits there until the test
// releases it. It is armed before the call under test, so every store write
// that path makes is stuck from the start.
type storeGate struct {
	entered chan struct{}
	release chan struct{}
}

func newStoreGate() *storeGate {
	return &storeGate{entered: make(chan struct{}, 16), release: make(chan struct{})}
}

// enter records that a call reached the gate and waits for the release.
func (g *storeGate) enter(ctx context.Context) {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	select {
	case <-g.release:
	case <-ctx.Done():
	}
}

// waitEntered waits for a call to reach the gate, bounded by the test's own
// deadline rather than by a sleep.
func (g *storeGate) waitEntered(t *testing.T, what string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case <-g.entered:
			return
		case <-deadline:
			t.Fatalf("%s never reached the store's gate", what)
		}
	}
}

// open releases every call waiting at the gate.
func (g *storeGate) open() {
	select {
	case <-g.release:
	default:
		close(g.release)
	}
}

// gatedLedgerDB is a real store whose ledger Submit is held at a gate. Every
// other call is the real path, so what the test reads afterwards is the
// state the real store was actually left in.
type gatedLedgerDB struct {
	content.ContentDB
	gate *storeGate
}

func (g *gatedLedgerDB) Ledger() content.LedgerRepository {
	return &gatedLedger{LedgerRepository: g.ContentDB.Ledger(), gate: g.gate}
}

type gatedLedger struct {
	content.LedgerRepository
	gate *storeGate
}

func (l *gatedLedger) Submit(ctx context.Context, in content.SubmitEntry) (content.SubmitResult, error) {
	l.gate.enter(ctx)
	return l.LedgerRepository.Submit(ctx, in)
}

// gatedBlockStore holds the block-rows open at a gate. The open is the
// store's own answer to "may this command's output be kept", and it is a
// WRITE — a submit that asked for it before answering would wait for it.
type gatedBlockStore struct {
	content.LedgerRepository
	gate *storeGate
}

func (s *gatedBlockStore) OpenBlockOutput(ctx context.Context, in content.OpenBlockOutput) (string, error) {
	s.gate.enter(ctx)
	return s.LedgerRepository.OpenBlockOutput(ctx, in)
}

type helperPTYFactory struct{ attached *client.AttachedSession }

func (f helperPTYFactory) NewPTY(context.Context, pty.Config) (pty.Pty, error) {
	return f.attached, nil
}

func attachSubmitTestPTY(t *testing.T) *client.AttachedSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	helper, dialErr := client.Dial(ctx, client.Config{
		Exec: newBoundsHelperConn(t), Command: "/opt/nocx-helper", ExpectHash: "testhash", SentinelTTL: 5 * time.Second,
	})
	if dialErr != nil {
		t.Fatalf("dial the helper: %v", dialErr)
	}
	t.Cleanup(func() { _ = helper.Close() })
	var raw json.RawMessage
	if err := helper.Call(ctx, proto.ServiceSession, proto.OpSpawn, proto.SpawnParams{
		Cwd: "/", Cols: 80, Rows: 24, WindowBytes: 1 << 20, IdempotencyKey: "submit-store-stall",
	}, &raw); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var spawned proto.SpawnResult
	if err := json.Unmarshal(raw, &spawned); err != nil {
		t.Fatalf("decode spawn: %v", err)
	}
	attached, err := helper.Attach(ctx, proto.AttachParams{
		Session: spawned.Entry.Session, Subscriber: "0123456789abcdef0123456789abcdef", RequestWrite: true,
	})
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if !attached.WriteGranted() {
		t.Fatal("the helper did not grant this pane's write lease")
	}
	return attached
}

func TestLifecycleSubmitAttempt_AnswersWhileTheContentStoreIsStuck(t *testing.T) {
	attached := attachSubmitTestPTY(t)
	_, logger := logtest.New(t)
	reg := session.New(logger, helperPTYFactory{attached: attached})
	db := newLedgerStore(t)
	ledgerGate := newStoreGate()
	rowsGate := newStoreGate()
	blocking := &gatedLedgerDB{ContentDB: db, gate: ledgerGate}
	e, _, _, h, sid, _ := newLifecycleLedgerEnvWithStore(t, blocking, func(ws *WSServer) {
		ws.registry = reg
		ws.blockRowsStore = &gatedBlockStore{LedgerRepository: db.Ledger(), gate: rowsGate}
	})
	t.Cleanup(func() {
		ledgerGate.open()
		rowsGate.open()
	})

	// Connect both live planes to the same real helper pane. With no rows
	// source, even a submit that tried to open the block would skip the store.
	sessionID := session.ID(sid)
	e.ws.AttachBlockRows(sessionID)
	rowsArrived := make(chan struct{}, 1)
	attached.OnOutputRows(func(o client.OutputRows) {
		e.ws.BlockRowsArrived(sessionID, o.FromRow, o.LostRows, o.Rows, o.LostCause)
		if len(o.Rows) > 0 {
			select {
			case rowsArrived <- struct{}{}:
			default:
			}
		}
	})
	attached.OnScreenFrame(func(revision uint64, doc []byte) {
		e.ws.PublishScreenFrame(sessionID, revision, doc)
	})

	// The loop scrolls real rows out of the runtime's grid. The marker is not
	// present in the command's own echo; the shell has to execute it.
	const command = `i=0; while [ "$i" -lt 80 ]; do printf 'row %s\n' "$i"; i=$((i+1)); done; printf 'LIVE-%s\n' submit-617`
	const marker = "LIVE-submit-617"
	sendControl(t, e.conn, "lifecycle.submitAttempt", lifecycleSubmitParams(string(h.Domain), command), 43)
	got := decodeSubmitAttemptResult(t, readResponseFor(t, e.conn, 43, 10*time.Second))
	if got.ID == "" {
		t.Fatal("the submit returned an empty attempt id")
	}
	ledgerGate.waitEntered(t, "the submit's ledger row")
	sendData(t, e.conn, sid, command+"\r")
	wantSID, err := session.IDToBytes(sessionID)
	if err != nil {
		t.Fatalf("IDToBytes: %v", err)
	}
	_, err = awaitFrame(e.conn, time.Now().Add(10*time.Second), func(msg []byte) bool {
		frame, decodeErr := DecodeFrame(msg)
		if decodeErr != nil || frame.MsgType != MsgTypeMetadata || frame.SessionID != wantSID {
			return false
		}
		var screen sessionruntime.Frame
		if json.Unmarshal(frame.Payload, &screen) != nil {
			return false
		}
		for _, row := range screen.Rows {
			if strings.Contains(row.Text, marker) {
				return true
			}
		}
		return false
	})
	if err != nil {
		t.Fatalf("command sent after the submit response did not reach the live screen while the store was stuck: %v", err)
	}
	select {
	case <-rowsArrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the real helper did not deliver any rows to the attached stream")
	}

	ledgerGate.open()
	rowsGate.open()
	waittest.WaitFor(t, "the attempt's ledger row", func() bool {
		row, err := db.Ledger().Entry(context.Background(), got.ID)
		return err == nil && row != nil
	})
}

// Only the first attempt's entry reads are blocked. Inject the fault after its
// row reaches the store and the shell has confirmed its prompt again:
// the second submit is a valid Enter even though publishing its predecessor's
// Unknown transition has a store read left to do.
type gatedAttemptReadDB struct {
	content.ContentDB
	attemptID atomic.Pointer[string]
	gate      *storeGate
}

func (db *gatedAttemptReadDB) Ledger() content.LedgerRepository {
	return &gatedAttemptReadLedger{LedgerRepository: db.ContentDB.Ledger(), db: db}
}

type gatedAttemptReadLedger struct {
	content.LedgerRepository
	db *gatedAttemptReadDB
}

func (l *gatedAttemptReadLedger) Entry(ctx context.Context, attemptID string) (*content.LedgerEntry, error) {
	if armed := l.db.attemptID.Load(); armed != nil && attemptID == *armed {
		l.db.gate.enter(ctx)
	}
	return l.LedgerRepository.Entry(ctx, attemptID)
}

func TestLifecycleSubmitAttempt_SupersedeDoesNotWaitForStore(t *testing.T) {
	db := newLedgerStore(t)
	gate := newStoreGate()
	blocked := &gatedAttemptReadDB{ContentDB: db, gate: gate}
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, blocked)
	e.ws.AttachBlockRows(session.ID(sid))
	t.Cleanup(gate.open)

	first := decodeSubmitAttemptResult(t, jsonrpcCallWithID(t, e.conn, "lifecycle.submitAttempt",
		lifecycleSubmitParams(string(h.Domain), "never started"), 43))
	waittest.WaitFor(t, "the unstarted attempt's entry", func() bool {
		row, err := db.Ledger().Entry(context.Background(), first.ID)
		return err == nil && row != nil
	})
	mustLifecycleIngest(t, pub, "T", lifecycleEnv(lane, h, 2, lifecyclePromptEvt()))

	blocked.attemptID.Store(&first.ID)
	sendControl(t, e.conn, "lifecycle.submitAttempt", lifecycleSubmitParams(string(h.Domain), "next command"), 44)
	gate.waitEntered(t, "the superseded attempt's ledger read")
	second := decodeSubmitAttemptResult(t, readResponseFor(t, e.conn, 44, 10*time.Second))
	if second.ID == "" || second.ID == first.ID {
		t.Fatalf("second attempt ID = %q, first = %q", second.ID, first.ID)
	}
	gate.open()
	waittest.WaitFor(t, "the superseding attempt's durable entry", func() bool {
		next, err := db.Ledger().Entry(context.Background(), second.ID)
		return err == nil && next != nil && next.Phase == content.PhaseOpen
	})
	if att, ok := pub.Attempt(lifecycle.AttemptID(first.ID)); !ok || att.State != lifecycle.AttemptUnknown || att.Started {
		t.Fatalf("superseded attempt = %+v, want Unknown without a Start", att)
	}
	row, err := db.Ledger().Entry(context.Background(), first.ID)
	if err != nil || row == nil || row.Phase != content.PhaseClosed || row.Status != content.EntryUnknown {
		t.Fatalf("superseded entry did not close unknown: row=%+v err=%v", row, err)
	}
	if len(row.Executions) != 0 {
		t.Fatalf("superseded unstarted attempt left an execution: %+v", row.Executions)
	}
}

func TestLifecycleSubmitAttempt_AnswersDuringThePreviousFrameCommit(t *testing.T) {
	gate := newStoreGate()
	holds := &holdSwitch{beforeCommit: func() { gate.enter(context.Background()) }}
	db := newSwitchedLedgerStoreAt(t, filepath.Join(t.TempDir(), "content.db"), holds)
	e, pub, lane, h, sid, _ := newLifecycleLedgerEnvWithStore(t, db)
	t.Cleanup(gate.open)
	zero := uint64(0)
	if err := db.Ledger().CreateSession(context.Background(), content.Session{
		ID: sid, WorkspaceID: "ws-lifecycle", LifecycleApplied: &zero,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Hello already confirmed this same prompt, so a second report of it
	// cannot take away the authority to submit while its cursor is held.
	frameDone := make(chan error, 1)
	go func() {
		frameDone <- pub.OrderLifecycleFrame(context.Background(), lane, func(ctx context.Context) error {
			return db.Ledger().ApplyLifecycleFrame(ctx, sid, 100, func(ctx context.Context) error {
				return pub.Ingest(ctx, "T", lifecycleEnv(lane, h, 2, lifecyclePromptEvt()))
			})
		})
	}()
	gate.waitEntered(t, "the prompt frame before commit")

	sendControl(t, e.conn, "lifecycle.submitAttempt", lifecycleSubmitParams(string(h.Domain), "next accepted command"), 43)
	got := decodeSubmitAttemptResult(t, readResponseFor(t, e.conn, 43, 10*time.Second))
	if got.ID == "" {
		t.Fatal("the submit returned an empty attempt id")
	}

	gate.open()
	select {
	case err := <-frameDone:
		if err != nil {
			t.Fatalf("prompt frame did not commit: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the prompt frame did not finish after release")
	}
	readLifecycleWhere(t, e.conn, "the next attempt's running fact", func(f lifecyclepub.Fact) bool {
		return f.Lifecycle == lifecyclepub.LifecycleRunning && f.Attempt != nil && f.Attempt.ID == got.ID
	})
	waittest.WaitFor(t, "the attempt's entry after the prior frame", func() bool {
		row, err := db.Ledger().Entry(context.Background(), got.ID)
		return err == nil && row != nil && row.Phase == content.PhaseOpen
	})
}
