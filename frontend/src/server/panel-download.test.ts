// @vitest-environment jsdom
import { describe, expect, it, vi } from 'vitest'
import { createNativeDownloadSaver } from '../files/download-native'
import type { ServerpanelDownload } from '../generated/serverpanel.download'
import { panelDownloadTicket, savePreparedPanelDownload } from './panel-download'

vi.mock('../files/download-native', () => ({
  createNativeDownloadSaver: vi.fn(),
  hasNativeDownloadSaver: () => true,
}))

describe('the Files iframe download message', () => {
  it('accepts only its current frame, exact origin and a ticket without extra data', () => {
    const frame = document.createElement('iframe')
    const other = document.createElement('iframe')
    document.body.append(frame, other)
    try {
      const origin = 'http://127.0.0.1:45121'
      const data = { type: 'davish.panel.save-download', ticket: 'a'.repeat(64) }
      const check = (overrides: MessageEventInit) =>
        panelDownloadTicket(
          new MessageEvent('message', { source: frame.contentWindow, origin, data, ...overrides }),
          frame,
          origin,
        )
      expect(check({})).toEqual(data.ticket)
      expect(check({ source: other.contentWindow })).toBeUndefined()
      expect(check({ origin: 'http://127.0.0.1:45122' })).toBeUndefined()
      expect(check({ data: { ...data, path: '/chosen-by-frame' } })).toBeUndefined()
      expect(check({ data: { ...data, ticket: 'bad' } })).toBeUndefined()
    } finally {
      frame.remove()
      other.remove()
    }
  })
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

describe('the panel save cancellation', () => {
  function setup() {
    const controller = new AbortController()
    const transfer = deferred<ServerpanelDownload>()
    const saveRequested = deferred<void>()
    const running = new Set<string>()
    const result = { name: 'payload.bin', transferId: 'transfer-id', ticket: 'save-ticket' }
    const request = vi.fn((action: 'reserve' | 'save' | 'drop') => {
      if (action !== 'save') return Promise.resolve({ ...result, transferId: '', ticket: '' })
      saveRequested.resolve()
      return transfer.promise
    })
    const cancelTransfer = vi.fn((id: string) => {
      running.delete(id)
      return Promise.resolve()
    })
    const saver = {
      kind: 'native' as const,
      choose: vi.fn().mockResolvedValue({ id: 'destination-id', reason: '' }),
      cancel: vi.fn().mockResolvedValue(undefined),
      save: vi.fn(),
      drop: vi.fn().mockResolvedValue(undefined),
    }
    vi.mocked(createNativeDownloadSaver).mockReturnValue(saver)
    return { controller, transfer, saveRequested, result, request, cancelTransfer, saver, running }
  }

  it('cancels a transfer when abort wins the race with the save reply', async () => {
    const f = setup()
    const saving = savePreparedPanelDownload(f.request, f.controller.signal, f.cancelTransfer)
    await f.saveRequested.promise
    f.running.add(f.result.transferId)
    f.controller.abort()
    f.transfer.resolve(f.result)

    expect(await saving).toBe('cancelled')
    expect(f.saver.cancel).toHaveBeenCalledExactlyOnceWith(f.result.transferId)
    expect(f.cancelTransfer).toHaveBeenCalledExactlyOnceWith(f.result.transferId)
    expect(f.running.size).toBe(0)
    expect(f.saver.save).not.toHaveBeenCalled()
    expect(f.saver.drop).toHaveBeenCalledExactlyOnceWith('destination-id')
    expect(f.request.mock.calls).toEqual([['reserve'], ['save']])
  })

  it('does not reserve or cancel a transfer when already aborted', async () => {
    const f = setup()
    f.controller.abort()

    expect(await savePreparedPanelDownload(f.request, f.controller.signal, f.cancelTransfer)).toBe(
      'cancelled',
    )
    expect(f.request).not.toHaveBeenCalled()
    expect(f.saver.cancel).not.toHaveBeenCalled()
    expect(f.cancelTransfer).not.toHaveBeenCalled()
  })
})
