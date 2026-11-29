package transport

// The submit's ANSWER and the content store (nocx-oalo1.6.17).
//
// A running command's output reaches its pane within a moment, and a slow
// content-store answer never holds it for seconds. The renderer writes the
// command's bytes to the pty when lifecycle.submitAttempt resolves
// (ADR-0024 §5), so every store call on that path is a HOLD on the command.
//
// The test holds the store at a gate the test controls — the ledger's own
// Submit, and the block-rows open — and reads the answer off the socket
// while the store is stuck. The answer is the product's promise that the
// command may run; the row is the record that it did.
//
// Before the fix the submit wrote the row and opened the block BEFORE
// answering, so the answer waited for the store: red here. After it, the
// answer comes first and the row follows.

import (
	"context"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/content"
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

func TestLifecycleSubmitAttempt_AnswersWhileTheContentStoreIsStuck(t *testing.T) {
	db := newLedgerStore(t)
	ledgerGate := newStoreGate()
	rowsGate := newStoreGate()
	blocking := &gatedLedgerDB{ContentDB: db, gate: ledgerGate}
	e, _, _, h, _, _ := newLifecycleLedgerEnvWithStore(t, blocking)
	e.ws.blockRowsStore = &gatedBlockStore{LedgerRepository: db.Ledger(), gate: rowsGate}
	t.Cleanup(func() {
		ledgerGate.open()
		rowsGate.open()
	})

	const command = "printf nocx-oalo1-6-17"
	sendControl(t, e.conn, "lifecycle.submitAttempt", lifecycleSubmitParams(string(h.Domain), command), 43)

	// THE ANSWER COMES FIRST. The store is held at its gate from the start,
	// so a store write cannot have completed while this read waits — an
	// answer that arrived here did not wait for the store.
	resp := readResponseFor(t, e.conn, 43, 10*time.Second)
	got := decodeSubmitAttemptResult(t, resp)
	if got.ID == "" {
		t.Fatal("the submit returned an empty attempt id")
	}

	// The durable write is in flight and stuck: the row the submit opens is
	// written, and the write is waiting for the store.
	ledgerGate.waitEntered(t, "the submit's ledger row")

	// THE ROW IS STILL THE ROW'S TO WRITE: releasing the store completes it.
	ledgerGate.open()
	rowsGate.open()
	waittest.WaitFor(t, "the attempt's ledger row", func() bool {
		row, err := db.Ledger().Entry(context.Background(), got.ID)
		return err == nil && row != nil
	})
}
