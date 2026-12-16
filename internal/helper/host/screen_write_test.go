package host

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestScreenWriteReusesStorage(t *testing.T) {
	h := New(nil, io.Discard, "", "", nil)
	f := proto.ScreenDataFrame{PartCount: 1, Payload: bytes.Repeat([]byte("x"), 18000)}
	if n := testing.AllocsPerRun(50, func() {
		if err := h.SendScreenFrame(f); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Fatalf("steady screen writes allocate %.1f objects per part", n)
	}
}

func TestScreenWriteAlternatingParts(t *testing.T) {
	var got, want bytes.Buffer
	h := New(nil, &got, "", "", nil)
	for i, n := range []int{17500, 200, proto.MaxScreenDataPayloadBytes + 37, 0, 1000} {
		data := bytes.Repeat([]byte{byte(i)}, n)
		parts, err := proto.SplitScreenDataFrame([16]byte{1}, [16]byte{2}, uint64(i+1), data)
		if err != nil {
			t.Fatal(err)
		}
		ordinary := proto.SessionFrame{Payload: []byte("session output")}
		want.Write(proto.EncodeFrame(proto.TypeSessionData, 0, 0, proto.EncodeSessionFrame(ordinary)))
		if err := h.SendSessionData(ordinary); err != nil {
			t.Fatal(err)
		}
		for _, part := range parts {
			// Compare reused storage with a fresh frame for each part.
			want.Write(proto.EncodeScreenWireFrame(nil, part))
			if err := h.SendScreenFrame(part); err != nil {
				t.Fatal(err)
			}
		}
		clear(data)
	}
	if !bytes.Equal(got.Bytes(), want.Bytes()) {
		t.Fatal("reused storage changed the screen stream")
	}
}

func TestScreenWriteScratchDoesNotRetainOversizedParts(t *testing.T) {
	h := New(nil, io.Discard, "", "", nil)
	const overhead = proto.HeaderLen + proto.ScreenDataFrameHeaderLen
	f := proto.ScreenDataFrame{PartCount: 1, Payload: make([]byte, maxScreenWriteScratch-overhead+1)}
	if err := h.SendScreenFrame(f); err != nil {
		t.Fatal(err)
	}
	if cap(h.screenScratch) != 0 {
		t.Fatalf("first oversized write retained %d bytes", cap(h.screenScratch))
	}
	f.Payload = f.Payload[:len(f.Payload)-1]
	if err := h.SendScreenFrame(f); err != nil {
		t.Fatal(err)
	}
	if cap(h.screenScratch) != maxScreenWriteScratch {
		t.Fatalf("exact-limit write retained %d bytes", cap(h.screenScratch))
	}
	held := &h.screenScratch[:1][0]
	f.Payload = f.Payload[:len(f.Payload)+1]
	if err := h.SendScreenFrame(f); err != nil {
		t.Fatal(err)
	}
	if cap(h.screenScratch) != maxScreenWriteScratch || &h.screenScratch[:1][0] != held {
		t.Fatal("oversized write displaced the reusable storage")
	}
}

func TestWriteErrorsReachScreenAndSessionCallers(t *testing.T) {
	r, w := io.Pipe()
	_ = r.Close()
	t.Cleanup(func() { _ = w.Close() })
	for _, tc := range []struct {
		name   string
		writer io.Writer
		want   error
	}{
		{"closed pipe", w, io.ErrClosedPipe},
		{"short write", shortScreenWriter{}, io.ErrShortWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := New(nil, tc.writer, "", "", nil)
			if err := h.SendScreenFrame(proto.ScreenDataFrame{PartCount: 1}); !errors.Is(err, tc.want) {
				t.Errorf("screen write: %v, want %v", err, tc.want)
			}
			if err := h.SendSessionData(proto.SessionFrame{}); !errors.Is(err, tc.want) {
				t.Errorf("session write: %v, want %v", err, tc.want)
			}
		})
	}
}

type shortScreenWriter struct{}

func (shortScreenWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }
