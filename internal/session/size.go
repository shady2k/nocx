package session

// Size is a terminal's geometry: the grid a channel is created at and the
// pixel dimensions that go with it (AD-1's `{cols, rows, xpixel, ypixel}`).
//
// It is one value rather than four parameters because the four are never
// meaningful apart — a resize that carried three of them would be a size
// nothing can be created at — and because the four travelled as a loose
// tuple through Config, the pty factory, the ssh options and the resize
// lane, which is four places that each had to remember the order.
type Size struct {
	Cols   uint16
	Rows   uint16
	XPixel uint16
	YPixel uint16
}

// Valid reports whether s names a grid a channel can be created at. Pixels
// are deliberately not part of it: a client that knows its cell grid and
// not its pixel geometry has reported a usable size. Since nocx-zg3k3.2.9
// the client that has laid a pane out reports BOTH pixel fields, in
// TIOCSWINSZ's whole-text-area units; zero means "not measured yet" and is
// still a valid report.
func (s Size) Valid() bool { return s.Cols > 0 && s.Rows > 0 }

// defaultCols/defaultRows give a terminal a usable starting geometry when no
// client measurement is available.
const (
	defaultCols uint16 = 80
	defaultRows uint16 = 24
)

// DefaultSize is that default, named once. It is a function rather than a
// package variable so no caller can assign a new default from somewhere
// else in the process: there is one owner of this decision and it is this
// package (AD-8).
func DefaultSize() Size { return Size{Cols: defaultCols, Rows: defaultRows} }

// effectiveSize turns a geometry report into the grid the session runs at.
// The foreground client measures its pane. The backend accepts the measurement
// or supplies a valid default if the report is unusable. Attachment changes
// without a measurement leave the session's committed geometry in place.
func effectiveSize(reported Size) Size {
	if reported.Valid() {
		return reported
	}
	return DefaultSize()
}
