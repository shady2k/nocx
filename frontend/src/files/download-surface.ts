// The download surface, composed once.
//
// ONE store for the whole app, for the reason `upload-surface.ts` gives:
// a transfer has one state, and two stores subscribed to the same
// notifications would each mint a row for every transfer the other started.
// Keyed on the dispatcher, so the app's one dispatcher means one surface
// and a test that builds its own gets its own — nothing is global.
//
// IT NO LONGER TOASTS A TRANSFER'S OUTCOME, for upload-surface.ts's reason
// and in the same commit (nocx-zlxmm). It used to subscribe to
// files.downloadDone and call showToast itself on a `failed` outcome —
// straight into the overlay, past the notification pipeline, so nothing
// remained afterwards for the notification centre to show.
//
// The backend raises that outcome now, at `settleDownload`, as an attested
// `transfer.finished` carrying the same name and the same reason, and it
// reaches this same `showToast` through `notify.toast`
// (frontend/src/notify/toast-bridge.ts). Keeping the subscription would give
// a person two toasts for one download. The brief for this work named only
// the upload surface; leaving this one would have doubled the download
// instead, which is the same defect wearing the other direction's clothes.
//
// `report` stays, and is not the same fact: it fires where files.download
// was refused or where there is no connection to fetch the bytes over —
// states in which no backend transfer exists to settle at all.

import type { Dispatcher } from '../dispatcher'
import { t } from '../i18n/locale-model'
import { showToast } from '../ui/toast'
import { createDownloadServices, type DownloadServices } from './download-client'
import { createDownloadFlow, type DownloadFlow } from './download-flow'
import {
  createNativeDownloadSaver,
  hasNativeDownloadSaver,
  revealSavedDownload,
} from './download-native'
import { createBrowserDownloadSaver } from './download-save'
import { createDownloadStore, type DownloadStore } from './download-store'

export interface DownloadSurface {
  services: DownloadServices
  store: DownloadStore
  flow: DownloadFlow
}

/** Not exported: `downloadSurfaceFor` is the only way in, because a second
 *  surface for the same dispatcher is the two-stores defect this module
 *  exists to prevent. */
function createDownloadSurface(dispatcher: Dispatcher): DownloadSurface {
  const services = createDownloadServices(dispatcher)
  const store = createDownloadStore({ services })
  const flow = createDownloadFlow({
    services,
    store,
    // WHICH SAVE THIS IS IS A FACT ABOUT THE ENVIRONMENT, decided once,
    // the way `files-view` decides for its own input: a window has the
    // native dialog, a browser has its own download. There is no third
    // answer and no fallback between them.
    saver: hasNativeDownloadSaver() ? createNativeDownloadSaver() : createBrowserDownloadSaver(),
    report: (message, level) => showToast({ message, level }),
    saved: savedDownloadNotice,
  })
  return { services, store, flow }
}

/**
 * Say where a download the desktop saved actually went, and offer to show
 * it (ALX-2710).
 *
 * THE PATH IS THE POINT. "Downloaded" with no destination is the report the
 * browser gives, and in a window with no download shelf it is the report the
 * person complained about. The toast stays up (duration 0) because it is the
 * only place the path is written down: the operations row ends as a finished
 * transfer and carries no destination by design (download-store.ts), and a
 * message that vanished after four seconds would take the path with it.
 *
 * The action is the kit's own `Show in Finder`, the one string the file
 * panel already uses for this, and it reveals rather than opens: showing a
 * file is what the person asked to be able to do, and launching a downloaded
 * executable is a step the product does not take on their behalf.
 */
function savedDownloadNotice(path: string, name: string): void {
  showToast({
    message: t('files.downloadSaved', 'Saved {name} to {path}', { name, path }),
    level: 'success',
    duration: 0,
    actions: [
      {
        label: t('files.showInFinder', 'Show in Finder'),
        onClick: () => {
          void revealSavedDownload(path).catch((e: unknown) => {
            showToast({
              message: t('files.downloadRevealFailed', 'Could not show {path}: {reason}', {
                path,
                reason: e instanceof Error ? e.message : String(e),
              }),
              level: 'danger',
            })
          })
        },
      },
    ],
  })
}

/** One surface per dispatcher, created on first ask. Memoised rather than
 *  global: the app has exactly one dispatcher and therefore exactly one
 *  surface, while a test that makes its own gets its own. */
const surfaces = new WeakMap<Dispatcher, DownloadSurface>()

export function downloadSurfaceFor(dispatcher: Dispatcher): DownloadSurface {
  const existing = surfaces.get(dispatcher)
  if (existing !== undefined) return existing
  const created = createDownloadSurface(dispatcher)
  surfaces.set(dispatcher, created)
  return created
}
