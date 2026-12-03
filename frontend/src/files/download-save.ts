// How a download reaches the disk — one seam, two implementations, and one
// thing neither of them does.
//
// ## The renderer never names a destination path
//
// There is no path parameter here and there is nowhere for one to go. The
// backend answers `files.download` with a URL and
// `Content-Disposition: attachment`, so handing that URL to the browser is
// the whole of the save: the browser puts the file where that person's
// browser puts files, under the name the header carries, by the platform's
// own mechanism. A renderer that chose a directory would be inventing an
// answer the person never gave it, and the one place a person DOES get
// asked — the desktop build's native save dialog — is the other
// implementation of this interface (`download-native.ts`, nocx-9le.8.4):
// the window asks, the window writes, and this side learns only the path
// the person picked. No path is threaded through the seam in either
// direction.
//
// ## Why an anchor and not `fetch` into a Blob
//
// The obvious shape is `fetch(url) -> res.blob() -> URL.createObjectURL`,
// and it is wrong for the reason the contract gives for putting these bytes
// on HTTP in the first place: "a browser streams an HTTP response to disk
// by itself, where a page receiving WebSocket messages would have to hold
// the whole file in the renderer's heap before any of it reached the disk."
// A Blob puts it back in the heap. The download the owner asked for is the
// one for files too big to read in the terminal, so the shape that dies on
// a 4 GB file is the shape that fails the feature.
//
// The native saver is on the same side of that rule for the same reason: it
// hands the URL to the window, which streams the body straight to disk. What
// the renderer must never do is fetch it here — not for the anchor, not for
// a progress bar, not for a checksum.
//
// A navigation costs the renderer nothing and buys nothing back either: it
// cannot watch the transfer, and it does not need to. Progress arrives as
// `files.downloadProgress` and the terminal account as
// `files.downloadDone`, which is RETAINED against the session — so the row
// is correct across a reload the browser's own download survives too.
// Cancel reaches the backend, which stops writing the body; the browser
// then sees a body short of the Content-Length it was promised and reports
// the download as failed, which is what it is.
//
// The one-shot ticket is spent by that navigation and by nothing else, so
// the saver is called exactly once per transfer and never retried: a second
// attempt on a spent ticket is a 410, which would report a failure for a
// file that is already on the disk.

/** What the platform did with the save.
 *
 *  A union rather than a boolean because the two implementations KNOW
 *  different amounts, and pretending otherwise would make one of them lie.
 *  The browser cannot report an outcome: the save is a navigation it does
 *  not survive, so the bytes are the transfer's own account
 *  (files.downloadDone) and this side hears nothing. The window knows
 *  exactly — it showed the dialog and it wrote the file — and a person who
 *  picked a destination is owed the path they picked. */
export type DownloadSaveOutcome =
  /** The platform's own save: the bytes and the destination are its
   *  business, and files.downloadDone is the whole account. */
  | { kind: 'platform' }
  /** Written to `path`, which this person chose in the native dialog. */
  | { kind: 'saved'; path: string }
  /** The native dialog was dismissed. Nothing was written, and the
   *  transfer has to be cancelled rather than left waiting for a fetch
   *  that will never come. */
  | { kind: 'cancelled' }
  /** The native save failed before anything reached the disk. `reason` is
   *  the platform's own words, already safe to show — the ticket is not in
   *  them (internal/downloadsave strips it). */
  | { kind: 'failed'; reason: string }

/** Hand one download to the platform. The URL is absolute — the client
 *  resolved it against the socket's origin, because under `dev-web` the
 *  page and the backend are not on the same one. `name` is the base name
 *  the backend measured on the handle it opened: it is what the native
 *  dialog opens with, and the browser saver ignores it in favour of
 *  `Content-Disposition`, which is the only name that has seen the bytes. */
export interface DownloadSaver {
  /** Start the save. Never rejects: a platform that could not save reports
   *  it as an outcome, because the caller has to answer for it anyway and a
   *  thrown string would be a second vocabulary for one failure. */
  save(url: string, name: string): Promise<DownloadSaveOutcome>
}

/**
 * The browser's own download, started by clicking a detached anchor.
 *
 * `document.body` is not touched: a click on an element outside the
 * document still dispatches, and appending one — even for a tick — is a
 * visible mutation of somebody's page for no gain.
 *
 * `download` is set but is not what makes this work. On a cross-origin URL
 * the attribute is ignored by every browser, and under `dev-web` this URL
 * is always cross-origin; `Content-Disposition: attachment` is what forces
 * the save and names the file, and the backend sets it on every reply. The
 * attribute stays for the same-origin case (the packaged app, where the
 * page is served by the backend), where it is the difference between a save
 * and a navigation to a binary the browser then has to guess about.
 *
 * `rel="noopener"` because an anchor click that DOES navigate must not hand
 * the opened context a handle on this one.
 *
 * The name is deliberately not applied here: a name would override
 * `Content-Disposition`, which the backend built from the handle it actually
 * read. It is the native dialog that needs one, before any header exists.
 */
export function createBrowserDownloadSaver(doc: Document = document): DownloadSaver {
  return {
    // Not `async` and not waiting: the navigation is the save, and this
    // renderer sees neither its progress nor its outcome.
    save(url: string): Promise<DownloadSaveOutcome> {
      const a = doc.createElement('a')
      a.href = url
      // Empty: "save it, and take the name from the response".
      a.download = ''
      a.rel = 'noopener'
      a.click()
      return Promise.resolve({ kind: 'platform' })
    },
  }
}
