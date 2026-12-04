// One download surface per dispatcher. The coordinator reports browser
// outcomes through its notification pipeline; desktop saves report locally.

import type { Dispatcher } from '../dispatcher'
import { t } from '../i18n/locale-model'
import { currentPlatform } from '../platform'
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
  const native = hasNativeDownloadSaver()
  const store = createDownloadStore({ services, native })
  const flow = createDownloadFlow({
    services,
    store,
    saver: native ? createNativeDownloadSaver() : createBrowserDownloadSaver(),
    report: (message, level) => showToast({ message, level }),
    saved: savedDownloadNotice,
  })
  return { services, store, flow }
}

function savedDownloadNotice(path: string, name: string, durabilityWarning: boolean): void {
  showToast({
    message: durabilityWarning
      ? t(
          'files.downloadSavedDurabilityWarning',
          'Saved {name} to {path}, but could not confirm the save was durable.',
          { name, path },
        )
      : t('files.downloadSaved', 'Saved {name} to {path}', { name, path }),
    level: 'success',
    duration: 0,
    actions: [
      {
        label:
          currentPlatform() === 'darwin'
            ? t('files.showInFinder', 'Show in Finder')
            : t('files.downloadOpenFolder', 'Open folder'),
        onClick: () => {
          void revealSavedDownload(path).catch(() => {
            showToast({
              message: t('files.downloadRevealFailed', 'Could not show {path}', { path }),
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
