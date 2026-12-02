package transport

// The background operation row: what the backend is doing on somebody's
// behalf when no call is waiting for it (ADR-8eej3e66 §8 as amended for the
// helper install by ADR-tyekqwf3).
//
// # Why the table lives here
//
// A row is a fact of the BACKEND, not of a socket: the install runs on the
// connection's own background decision, survives a tab closing, and is over
// or still going when a window reconnects. So the transport keeps the last
// state of every live row and reconciles a new socket against it — the one
// thing a reconnect can do besides losing the row is be shown it again, which
// is what "replay as started" is.
//
// # The order everything obeys
//
// One mutex orders three events against each other: a row starting or moving,
// a row ending, and a socket's registration with the ids that are live at that
// instant. That is what makes "the snapshot and the stream never both speak"
// true — a row either existed before the subscription (and is in the snapshot
// and was not broadcast to this socket) or started after it (and was broadcast
// and is not in the snapshot). The enqueue is non-blocking and O(1); the mutex
// is never held across a socket write.
//
// # The reserved FIFO, one row at a time
//
// Rows ride the connection's existing critical queue (TryCriticalNotify), the
// same reserved capacity responses and broker requests use: a row that cannot
// be queued must not be silently dropped, and the queue closes the connection
// rather than lose it. The snapshot is delivered one row at a time and each
// frame carries a completion witness; the next is enqueued only when the
// previous has left the queue, so a large snapshot cannot fill the queue and
// overtake its own order. The witness runs on the pump, never on the install
// path — the install's goroutine only ever enqueues its own event.

import "sync"

// operationRowMethod is the one notification name this table speaks.
const operationRowMethod = "operation.row"

// OperationKindInstall is the wire's `kind` for the background helper
// installation — the first producer, and the only member of the enum today.
// It is named here so the Go side spells the enum's value once.
const OperationKindInstall = "install"

// OperationRow is one live background operation as the wire carries it. The
// publisher is the composition root (farhelper's observer), and the vocabulary
// here is the wire's: `kind` names what the work is, `title` is the
// catalogue's sentence, and `machine` is a display name — never a path.
type OperationRow struct {
	OperationID string
	Revision    uint64
	Kind        string
	Title       string
	Machine     string
	Stage       string
	Done        int64
	Total       int64
}

// OperationRows is the transport's table of live rows and the sockets it
// publishes them to. The zero value is not usable; NewOperationRows is.
type OperationRows struct {
	mu    sync.Mutex
	rows  map[string]OperationRow
	order []string
	conns map[*wsConn]struct{}
}

func NewOperationRows() *OperationRows {
	return &OperationRows{
		rows:  make(map[string]OperationRow),
		conns: make(map[*wsConn]struct{}),
	}
}

// WithOperationRows installs the table a composition root already holds, so
// one hub can be handed to both the transport and the party that publishes
// rows into it.
func WithOperationRows(rows *OperationRows) WSServerOption {
	return func(s *WSServer) {
		if rows != nil {
			s.operationRows = rows
		}
	}
}

// Started begins a row, or replaces one a reconnect replay has already shown.
// A repeated id keeps its position in the snapshot's order: a row that is
// still the same attempt must not move under the person reading it.
func (r *OperationRows) Started(row OperationRow) {
	if row.OperationID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.rows[row.OperationID]; !exists {
		r.order = append(r.order, row.OperationID)
	}
	r.rows[row.OperationID] = row
	r.broadcastLocked(row.startedFrame())
}

// Progress moves a live row. A row nobody started is not drawn, and a frame
// no newer than the one already held is dropped: the writer both coalesces
// and keeps its revisions, so this is the second line of the same fence.
func (r *OperationRows) Progress(row OperationRow) {
	if row.OperationID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	current, live := r.rows[row.OperationID]
	if !live || row.Revision <= current.Revision {
		return
	}
	r.rows[row.OperationID] = row
	r.broadcastLocked(row.progressFrame())
}

