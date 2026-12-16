package ghostty

/*
#include "bridge.h"

typedef struct {
  GhosttyRenderStateRowId id;
  bool complex;
} nocxRowStamp;

// Keep all native iteration inside a single cgo call. Never interpret a
// viewport's damage as active-screen damage when the two have diverged.
static bool nocxDamage(GhosttyTerminal t, GhosttyRenderState state,
                       GhosttyRenderStateRowIterator it, size_t count,
                       nocxRowStamp *stamps, bool *clean) {
  bool active;
  GhosttyRenderStateDirty dirty;
  if (ghostty_terminal_get(t, GHOSTTY_TERMINAL_DATA_VIEWPORT_ACTIVE, &active) != GHOSTTY_SUCCESS ||
      !active ||
      ghostty_render_state_update(state, t) != GHOSTTY_SUCCESS ||
      ghostty_render_state_get(state, GHOSTTY_RENDER_STATE_DATA_DIRTY, &dirty) != GHOSTTY_SUCCESS ||
      ghostty_render_state_get(state, GHOSTTY_RENDER_STATE_DATA_ROW_ITERATOR, &it) != GHOSTTY_SUCCESS)
    return false;
  size_t i = 0;
  while (ghostty_render_state_row_iterator_next(it)) {
    GhosttyRenderStateRowId id;
    bool changed;
    if (i >= count ||
        ghostty_render_state_row_get(it, GHOSTTY_RENDER_STATE_ROW_DATA_ID, &id) != GHOSTTY_SUCCESS ||
        ghostty_render_state_row_get(it, GHOSTTY_RENDER_STATE_ROW_DATA_DIRTY, &changed) != GHOSTTY_SUCCESS)
      return false;
    GhosttyGridRef ref;
    GhosttyRow row;
    bool wrap, continuation, clusters;
    if (nocxGridRefAt(t, GHOSTTY_POINT_TAG_ACTIVE, 0, (uint32_t)i, &ref) != GHOSTTY_SUCCESS ||
        ghostty_grid_ref_row(&ref, &row) != GHOSTTY_SUCCESS ||
        ghostty_row_get(row, GHOSTTY_ROW_DATA_WRAP, &wrap) != GHOSTTY_SUCCESS ||
        ghostty_row_get(row, GHOSTTY_ROW_DATA_WRAP_CONTINUATION, &continuation) != GHOSTTY_SUCCESS ||
        ghostty_row_get(row, GHOSTTY_ROW_DATA_GRAPHEME, &clusters) != GHOSTTY_SUCCESS)
      return false;
    // The pinned library can clear a spacer in the preceding wrapped
    // line or extend a grapheme without marking that row dirty. Check
    // both sides of transitions using the active grid, not its render copy.
    bool complex = clusters || wrap || continuation;
    nocxRowStamp old = stamps[i];
    clean[i] = dirty != GHOSTTY_RENDER_STATE_DIRTY_FULL && !changed && !complex && !old.complex &&
               old.id.bits[0] == id.bits[0] && old.id.bits[1] == id.bits[1];
    stamps[i++] = (nocxRowStamp){id, complex};
  }
  return i == count && ghostty_render_state_clean(state) == GHOSTTY_SUCCESS;
}
*/
import "C"

type frameDamage struct {
	state    C.GhosttyRenderState
	iter     C.GhosttyRenderStateRowIterator
	stamps   []C.nocxRowStamp
	sequence uint64
}

func (d *frameDamage) release() {
	C.ghostty_render_state_row_iterator_free(d.iter)
	C.ghostty_render_state_free(d.state)
	*d = frameDamage{sequence: d.sequence}
}

// DiscardFrameDamage frees the native render state when publication cannot
// reuse it. The next sample must establish a fresh baseline.
func (t *terminal) DiscardFrameDamage() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.damage.release()
}

// UnchangedFrameRows reports same-position rows unchanged since the
// previous sample. Missing history, a skipped sample or native failure
// requires a full read. The caller owns the result, never native cells.
func (t *terminal) UnchangedFrameRows(previous uint64) (uint64, []bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := &t.damage
	if t.t == nil {
		return 0, nil
	}
	if d.state == nil {
		if C.ghostty_render_state_new(nil, &d.state) != C.GHOSTTY_SUCCESS ||
			C.ghostty_render_state_row_iterator_new(nil, &d.iter) != C.GHOSTTY_SUCCESS {
			d.release()
			return 0, nil
		}
		d.stamps = make([]C.nocxRowStamp, t.geom.Rows)
	}
	clean := make([]bool, len(d.stamps))
	if !C.nocxDamage(t.t, d.state, d.iter, C.size_t(len(d.stamps)), &d.stamps[0], (*C.bool)(&clean[0])) {
		d.release()
		return 0, nil
	}
	if previous == 0 || previous != d.sequence {
		clean = nil
	}
	d.sequence++
	return d.sequence, clean
}
