// Let the browser stream the attachment to its chosen location. Fetching
// into a Blob here would put a whole multi-gigabyte file in the renderer.
export interface BrowserDownloadSaver {
  kind: 'browser'
  save(url: string): void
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
 * read.
 */
export function createBrowserDownloadSaver(doc: Document = document): BrowserDownloadSaver {
  return {
    kind: 'browser',
    save(url: string): void {
      const a = doc.createElement('a')
      a.href = url
      // Empty: "save it, and take the name from the response".
      a.download = ''
      a.rel = 'noopener'
      a.click()
    },
  }
}
