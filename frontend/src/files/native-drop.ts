import { Events } from '@wailsio/runtime'
import { t } from '../i18n/locale-model'
import { showToast } from '../ui/toast'
import { answerNativeFileDrop } from '../wails-runtime'

/** The native side supplies a window-local gesture and coordinates, with its
 * file paths held in Go. The page can answer only with a hit-test result. */
export function installNativeFileDrop(): void {
  const desktopWindow = window as Window & {
    wailsNativeFileDrop?: (gesture: string, x: number, y: number) => void
  }
  desktopWindow.wailsNativeFileDrop = (gesture, x, y) => {
    const { fileDropTarget, sessionId } =
      document.elementFromPoint(x, y)?.closest<HTMLElement>('[data-file-drop-target]')?.dataset ??
      {}
    const target = fileDropTarget && sessionId ? `${fileDropTarget}:${sessionId}` : ''
    answerNativeFileDrop(gesture, target)
  }
  Events.On('nocx:native-drop-refused', (event) => {
    const partial = event.data === true
    showToast({
      level: partial ? 'warning' : 'danger',
      message: partial
        ? t('files.nativeDrop.partial', 'Some dropped files could not be used.')
        : t('files.nativeDrop.refused', 'Could not use the dropped files.'),
    })
  })
}
