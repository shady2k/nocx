package host_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/shady2k/nocx/internal/helper/host"
	"github.com/shady2k/nocx/internal/helper/proto"
)

func TestScreenWriteReusesStorage(t *testing.T) {
	h := host.New(nil, io.Discard, "", "", nil)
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
	h := host.New(nil, &got, "", "", nil)
	for i, n := range []int{17500, 200, proto.MaxScreenDataPayloadBytes + 37, 0, 1000} {
		data := bytes.Repeat([]byte{byte(i)}, n)
		parts, err := proto.SplitScreenDataFrame([16]byte{1}, [16]byte{2}, uint64(i+1), data)
		if err != nil {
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
	r, w := io.Pipe()
	_ = r.Close()
	defer func() { _ = w.Close() }()
	if err := host.New(nil, w, "", "", nil).SendScreenFrame(proto.ScreenDataFrame{PartCount: 1}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("closed pipe: %v", err)
	}
	if err := host.New(nil, shortScreenWriter{}, "", "", nil).SendScreenFrame(proto.ScreenDataFrame{PartCount: 1}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short screen write: %v", err)
	}
}

type shortScreenWriter struct{}

func (shortScreenWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }
