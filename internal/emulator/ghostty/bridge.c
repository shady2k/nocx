#include "bridge.h"

#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>

/* ------------------------------------------------------------------ effects */

/*
 * The program's own replies: a device status report, a mode query, an in-band
 * size report. The bytes are BORROWED — they live only for the duration of
 * this call, which is the library's parser writing to the PTY — so the Go side
 * copies them before it returns.
 */
static void cb_write_pty(GhosttyTerminal terminal, void *userdata,
                         const uint8_t *data, size_t len) {
  (void)terminal;
  /* The library's callback type is const-qualified and cgo's generated header
     for the exported function is not, so the qualifier is dropped here rather
     than in a second declaration of the same function. */
  nocxGoWritePty((uintptr_t)userdata, (uint8_t *)data, len);
}

/*
 * Device attributes (CSI c, CSI > c, CSI = c). The library FORMATS the reply
 * from what this callback reports, and without a callback it ignores the query
 * entirely and the program hears nothing at all.
 *
 * The identity is not invented here. It is what Ghostty itself answers —
 * src/termio/stream_handler.zig:796, "we quack as a VT220. We don't quack as a
 * 420 because we don't support DCS sequences" — minus the clipboard feature it
 * adds when it serves OSC 52 reads, which nocx does not (design §6.2 gives
 * clipboard delivery to the runtime, not to the terminal). So: level 2
 * conformance with colour, a VT220 device type, and a firmware version of 0
 * because an emulator's has no meaning.
 */
static bool cb_device_attributes(GhosttyTerminal terminal, void *userdata,
                                 GhosttyDeviceAttributes *out) {
  (void)terminal;
  (void)userdata;
  out->primary.conformance_level = GHOSTTY_DA_CONFORMANCE_VT220;
  out->primary.features[0] = GHOSTTY_DA_FEATURE_ANSI_COLOR;
  out->primary.num_features = 1;
  out->secondary.device_type = GHOSTTY_DA_DEVICE_TYPE_VT220;
  out->secondary.firmware_version = 0;
  out->secondary.rom_cartridge = 0;
  out->tertiary.unit_id = 0;
  return true;
}

/*
 * XTWINOPS size queries (CSI 14/16/18 t) and the in-band size reports of mode
 * 2048. Every number comes from the terminal itself, which the adapter keeps
 * sized through ghostty_terminal_resize, so this is the terminal answering
 * about its own geometry rather than the adapter inventing one. A terminal
 * whose geometry is zero — which ghostty_terminal_new cannot produce and
 * resize refuses — reports nothing rather than reporting zeroes.
 */
static bool cb_size(GhosttyTerminal terminal, void *userdata,
                    GhosttySizeReportSize *out) {
  (void)userdata;
  uint16_t cols = 0;
  uint16_t rows = 0;
  uint32_t width_px = 0;
  uint32_t height_px = 0;
  if (ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_COLS, &cols) !=
      GHOSTTY_SUCCESS)
    return false;
  if (ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_ROWS, &rows) !=
      GHOSTTY_SUCCESS)
    return false;
  if (cols == 0 || rows == 0) return false;
  if (ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_WIDTH_PX,
                           &width_px) != GHOSTTY_SUCCESS)
    return false;
  if (ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_HEIGHT_PX,
                           &height_px) != GHOSTTY_SUCCESS)
    return false;
  out->columns = cols;
  out->rows = rows;
  out->cell_width = width_px / cols;
  out->cell_height = height_px / rows;
  return true;
}

/*
 * The non-visual effects. Each is a thin shim: it reads the borrowed value the
 * callback carries — from the callback's own argument, or from the terminal,
 * for the two whose callback carries nothing — and forwards the bytes to Go,
 * which copies them before the borrowed memory dies with this call.
 *
 * Installing one of these is what makes the effect exist at all. Without the
 * bell callback a BEL is consumed and nothing says so; without the title and
 * pwd callbacks the terminal still stores the values but no one is told they
 * changed; without the clipboard callback a clipboard write is refused (the
 * header's "returning without replying denies the write" is moot when no
 * callback is installed, since the library then has nobody to ask); without the
 * notification callback OSC 9 and OSC 777 are swallowed.
 *
 * The progress report (OSC 9;4) is deliberately NOT installed. It is a progress
 * hint about a long-running command — a bar a surface may draw — and not a
 * thing the program asked the terminal to DO, so it is not an effect and a
 * runtime that wants it must ask upstream for it separately.
 */
static void cb_bell(GhosttyTerminal terminal, void *userdata) {
  (void)terminal;
  nocxGoBell((uintptr_t)userdata);
}

/* History rows are copied synchronously while the borrowed span still names
 * the linked page-list rows, immediately before the library destroys them. */
static void cb_history_erased(
    GhosttyTerminal terminal, void *userdata,
    const GhosttyTerminalHistoryErased *erased) {
  (void)terminal;
  if (erased == NULL) return;
  nocxGoHistoryErased((uintptr_t)userdata, erased->first_row, erased->count);
}

/*
 * The title is read from the terminal rather than passed to the callback, so
 * it is read HERE, while the borrowed string is alive: GHOSTTY_TERMINAL_DATA_TITLE
 * is valid until the next mutating call, and a Go-side read after this
 * function returned would be reading through a pointer the library was free to
 * invalidate.
 */
static void cb_title_changed(GhosttyTerminal terminal, void *userdata) {
  GhosttyString title = {0};
  if (ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_TITLE, &title) !=
      GHOSTTY_SUCCESS)
    return;
  nocxGoTitle((uintptr_t)userdata, (uint8_t *)title.ptr, title.len);
}

static void cb_pwd_changed(GhosttyTerminal terminal, void *userdata) {
  GhosttyString pwd = {0};
  if (ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_PWD, &pwd) !=
      GHOSTTY_SUCCESS)
    return;
  nocxGoPwd((uintptr_t)userdata, (uint8_t *)pwd.ptr, pwd.len);
}

/*
 * A clipboard write carries its payload in the callback's argument: an array of
 * MIME representations of ONE logical value (the header's words), the first of
 * which is the payload the port carries. A write with no representations is a
 * request to CLEAR the destination, which travels as an effect with an empty
 * body rather than as no effect at all: the program asked for something.
 *
 * The reply is answered success, and it has to be answered here because the
 * header requires it within the callback. Success is the honest answer rather
 * than a convenience: nocx ACCEPTS the write — the effect is the payload being
 * handed to the runtime that will perform it (design §6.2) — and answering
 * denied would tell the program that a write nocx took was refused, which a
 * program that retries or reports an error would then act on. `remember` is
 * left false: a session grant is a permission decision, and this adapter has no
 * notion of one having been given.
 */
static void cb_clipboard_write(GhosttyTerminal terminal, void *userdata,
                               const GhosttyClipboardWrite *write) {
  (void)terminal;
  GhosttyString payload = {0};
  if (write->contents_len > 0) payload = write->contents[0].data;
  nocxGoClipboard((uintptr_t)userdata, (uint8_t *)payload.ptr, payload.len);
  if (write->reply == NULL) return;
  GhosttyClipboardWriteReply reply = {0};
  reply.size = sizeof(reply);
  reply.result = GHOSTTY_CLIPBOARD_WRITE_RESULT_SUCCESS;
  write->reply(write, &reply);
}

/*
 * ADR-0047 §2.2 fixes the presentation request as title and body. Ghostty
 * supplies an empty title for OSC 9 and the program's title for OSC 777.
 * Copy both while the borrowed strings are valid in this callback.
 */
static void cb_desktop_notification(
    GhosttyTerminal terminal, void *userdata,
    const GhosttyTerminalDesktopNotification *notification) {
  (void)terminal;
  nocxGoNotification((uintptr_t)userdata,
                     (uint8_t *)notification->title.ptr,
                     notification->title.len,
                     (uint8_t *)notification->body.ptr,
                     notification->body.len);
}

/*
 * The option value for an effect IS the function pointer, cast to const void*;
 * the value for GHOSTTY_TERMINAL_OPT_USERDATA IS the userdata pointer itself.
 * Passing the address of a stack local holding either one makes the terminal
 * call a stack address on the first effect.
 */
GhosttyResult nocxInstall(GhosttyTerminal terminal, uintptr_t handle) {
  GhosttyResult r = ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_USERDATA,
                                         (const void *)handle);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_WRITE_PTY,
                           (const void *)cb_write_pty);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_DEVICE_ATTRIBUTES,
                           (const void *)cb_device_attributes);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_BELL,
                           (const void *)cb_bell);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_HISTORY_ERASED,
                           (const void *)cb_history_erased);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_TITLE_CHANGED,
                           (const void *)cb_title_changed);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_PWD_CHANGED,
                           (const void *)cb_pwd_changed);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_CLIPBOARD_WRITE,
                           (const void *)cb_clipboard_write);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_DESKTOP_NOTIFICATION,
                           (const void *)cb_desktop_notification);
  if (r != GHOSTTY_SUCCESS) return r;
  return ghostty_terminal_set(terminal, GHOSTTY_TERMINAL_OPT_SIZE,
                              (const void *)cb_size);
}

/* -------------------------------------------------------------------- modes */

GhosttyResult nocxModeValue(GhosttyTerminal terminal, uint16_t mode,
                            bool *out) {
  GhosttyTerminalModeConfig cfg = {0};
  cfg.mode = ghostty_mode_new(mode, false);
  GhosttyResult r = ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_MODE,
                                         &cfg);
  if (r != GHOSTTY_SUCCESS) return r;
  *out = cfg.value;
  return GHOSTTY_SUCCESS;
}

/* ---------------------------------------------------------- pointer shape */

GhosttyResult nocxMouseShape(GhosttyTerminal terminal,
                             GhosttyMouseShape *out) {
  return ghostty_terminal_get(terminal, GHOSTTY_TERMINAL_DATA_MOUSE_SHAPE,
                              out);
}

/* -------------------------------------------------------------------- reads */

/*
 * The running total of grid references this shim has resolved. Resolving is
 * the expensive step — for history it may walk the whole page list — and the
 * count is how the one-resolution-per-row promise of nocxReadRow is kept
 * checkable instead of folklore.
 */
static _Atomic unsigned long long nocx_resolve_count = 0;

/*
 * A grid reference at (x, y) in the COORDINATE SPACE tag names — the active
 * area the cursor moves in, or the scrollback history rows that left it.
 * GhosttyPoint is a tagged union cgo cannot build, which is why the shim
 * exists. The reference is a snapshot and dies at the next mutating call, so
 * every read copies what it needs before returning.
 */
GhosttyResult nocxGridRefAt(GhosttyTerminal terminal, GhosttyPointTag tag,
                            uint32_t x, uint32_t y, GhosttyGridRef *out) {
  atomic_fetch_add(&nocx_resolve_count, 1);
  GhosttyPoint pt = {0};
  pt.tag = tag;
  pt.value.coordinate.x = x;
  pt.value.coordinate.y = y;
  *out = GHOSTTY_INIT_SIZED(GhosttyGridRef);
  return ghostty_terminal_grid_ref(terminal, pt, out);
}

/*
 * The TRACKED counterpart of nocxGridRefAt, at column 0 of row y: the caller
 * wants the row's identity, never one of its cells, so there is no x
 * parameter to build wrong. GhosttyTrackedGridRef is an opaque handle rather
 * than a sized struct, so it needs no GHOSTTY_INIT_SIZED before the call.
 */
GhosttyResult nocxTrackRowAt(GhosttyTerminal terminal, GhosttyPointTag tag,
                             uint32_t y, GhosttyTrackedGridRef *out) {
  GhosttyPoint pt = {0};
  pt.tag = tag;
  pt.value.coordinate.x = 0;
  pt.value.coordinate.y = y;
  return ghostty_terminal_grid_ref_track(terminal, pt, out);
}

static void color_facts(GhosttyStyleColor color, GhosttyStyleColorTag *tag,
                        GhosttyColorPaletteIndex *palette,
                        GhosttyColorRgb *rgb) {
  *tag = color.tag;
  *palette = 0;
  rgb->r = 0;
  rgb->g = 0;
  rgb->b = 0;
  if (color.tag == GHOSTTY_STYLE_COLOR_PALETTE) {
    *palette = color.value.palette;
  } else if (color.tag == GHOSTTY_STYLE_COLOR_RGB) {
    *rgb = color.value.rgb;
  }
}

/*
 * A cell erased under a set background (BCE) holds no text and no style, only
 * the colour, which the library stores as the cell's CONTENT
 * (GHOSTTY_CELL_CONTENT_BG_COLOR_*), not in its style. Reading the style alone
 * lost it: mc's menu bar and htop's header stopped where their text did
 * (nocx-zg3k3.26). It is folded into the background here, the one place both
 * read paths take a cell's colours from.
 */
static GhosttyResult content_background(GhosttyCell cell, nocxStyleFacts *out,
                                        bool *found) {
  *found = false;
  GhosttyCellContentTag tag;
  GhosttyResult r = ghostty_cell_get(cell, GHOSTTY_CELL_DATA_CONTENT_TAG, &tag);
  if (r != GHOSTTY_SUCCESS) return r;
  if (tag == GHOSTTY_CELL_CONTENT_BG_COLOR_PALETTE) {
    GhosttyColorPaletteIndex idx;
    r = ghostty_cell_get(cell, GHOSTTY_CELL_DATA_COLOR_PALETTE, &idx);
    if (r != GHOSTTY_SUCCESS) return r;
    out->bg_tag = GHOSTTY_STYLE_COLOR_PALETTE;
    out->bg_palette = idx;
    *found = true;
  } else if (tag == GHOSTTY_CELL_CONTENT_BG_COLOR_RGB) {
    GhosttyColorRgb rgb;
    r = ghostty_cell_get(cell, GHOSTTY_CELL_DATA_COLOR_RGB, &rgb);
    if (r != GHOSTTY_SUCCESS) return r;
    out->bg_tag = GHOSTTY_STYLE_COLOR_RGB;
    out->bg_rgb = rgb;
    *found = true;
  }
  return GHOSTTY_SUCCESS;
}

GhosttyResult nocxStyleAt(const GhosttyGridRef *ref, nocxStyleFacts *out) {
  GhosttyStyle style = GHOSTTY_INIT_SIZED(GhosttyStyle);
  GhosttyResult r = ghostty_grid_ref_style(ref, &style);
  if (r != GHOSTTY_SUCCESS) return r;
  color_facts(style.fg_color, &out->fg_tag, &out->fg_palette, &out->fg_rgb);
  color_facts(style.bg_color, &out->bg_tag, &out->bg_palette, &out->bg_rgb);
  GhosttyCell cell;
  r = ghostty_grid_ref_cell(ref, &cell);
  if (r != GHOSTTY_SUCCESS) return r;
  bool found;
  r = content_background(cell, out, &found);
  if (r != GHOSTTY_SUCCESS) return r;
  color_facts(style.underline_color, &out->ul_tag, &out->ul_palette,
              &out->ul_rgb);
  out->underline = (GhosttySgrUnderline)style.underline;
  out->bold = style.bold;
  out->italic = style.italic;
  out->faint = style.faint;
  out->blink = style.blink;
  out->inverse = style.inverse;
  out->invisible = style.invisible;
  out->strikethrough = style.strikethrough;
  out->overline = style.overline;
  return GHOSTTY_SUCCESS;
}

/*
 * Count the complete UTF-8 requirement even after the supplied buffer fills.
 * The caller retries the whole row and never observes partial output.
 */
static GhosttyResult nocxUtf8Append(const uint32_t *cps, size_t n,
                                    uint8_t *buf, size_t cap, size_t *used,
                                    size_t *out_off, size_t *out_len) {
  size_t start = *used;
  for (size_t i = 0; i < n; i++) {
    uint32_t cp = cps[i];
    uint8_t enc[4];
    size_t k = 0;
    if (cp < 0x80) {
      enc[k++] = (uint8_t)cp;
    } else if (cp < 0x800) {
      enc[k++] = (uint8_t)(0xC0 | (cp >> 6));
      enc[k++] = (uint8_t)(0x80 | (cp & 0x3F));
    } else if (cp < 0x10000) {
      enc[k++] = (uint8_t)(0xE0 | (cp >> 12));
      enc[k++] = (uint8_t)(0x80 | ((cp >> 6) & 0x3F));
      enc[k++] = (uint8_t)(0x80 | (cp & 0x3F));
    } else {
      enc[k++] = (uint8_t)(0xF0 | (cp >> 18));
      enc[k++] = (uint8_t)(0x80 | ((cp >> 12) & 0x3F));
      enc[k++] = (uint8_t)(0x80 | ((cp >> 6) & 0x3F));
      enc[k++] = (uint8_t)(0x80 | (cp & 0x3F));
    }
    if (*used > SIZE_MAX - k) return GHOSTTY_OUT_OF_MEMORY;
    if (*used + k <= cap) memcpy(buf + *used, enc, k);
    *used += k;
  }
  *out_off = start;
  *out_len = *used - start;
  return GHOSTTY_SUCCESS;
}

