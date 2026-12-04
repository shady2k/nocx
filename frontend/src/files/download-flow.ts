// DownloadFlow — take one file off the machine the active tab is on.
//
// TWO SAVES, ONE SEQUENCE DIFFERENCE, and the difference is the ticket. A
// browser streams the attachment URL itself, so the transfer is minted first
// and the URL handed over (`download-save.ts`). The desktop window cannot: its
// save dialog is a person's decision that may take a minute and the ticket
// lives sixty seconds, so the destination is chosen and prepared BEFORE
// `files.download` mints anything. A dismissed dialog therefore mints no
// ticket, opens no operations row and says nothing.
//
// The desktop path also has an outcome the browser cannot report: whether the
// file was installed. That answer is the ROW's — files.downloadDone describes
// the bytes leaving the coordinator, and a row that ended there would say
// "finished" while a red toast said the save failed.
//
// WHY THE CODES ARE A TABLE. Every refusal reaches here as a catalogue code
// from the window (download-native.ts), never as a Go sentence: the wording of
// a message is the renderer's, and a Go string compared against a literal in
// this file would be an unwritten contract with a message.
import { t } from '../i18n/locale-model'
import type { ToastLevel } from '../ui/toast'
import type { DownloadServices } from './download-client'
import type { NativeDownloadSaver } from './download-native'
import type { BrowserDownloadSaver } from './download-save'
import type { DownloadStore } from './download-store'

interface DownloadTarget {
  bindingId: string
  path: string
  /** The row's file name. It is only the save dialog's suggestion — the name
   *  the file actually lands under is measured by the backend — and it is
   *  never a path. */
  name: string
  machine: string
}

export interface DownloadFlow {
  fetch(target: DownloadTarget): Promise<void>
}

export interface DownloadFlowDeps {
  services: DownloadServices
  store: DownloadStore
  saver: BrowserDownloadSaver | NativeDownloadSaver
  /** Property-typed rather than method-typed: the flow destructures its
   *  dependencies once, and a method reference torn off its object is the
   *  `this` bug @typescript-eslint/unbound-method exists to refuse. */
  report: (message: string, level: ToastLevel) => void
  saved: (path: string, name: string, durabilityWarning: boolean) => void
}

/** One message per code a window can answer with, and `transfer-failed` for
 *  everything else — including a binding that rejected, which means the
 *  window answered nothing at all rather than naming a case. */
const SAVE_REASONS: Readonly<Record<string, [key: string, fallback: string]>> = {
  'name-taken': [
    'files.downloadNameTaken',
    'The chosen name is already in use in this folder. Choose another name.',
  ],
  'destination-unavailable': [
    'files.downloadDestinationUnavailable',
    'The save destination is unavailable.',
  ],
  'coordinator-unavailable': [
    'files.downloadCoordinatorUnavailable',
    'The connection to the backend is unavailable.',
  ],
  'transfer-failed': ['files.downloadTransferFailed', 'The download did not complete.'],
}

function reasonMessage(code: string): string {
  const entry = SAVE_REASONS[code] ?? SAVE_REASONS['transfer-failed']
  return t(entry[0], entry[1])
}

function couldNotSave(name: string, code: string, reason = reasonMessage(code)): string {
  if (code === 'name-taken') return reason
  return t('files.downloadSaveFailed', 'Could not save {name}: {reason}', { name, reason })
}

/** A mint that was refused. Nothing was transferred, so there is no save to
 *  report and no row to fail — a row for a transfer the backend never created
 *  would sit unfinished for the life of the session. */
function couldNotDownload(path: string, error: unknown): string {
  return t('files.downloadFailed', 'Could not download {path}: {reason}', {
    path,
    reason: error instanceof Error ? error.message : String(error),
  })
}

export function createDownloadFlow(deps: DownloadFlowDeps): DownloadFlow {
  const { services, store, saver, report, saved } = deps

  async function fetchBrowser(
    target: DownloadTarget,
    browser: BrowserDownloadSaver,
  ): Promise<void> {
    let result
    try {
      result = await services.download({ bindingId: target.bindingId, path: target.path })
    } catch (e) {
      report(couldNotDownload(target.path, e), 'danger')
      return
    }
    store.begin({
      transferId: result.transferId,
      name: result.name,
      sourcePath: target.path,
      machine: target.machine,
      size: result.size,
    })
    const url = services.resolveUrl(result.url)
    if (url === null) {
      const why = `${result.name}: there is no connection to the backend to fetch the bytes over`
      store.failLocally(result.transferId, why)
      report(why, 'danger')
      return
    }
    // Exactly once. The ticket is one-shot: a retry would be a 410, which
    // would report a failure for a file that may already be on the disk.
    browser.save(url)
  }

  async function fetchNative(target: DownloadTarget, native: NativeDownloadSaver): Promise<void> {
    let destination
    try {
      destination = await native.choose(target.name)
    } catch {
      report(couldNotSave(target.name, 'destination-unavailable'), 'danger')
      return
    }
    if (destination.id === '') {
      // Both empty is a dismissed dialog — a decision, and the whole point of
      // asking before minting: nothing was transferred and nothing is said.
      if (destination.reason !== '') {
        report(couldNotSave(target.name, destination.reason), 'danger')
      }
      return
    }

    // Drop before asking the window to cancel: an in-flight binding call may
    // not yet have consumed the destination, and a drop revokes it in either
    // order.
    let dropping: Promise<void> | undefined
    const drop = () => (dropping ??= native.drop(destination.id).catch(() => {}))
    try {
      let result
      try {
        result = await services.download({
          bindingId: target.bindingId,
          path: target.path,
          save: 'native',
        })
      } catch (e) {
        // The mint was refused, which is not a save that failed: nothing was
        // fetched, and the prepared destination is dropped below, unused.
        report(couldNotDownload(target.path, e), 'danger')
        return
      }
      const { transferId, name } = result
      store.begin({
        transferId,
        name,
        sourcePath: target.path,
        machine: target.machine,
        size: result.size,
        // Cancel reaches both halves. The window's is first because it is the
        // one holding the ticket; the coordinator's stops the body.
        cancelNative: () => {
          void drop()
            .then(() => native.cancel(transferId))
            .catch(() => {})
        },
      })
      let outcome
      try {
        outcome = await native.save(destination.id, transferId, result.ticket)
      } catch {
        // The window answered nothing at all, so nothing is known about the
        // file: the row says it failed, in the catalogue's own words.
        const reason = reasonMessage('transfer-failed')
        store.settleNative(transferId, 'failed', reason)
        report(couldNotSave(name, 'transfer-failed', reason), 'danger')
        void services.cancel(transferId).catch(() => {})
        return
      }
      switch (outcome.outcome) {
        case 'saved':
          // Installation is the commit point: it wins even if a cancel raced
          // it, because the file IS on the disk and a cancel cannot recall it.
          store.settleNative(transferId, 'written')
          saved(outcome.path, name, outcome.warning === 'durability')
          return
        case 'cancelled':
          // The person's own cancel, or the window's refusal to carry on. The
          // server transfer is already being stopped by `store.cancel`; this
          // records the answer without a red toast.
          store.settleNative(transferId, 'cancelled')
          return
        default: {
          const reason = reasonMessage(outcome.reason)
          store.settleNative(transferId, 'failed', reason)
          report(couldNotSave(name, outcome.reason, reason), 'danger')
          void services.cancel(transferId).catch(() => {})
          return
        }
      }
    } finally {
      await drop()
    }
  }

  return {
    fetch: (target) =>
      saver.kind === 'native' ? fetchNative(target, saver) : fetchBrowser(target, saver),
  }
}
