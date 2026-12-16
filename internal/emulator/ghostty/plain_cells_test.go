package ghostty

import (
	"strings"
	"testing"
)

func TestPlainCellsMatchScalarAcrossRowTransitions(t *testing.T) {
	term := departedTerm(t, 96, 4)
	var printable strings.Builder
	for r := ' '; r <= '~'; r++ {
		printable.WriteRune(r)
	}
	for _, edit := range []string{
		printable.String(), "\x1b[1;2He", "\u0301", "\x1b[1;96H界",
		"\x1b[1;1H\x1b[48;2;20;40;60m\x1b[2K\x1b[0mplain",
		"\x1b[2;1H\x1b[42m\x1b[2K\x1b[0m\x1b[2;20Habc",
		"\x1b[3;1H\x1b[1;31mred\x1b[0m🙂foo", "\x1b[2J\x1b[H" + printable.String(),
	} {
		departedFeed(t, term, edit)
		activeRowsMatchCells(t, term, 96, 4)
	}
}
