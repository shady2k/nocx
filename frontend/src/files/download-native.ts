// The desktop saver: the window's native save dialog, and the file manager
// that shows where the file went (nocx-9le.8.4, ALX-2710).
//
// WHY THIS IS NOT THE BROWSER'S ANCHOR. In the packaged webview a click on an
// `<a download>` saves nothing the person can find and says nothing about
// where it went — the browser's own download shelf does not exist here. The
// window can do what a browser would: ask for a destination with the native
// save dialog and stream the body there (downloadsave.go). This module is the
// renderer's end of that call and nothing more: it hands over the URL and the
// name, and reports the path back.
//
// THE BYTES ARE NOT FETCHED HERE, and that is the rule this module exists on
// the right side of (`download-save.ts` says why a Blob fails a 4 GB file):
// the Go side streams the response body to disk. A fetch here would put the
// whole file back in the heap.
//
// THE RENDERER STILL DECIDES NOTHING (AD-3). Whether a download may be
// offered for this tab is `download-eligibility.ts`'s; whether the URL may be
// fetched and the name written is the window's own gate
// (internal/downloadsave). This module picks an implementation and maps its
// answers into the saver's vocabulary.

import { HostRevealPath, HostSaveDownload } from '../../bindings/github.com/shady2k/nocx/wailsapp'
import { bindingReachable } from '../wails-runtime'
import type { DownloadSaver, DownloadSaveOutcome } from './download-save'

/** The binding the reachability probe asks about. Both effects live on the
 *  same bound struct, so one answer covers the pair — the same rule
 *  `client-host.ts` follows for its six. */
const NATIVE_SAVE_BINDING = 'main.WailsApp.HostSaveDownload'

/** The native effects this saver needs, as a seam. The default binds the
 *  generated Wails bindings; a test binds doubles and needs no runtime. */
export interface NativeDownloadBindings {
  /** Save the download and answer the absolute path, or "" when the person
   *  dismissed the dialog. */
  save(url: string, name: string): Promise<string>
  /** Show a saved file in the platform's file manager. */
  reveal(path: string): Promise<void>
}

const wailsBindings: NativeDownloadBindings = {
  save: (url, name) => HostSaveDownload(url, name),
  reveal: (path) => HostRevealPath(path),
}

/** Does this window have the native save at all? False in a plain browser,
 *  in the e2e harness and under `dev-web`, where the browser saver is the
 *  honest answer rather than a second path. */
export function hasNativeDownloadSaver(): boolean {
  return bindingReachable(NATIVE_SAVE_BINDING)
}

/** The window's save, as one `DownloadSaver`. */
export function createNativeDownloadSaver(
  bindings: NativeDownloadBindings = wailsBindings,
): DownloadSaver {
  return {
    async save(url: string, name: string): Promise<DownloadSaveOutcome> {
      let path: string
      try {
        path = await bindings.save(url, name)
      } catch (e) {
        // The window's own words, already stripped of the ticket
        // (internal/downloadsave). A person who asked for a file and got an
        // error has to be told why, not left with a row that never ends.
        return { kind: 'failed', reason: e instanceof Error ? e.message : String(e) }
      }
      // An empty path is a dismissal, exactly as `dialog.openFile` answers
      // one — a result, not a failure.
      if (path === '') return { kind: 'cancelled' }
      return { kind: 'saved', path }
    },
  }
}

/** Show a saved download in the platform's file manager. Rejects with the
 *  platform's own refusal when it cannot; the caller says so. */
export async function revealSavedDownload(
  path: string,
  bindings: NativeDownloadBindings = wailsBindings,
): Promise<void> {
  await bindings.reveal(path)
}
