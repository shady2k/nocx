// The desktop saver: the window chooses a destination, streams the ticket into
// it and answers what became of the file (nocx-9le.8.4, ALX-2710).
//
// WHY THIS IS NOT THE BROWSER'S ANCHOR. In the packaged webview a click on an
// `<a download>` saves nothing the person can find and says nothing about
// where it went — the browser's download shelf does not exist here. The window
// does what a browser would: asks for a destination with the native save
// dialog and streams the body there (downloadsave.go), so the renderer never
// touches the bytes and never names a path.
//
// WHY THE OUTCOME IS A VALUE AND NOT A REJECTION. A window that could not save
// — the name is taken, the body stopped — has answered the question, and the
// person has to be told which case it is. A rejected promise would carry a Go
// sentence and the renderer would read it, which makes the wording of a
// message part of the contract. Each call answers a closed set of outcomes,
// and the codes in them are catalogue keys (download-flow.ts owns the table).
//
// THE RENDERER STILL DECIDES NOTHING (AD-3). Whether a download may be offered
// for this tab is `download-eligibility.ts`'s; whether the address, the ticket
// and the directory are sound is the window's own gate
// (internal/downloadsave). This module only binds and maps.

import type {
  DownloadDestination,
  DownloadSaved,
} from '../../bindings/github.com/shady2k/nocx/models'
import {
  HostCancelDownloadSave,
  HostChooseDownloadDestination,
  HostDropDownloadDestination,
  HostRevealPath,
  HostSaveDownload,
} from '../../bindings/github.com/shady2k/nocx/wailsapp'
import { bindingReachable } from '../wails-runtime'

/** The native effects one saved download needs, as a seam. The default binds
 *  the generated Wails bindings; a test binds doubles and needs no runtime. */
export interface NativeDownloadBindings {
  /** Ask for a place to save, and prepare it. An empty id is a dismissal. */
  choose(name: string): Promise<DownloadDestination>
  /** Stream the ticket into the prepared destination. */
  save(destinationId: string, transferId: string, ticket: string): Promise<DownloadSaved>
  /** Stop a running save: the stream and the install, not the server's
   *  transfer — that one is files.downloadCancel's. */
  cancel(transferId: string): Promise<void>
  /** Revoke a destination nobody will use. */
  drop(destinationId: string): Promise<void>
  /** Show a saved file in the platform's file manager. */
  reveal(path: string): Promise<void>
}

const wailsBindings: NativeDownloadBindings = {
  choose: (name) => HostChooseDownloadDestination(name),
  save: (destinationId, transferId, ticket) => HostSaveDownload(destinationId, transferId, ticket),
  cancel: (transferId) => HostCancelDownloadSave(transferId),
  drop: (destinationId) => HostDropDownloadDestination(destinationId),
  reveal: (path) => HostRevealPath(path),
}

/** A window's download saver, over the generated bindings by default. */
export interface NativeDownloadSaver {
  kind: 'native'
  choose(name: string): Promise<DownloadDestination>
  save(destinationId: string, transferId: string, ticket: string): Promise<DownloadSaved>
  cancel(transferId: string): Promise<void>
  drop(destinationId: string): Promise<void>
}

/** Does this window have the native save at all? False in a plain browser and
 *  under `dev-web`, where the browser saver is the honest answer rather than a
 *  second path. */
export function hasNativeDownloadSaver(): boolean {
  return bindingReachable('main.WailsApp.HostChooseDownloadDestination')
}

export function createNativeDownloadSaver(
  bindings: NativeDownloadBindings = wailsBindings,
): NativeDownloadSaver {
  return {
    kind: 'native',
    choose: (name) => bindings.choose(name),
    save: (destinationId, transferId, ticket) => bindings.save(destinationId, transferId, ticket),
    cancel: (transferId) => bindings.cancel(transferId),
    drop: (destinationId) => bindings.drop(destinationId),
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