GhosttyResult nocxReadRow(GhosttyTerminal terminal, GhosttyPointTag tag,
                          uint32_t y, uint16_t cols,
                          nocxRowCellFacts *out_cells, uint8_t *graphemes,
                          size_t graphemes_cap, size_t max_cluster_bytes,
                          size_t *out_graphemes_len, bool *out_cluster_limited,
                          bool *out_wrap, bool *out_continuation) {
  *out_graphemes_len = 0;
  *out_cluster_limited = false;
  if (cols == 0 ||
      (tag != GHOSTTY_POINT_TAG_ACTIVE && tag != GHOSTTY_POINT_TAG_SCREEN &&
       tag != GHOSTTY_POINT_TAG_HISTORY))
    return GHOSTTY_INVALID_VALUE;
  /* One coordinate resolution for the whole row, in the requested space. */
  GhosttyGridRef ref;
  GhosttyResult r = nocxGridRefAt(terminal, tag, 0, y, &ref);
  if (r != GHOSTTY_SUCCESS) return r;
  GhosttyRow row;
  r = ghostty_grid_ref_row(&ref, &row);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_row_get(row, GHOSTTY_ROW_DATA_WRAP, out_wrap);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_row_get(row, GHOSTTY_ROW_DATA_WRAP_CONTINUATION,
                      out_continuation);
  if (r != GHOSTTY_SUCCESS) return r;

  /* A plain row needs neither style resolution nor a cluster lookup.
     Still inspect the content tag: erased backgrounds live in the cell
     itself, and a wide spacer has a width even without text. */
  bool styled, clusters;
  r = ghostty_row_get(row, GHOSTTY_ROW_DATA_STYLED, &styled);
  if (r != GHOSTTY_SUCCESS) return r;
  r = ghostty_row_get(row, GHOSTTY_ROW_DATA_GRAPHEME, &clusters);
  if (r != GHOSTTY_SUCCESS) return r;
  size_t used = 0;
  for (uint16_t x = 0; x < cols; x++) {
    /* The traversal: the same page node, the same row, the next column. The
       reference is a snapshot of (node, x, y), valid until the next mutating
       call — which cannot happen mid-call, because the caller holds its own
       lock across the read. */
    ref.x = x;
    nocxRowCellFacts *out = &out_cells[x];
    memset(out, 0, sizeof *out);
    GhosttyCell cell;
    r = ghostty_grid_ref_cell(&ref, &cell);
    if (r != GHOSTTY_SUCCESS) return r;
    r = ghostty_cell_get(cell, GHOSTTY_CELL_DATA_WIDE, &out->wide);
    if (r != GHOSTTY_SUCCESS) return r;
    if (!styled && !clusters && out->wide == GHOSTTY_CELL_WIDE_NARROW) {
      GhosttyCellContentTag content;
      r = ghostty_cell_get(cell, GHOSTTY_CELL_DATA_CONTENT_TAG, &content);
      if (r != GHOSTTY_SUCCESS) return r;
      if (content == GHOSTTY_CELL_CONTENT_CODEPOINT) {
        uint32_t cp;
        r = ghostty_cell_get(cell, GHOSTTY_CELL_DATA_CODEPOINT, &cp);
        if (r != GHOSTTY_SUCCESS) return r;
        if (cp == 0) continue;
        if (cp < 0x80) {
          out->has_text = true;
          out->grapheme_off = used;
          out->grapheme_len = 1;
          if (used < graphemes_cap) graphemes[used] = (uint8_t)cp;
          used++;
          continue;
        }
      }
    }
    r = ghostty_cell_get(cell, GHOSTTY_CELL_DATA_HAS_TEXT, &out->has_text);
    if (r != GHOSTTY_SUCCESS) return r;
    r = ghostty_cell_get(cell, GHOSTTY_CELL_DATA_HAS_STYLING, &out->styled);
    if (r != GHOSTTY_SUCCESS) return r;
    if (out->styled) {
      r = nocxStyleAt(&ref, &out->style);
      if (r != GHOSTTY_SUCCESS) return r;
    } else {
      /* An unstyled cell can still carry an erased background in its
         content; then it is styled for the reader's purposes. */
      bool found;
      r = content_background(cell, &out->style, &found);
      if (r != GHOSTTY_SUCCESS) return r;
      out->styled = found;
    }
    if (out->has_text) {
      uint32_t cps[16];
      size_t n = sizeof cps / sizeof cps[0];
      r = ghostty_grid_ref_graphemes(&ref, cps, n, &n);
      if (r == GHOSTTY_OUT_OF_SPACE) {
        /* A cluster longer than the stack buffer: the library reports the
           size it wants rather than truncating, so one exact allocation and
           one re-read, the same shape the Go side's own grapheme read uses. */
        if (n <= sizeof(cps) / sizeof(*cps)) return GHOSTTY_INVALID_VALUE;
        /* Every codepoint needs at least one UTF-8 byte. */
        if (max_cluster_bytes != 0 && n > max_cluster_bytes) {
          *out_cluster_limited = true;
          return GHOSTTY_OUT_OF_SPACE;
        }
        if (n > SIZE_MAX / sizeof(uint32_t)) return GHOSTTY_OUT_OF_MEMORY;
        uint32_t *big = malloc(n * sizeof *big);
        if (big == NULL) return GHOSTTY_OUT_OF_MEMORY;
        size_t bn = n;
        r = ghostty_grid_ref_graphemes(&ref, big, bn, &bn);
        if (r == GHOSTTY_SUCCESS)
          r = nocxUtf8Append(big, bn, graphemes, graphemes_cap, &used,
                             &out->grapheme_off, &out->grapheme_len);
        free(big);
      } else if (r == GHOSTTY_SUCCESS) {
        r = nocxUtf8Append(cps, n, graphemes, graphemes_cap, &used,
                           &out->grapheme_off, &out->grapheme_len);
      }
      if (r != GHOSTTY_SUCCESS) return r;
      if (max_cluster_bytes != 0 && out->grapheme_len > max_cluster_bytes) {
        *out_cluster_limited = true;
        return GHOSTTY_OUT_OF_SPACE;
      }
    }
  }
  *out_graphemes_len = used;
  return used > graphemes_cap ? GHOSTTY_OUT_OF_SPACE : GHOSTTY_SUCCESS;
}

