package sessionruntime

import (
	"bytes"
	"strings"
	"testing"
)

func TestCachedFrameEscapingAndOwnership(t *testing.T) {
	var cache frameCache
	s := denseSnapshot(120, 40)
	title := strings.Repeat(`"}],"rows":[]}`, 100) + "<>&\u2028\u2029"
	s.Title = &title
	s.Rows[0].Cells[0].Grapheme = "\"\\\n<&>\u2028"
	for i := range 3 {
		s.Revision++
		s.Cursor.X = i
		want, err := EncodeFrame(s)
		if err != nil {
			t.Fatal(err)
		}
		got, err := cache.encode(s)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("revision %d: full frame differs: %v", s.Revision, err)
		}
		// A consumer owning one output must not corrupt a subsequent hit.
		clear(got)
	}
}
