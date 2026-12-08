package sessionruntime

import (
	"testing"

	"github.com/shady2k/nocx/internal/emulator"
)

type prefixRowCounter struct {
	emulator.Terminal
	reads int
}

func (e *prefixRowCounter) Row(y int) (emulator.Row, error) {
	e.reads++
	return e.Terminal.Row(y)
}

func prefixCountingRuntime(t *testing.T) (*Session, *prefixRowCounter) {
	t.Helper()
	var counter *prefixRowCounter
	s, _, _ := realRuntime(t, func(cfg *Config) {
		counter = &prefixRowCounter{Terminal: cfg.Emulator}
		cfg.Emulator = counter
	})
	return s, counter
}

func (e *prefixRowCounter) refreshReads(s *Session) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.reads = 0
	s.refreshOutputPrefixesLocked()
	return e.reads
}

func TestUnpinnedPrefixRefreshDoesNotCaptureRows(t *testing.T) {
	s, counter := prefixCountingRuntime(t)
	if err := s.Ingest([]byte("visible output")); err != nil {
		t.Fatal(err)
	}
	if reads := counter.refreshReads(s); reads != 0 {
		t.Fatalf("unpinned refresh captured %d rows", reads)
	}
}

func TestPrefixRefreshCapturesOnlyForOnscreenOutputPins(t *testing.T) {
	s, counter := prefixCountingRuntime(t)
	rows := s.geom.Geometry.Rows
	if err := s.Ingest([]byte("first command\r\n" + outputMarkerFixed)); err != nil {
		t.Fatal(err)
	}
	nonce := obsNonce(1)
	s.SightFenceBoundary(t, nonce)
	capture := s.rendezvous[nonce].captured
	if reads := counter.refreshReads(s); reads != rows || !capture.OutputPrefixBasis.Standing {
		t.Fatalf("only the parked mark is visible: read %d rows, basis %+v", reads, capture.OutputPrefixBasis)
	}

	obsFeed(t, s, 0, 3)
	if err := s.Ingest([]byte(outputMarkerFixed)); err != nil {
		t.Fatal(err)
	}
	open := s.observation
	if reads := counter.refreshReads(s); reads != rows || !open.OutputPrefixBasis.Standing || !capture.OutputPrefixBasis.Standing {
		t.Fatalf("two visible marks should share one screen: read %d rows, open %+v, parked %+v", reads, open.OutputPrefixBasis, capture.OutputPrefixBasis)
	}

	// The marks started at rows 1 and 4. Scroll just two rows into history.
	obsFeed(t, s, 3, rows-3)
	if reads := counter.refreshReads(s); reads != rows || !open.OutputPrefixBasis.Standing || capture.OutputPrefixBasis != (outputPrefixBasis{}) {
		t.Fatalf("only the open mark remains visible: read %d rows, open %+v, parked %+v", reads, open.OutputPrefixBasis, capture.OutputPrefixBasis)
	}
	obsFeed(t, s, rows, 3)
	if reads := counter.refreshReads(s); reads != 0 || open.OutputPrefixBasis != (outputPrefixBasis{}) {
		t.Fatalf("both marks are in history: read %d rows, open basis %+v", reads, open.OutputPrefixBasis)
	}
	for _, pin := range []emulator.RowTrack{open.OutputStartTrack, capture.OutputStartTrack} {
		if pin == nil || !pin.Alive() {
			t.Fatal("refresh released a mark that was only scrolled into history")
		}
	}
}
