import { createNativeDownloadSaver, hasNativeDownloadSaver } from '../files/download-native'
import type { ServerpanelDownload } from '../generated/serverpanel.download'

export type PanelDownloadOutcome = 'saved' | 'cancelled' | 'failed'

type PanelDownloadAction = 'reserve' | 'save' | 'drop'

export function panelDownloadTicket(
  event: MessageEvent,
  frame: HTMLIFrameElement,
  origin: string,
): string | undefined {
  if (!frame.contentWindow || event.source !== frame.contentWindow || event.origin !== origin) {
    return undefined
  }
  const data: unknown = event.data
  if (
    typeof data !== 'object' ||
    data === null ||
    Object.keys(data).length !== 2 ||
    !('type' in data) ||
    data.type !== 'davish.panel.save-download' ||
    !('ticket' in data) ||
    typeof data.ticket !== 'string' ||
    !/^[0-9a-f]{64}$/.test(data.ticket)
  )
    return undefined
  return data.ticket
}

export async function savePreparedPanelDownload(
  request: (action: PanelDownloadAction) => Promise<ServerpanelDownload>,
  signal: AbortSignal,
  cancelTransfer: (transferId: string) => Promise<unknown>,
): Promise<PanelDownloadOutcome> {
  if (signal.aborted) return 'cancelled'
  if (!hasNativeDownloadSaver()) return 'failed'
  const saver = createNativeDownloadSaver()
  let reserved = false
  let destinationId = ''
  let transferId = ''
  const cancel = async () => {
    if (!transferId) return
    const id = transferId
    transferId = ''
    // The native cancel stops the local writer. The coordinator must also
    // release the source, including when no writer has claimed it yet.
    await Promise.allSettled([saver.cancel(id), cancelTransfer(id)])
  }
  const onAbort = () => {
    void cancel()
  }
  signal.addEventListener('abort', onAbort, { once: true })
  try {
    const { name } = await request('reserve')
    reserved = true
    if (signal.aborted) return 'cancelled'
    const destination = await saver.choose(name)
    destinationId = destination.id
    if (signal.aborted) return 'cancelled'
    if (!destinationId) return destination.reason ? 'failed' : 'cancelled'

    const transfer = await request('save')
    reserved = false
    transferId = transfer.transferId
    if (signal.aborted) {
      await cancel()
      return 'cancelled'
    }
    const result = await saver.save(destinationId, transferId, transfer.ticket)
    destinationId = ''
    if (result.outcome === 'saved' || result.outcome === 'cancelled') return result.outcome
    return 'failed'
  } catch {
    return 'failed'
  } finally {
    signal.removeEventListener('abort', onAbort)
    if (destinationId) await saver.drop(destinationId).catch(() => {})
    if (reserved) await request('drop').catch(() => {})
  }
}
