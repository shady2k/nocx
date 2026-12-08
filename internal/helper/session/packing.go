package session

import (
	"encoding/json"
	"errors"
	"sync"
	"unsafe"

	"github.com/shady2k/nocx/internal/emulator"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/sessionruntime"
)

// A batch shares one array of slots between preparation, the FIFO (including
// an in-flight write), and the retained window. A replay pins its own view.
// Even a one-row suffix can keep the whole array alive: a partial ACK moves
// the index but does not refund its backing storage. All fields use rowMu.
type batchHold struct {
	refs    int
	bytes   int64
	next    *batchHold
	pending []sessionruntime.CompactRow // unprepared suffix; nil once immutable
}

func retainedBatchBytes(rows []emulator.Row) int64 {
	// The second span is the pump's bounded replay snapshot. Reserve it here
	// so replay is possible even with a full pool, without an uncharged copy.
	n := int64(unsafe.Sizeof(batchHold{}) + 2*unsafe.Sizeof(retainedRowSpan{}))
	n += int64(len(rows)) * int64(unsafe.Sizeof(sessionruntime.CompactRow{}))
	for _, row := range rows {
		n += sessionruntime.RawRowBytes(row)
	}
	return n
}

func (s *hostSession) dropBatchLocked(h *batchHold) {
	if h != nil {
		h.refs--
		if h.refs == 0 {
			s.rowPool.release(rowOwnerResend, h.bytes)
		}
	}
}

// Only admitted, charged batches can be linked here. The sole sender, which
// orders both live delivery and replay, can request exactly one frame at a
// time. Neither the worker nor the ingesting thread ever writes to a sink.
type rowPacker struct {
	head, tail      *batchHold
	wire            *rowWireJob
	changed         *sync.Cond
	running, closed bool
}

type rowWireJob struct {
	hold    *batchHold // live only; replay already pinned immutable rows
	after   int        // batch rows after this frame, which need not be ready
	rows    []sessionruntime.CompactRow
	doc     proto.OutputRowsDoc
	payload []byte
	err     error
}

var errPackingClosed = errors.New("row preparation stopped")

func (s *hostSession) startPackerLocked() {
	p := &s.packing
	if p.changed == nil {
		p.changed = sync.NewCond(&s.rowMu)
	}
	if !p.running {
		p.running = true
		go s.packRows()
	}
}

func (s *hostSession) schedulePackingLocked(h *batchHold) {
	p := &s.packing
	if p.tail == nil {
		p.head = h
	} else {
		p.tail.next = h
	}
	p.tail = h
	s.startPackerLocked()
}

func (s *hostSession) waitPacked(h *batchHold) bool {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	for h != nil && h.pending != nil && !s.packing.closed && !s.rowDrainAbandoned {
		s.packing.changed.Wait()
	}
	return !s.packing.closed && !s.rowDrainAbandoned
}

func (s *hostSession) rowsPayload(rows []sessionruntime.CompactRow, doc proto.OutputRowsDoc, hold *batchHold, after int) ([]byte, error) {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	p := &s.packing
	if p.closed || s.rowDrainAbandoned {
		return nil, errPackingClosed
	}
	j := &rowWireJob{rows: rows, doc: doc, hold: hold, after: after}
	p.wire = j
	s.startPackerLocked()
	for p.wire != nil {
		p.changed.Wait()
	}
	if p.closed || s.rowDrainAbandoned {
		return nil, errPackingClosed
	}
	return j.payload, j.err
}

// Service one requested frame and one frame-sized piece of the oldest
// retained batch per turn. Neither a long replay nor a burst of admissions
// can starve the other. Selection and JSON both run outside rowMu.
func (s *hostSession) packRows() {
	p := &s.packing
	s.rowMu.Lock()
	for p.head != nil || p.wire != nil {
		j := p.wire
		if j != nil && (p.closed || s.rowDrainAbandoned || j.hold == nil || len(j.hold.pending) <= j.after) {
			if !p.closed && !s.rowDrainAbandoned {
				s.rowMu.Unlock()
				j.doc.Rows, j.err = sessionruntime.EncodeStoredRows(j.rows)
				if j.err == nil {
					j.payload, j.err = json.Marshal(j.doc)
				}
				s.rowMu.Lock()
			}
			p.wire = nil
			p.changed.Broadcast()
		}
		h := p.head
		if h == nil {
			continue
		}
		if !p.closed && !s.rowDrainAbandoned && h.refs > 1 {
			part := h.pending[:min(len(h.pending), rowsPerFrame)]
			var replacements [rowsPerFrame]sessionruntime.CompactRow
			s.rowMu.Unlock()
			saved := sessionruntime.SelectForRetention(part, replacements[:len(part)])
			s.rowMu.Lock()
			if saved > 0 {
				for i := range part {
					if !replacements[i].IsGrid() {
						part[i] = replacements[i]
					}
				}
				h.bytes -= saved
				s.rowPool.release(rowOwnerResend, saved)
			}
			h.pending = h.pending[len(part):]
			if len(h.pending) > 0 {
				continue
			}
		}
		p.head, h.next, h.pending = h.next, nil, nil
		if p.head == nil {
			p.tail = nil
		}
		s.dropBatchLocked(h)
		p.changed.Broadcast()
	}
	p.running = false
	p.changed.Broadcast()
	s.rowMu.Unlock()
}

// The runtime has stopped admitting, and the sender drained or was abandoned.
// Cancel unused work and join the worker; unlike a sink it has no external
// wait. A write or replay still inside a blocked sink keeps its own charge.
func (s *hostSession) finishPacking() {
	s.rowMu.Lock()
	defer s.rowMu.Unlock()
	p := &s.packing
	p.closed = true
	for p.running {
		p.changed.Wait()
	}
	for _, span := range s.resendWindow {
		s.dropBatchLocked(span.hold)
	}
	s.resendWindow = nil
	s.rowPool.release(rowOwnerDroppedEnds, int64(len(s.resendEnds))*int64(unsafe.Sizeof(droppedEnd{})))
	s.resendEnds = nil
}