uint64_t nocxGridResolveCount(void) {
  return atomic_load(&nocx_resolve_count);
}

/* -------------------------------------------------------------------- input */

GhosttyResult nocxKeyEncode(GhosttyKeyEncoder encoder, GhosttyKey key,
                            GhosttyMods mods, GhosttyKeyAction action,
                            const char *utf8, size_t utf8_len,
                            uint32_t unshifted, char *out, size_t out_len,
                            size_t *out_written) {
  GhosttyKeyEvent event = NULL;
  GhosttyResult r = ghostty_key_event_new(NULL, &event);
  if (r != GHOSTTY_SUCCESS) return r;
  ghostty_key_event_set_key(event, key);
  ghostty_key_event_set_mods(event, mods);
  ghostty_key_event_set_action(event, action);
  /* Borrowed until the event is freed below, which is why both happen here
     rather than across two calls from Go. */
  if (utf8 != NULL && utf8_len > 0)
    ghostty_key_event_set_utf8(event, utf8, utf8_len);
  /* The Kitty keyboard protocol names a key by its unshifted codepoint; with
     none set the encoder has only the text to go on, and a chord such as
     Ctrl+C went out as the letter (nocx-zg3k3.14.20). */
  if (unshifted != 0) ghostty_key_event_set_unshifted_codepoint(event, unshifted);
  r = ghostty_key_encoder_encode(encoder, event, out, out_len, out_written);
  ghostty_key_event_free(event);
  return r;
}

GhosttyResult nocxMouseEncode(GhosttyMouseEncoder encoder,
                              GhosttyMouseAction action,
                              GhosttyMouseButton button, bool has_button,
                              GhosttyMods mods, float x, float y, char *out,
                              size_t out_len, size_t *out_written) {
  GhosttyMouseEvent event = NULL;
  GhosttyResult r = ghostty_mouse_event_new(NULL, &event);
  if (r != GHOSTTY_SUCCESS) return r;
  ghostty_mouse_event_set_action(event, action);
  if (has_button)
    ghostty_mouse_event_set_button(event, button);
  else
    ghostty_mouse_event_clear_button(event);
  ghostty_mouse_event_set_mods(event, mods);
  GhosttyMousePosition position = {0};
  position.x = x;
  position.y = y;
  ghostty_mouse_event_set_position(event, position);
  r = ghostty_mouse_encoder_encode(encoder, event, out, out_len, out_written);
  ghostty_mouse_event_free(event);
  return r;
}