// Ended removes a live row and tells every socket exactly once. An unknown id
// is the ordinary race a reconnect replay resolves by itself: the row was gone
// before the socket asked.
func (r *OperationRows) Ended(operationID string) {
	if operationID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, live := r.rows[operationID]; !live {
		return
	}
	delete(r.rows, operationID)
	for i, id := range r.order {
		if id == operationID {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
	r.broadcastLocked(operationRowEndedFrame(operationID))
}

// subscribe registers a socket and starts its reconciliation, atomically:
// a row that starts after this point is broadcast to it, and a row that
// existed before it is in the snapshot (and was not broadcast to it).
func (r *OperationRows) subscribe(wc *wsConn) {
	if r == nil || wc == nil {
		return
	}
	r.mu.Lock()
	r.conns[wc] = struct{}{}
	ids := append([]string(nil), r.order...)
	r.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	go r.replay(wc, ids)
}

// unsubscribe drops a socket; an in-flight replay's next step finds itself
// unsubscribed and stops.
func (r *OperationRows) unsubscribe(wc *wsConn) {
	if r == nil || wc == nil {
		return
	}
	r.mu.Lock()
	delete(r.conns, wc)
	r.mu.Unlock()
}

// replay delivers the snapshot one row at a time, each frame after the
// previous one has left the critical queue (written, or dropped by a close).
func (r *OperationRows) replay(wc *wsConn, ids []string) {
	for _, id := range ids {
		if !r.replayStep(wc, id) {
			return
		}
	}
}

// replayStep sends one snapshot row, re-checking UNDER THE TABLE'S ORDER that
// the row is still live and this socket still subscribed before it enqueues.
// The enqueue is inside the lock on purpose: a row that ended between the
// check and the send would otherwise be re-created on the socket after its
// removal.
func (r *OperationRows) replayStep(wc *wsConn, id string) bool {
	r.mu.Lock()
	row, live := r.rows[id]
	if !live {
		r.mu.Unlock()
		return true
	}
	if _, subscribed := r.conns[wc]; !subscribed {
		r.mu.Unlock()
		return false
	}
	confirmed := make(chan struct{})
	err := wc.TryNotifySent(operationRowMethod, row.startedFrame(), func() { close(confirmed) })
	r.mu.Unlock()
	if err != nil {
		return false
	}
	select {
	case <-confirmed:
		return true
	case <-wc.out.Done():
		return false
	}
}

// broadcastLocked enqueues one frame on every socket, on the reserved FIFO.
// The caller holds mu, and every enqueue is non-blocking: a stuck renderer's
// queue closes its own connection rather than delaying this one.
func (r *OperationRows) broadcastLocked(frame []byte) {
	for wc := range r.conns {
		_ = wc.TryCriticalNotify(operationRowMethod, frame)
	}
}

// operationRowStateDTO is the wire's whole-row frame, shared by `started` and
// `progress`: the event is the only difference, and the schema declares both
// branches with explicit required fields and no additional properties.
type operationRowStateDTO struct {
	Event       string `json:"event"`
	OperationID string `json:"operationId"`
	Revision    uint64 `json:"revision"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Machine     string `json:"machine"`
	Stage       string `json:"stage"`
	Done        int64  `json:"done"`
	Total       int64  `json:"total"`
}

// operationRowEndedDTO is the removal: identity and nothing else.
type operationRowEndedDTO struct {
	Event       string `json:"event"`
	OperationID string `json:"operationId"`
}

func (row OperationRow) state(event string) operationRowStateDTO {
	return operationRowStateDTO{
		Event:       event,
		OperationID: row.OperationID,
		Revision:    row.Revision,
		Kind:        row.Kind,
		Title:       row.Title,
		Machine:     row.Machine,
		Stage:       row.Stage,
		Done:        row.Done,
		Total:       row.Total,
	}
}

func (row OperationRow) startedFrame() []byte { return mustMarshal(row.state("started")) }

func (row OperationRow) progressFrame() []byte { return mustMarshal(row.state("progress")) }

func operationRowEndedFrame(operationID string) []byte {
	return mustMarshal(operationRowEndedDTO{Event: "ended", OperationID: operationID})
}
