// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Dispatcher } from '../dispatcher'
import { setActiveLocale } from '../i18n/locale-model'
import { currentPlatform } from '../platform'
import { clearToasts, toasts } from '../ui/toast'
import { downloadResultFixture } from './download-fixtures'
import { downloadOperations } from './download-operations'
import { downloadSurfaceFor } from './download-surface'

// The desktop save, from the gesture to the row and the toast. The window is
// the only party that knows whether a file landed, so these are the cases that
// decide what a person is told and what the operations row says — and the
// window's answers are OUTCOMES, not rejections: a save that could not be made
// is the answer to the question, and the row has to draw it.
const native = vi.hoisted(() => ({
  HostChooseDownloadDestination: vi.fn<(name: string) => Promise<unknown>>(),
  HostSaveDownload:
    vi.fn<(destinationId: string, transferId: string, ticket: string) => Promise<unknown>>(),
  HostCancelDownloadSave: vi.fn<(transferId: string) => Promise<void>>(),
  HostDropDownloadDestination: vi.fn<(destinationId: string) => Promise<void>>(),
  HostRevealPath: vi.fn<(path: string) => Promise<void>>(),
}))
vi.mock('../../bindings/github.com/shady2k/nocx/wailsapp', () => native)
vi.mock('../wails-runtime', () => ({ bindingReachable: () => true }))
vi.mock('../platform', () => ({ currentPlatform: vi.fn() }))

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((done, fail) => {
    resolve = done
    reject = fail
  })
  return { promise, resolve, reject }
}

const destination = { id: 'destination', reason: '' }
const target = { bindingId: 'b1', path: '/srv/tree.iso', name: 'tree.iso', machine: 'alice@srv-01' }
const result = downloadResultFixture({ name: 'measured.iso' })
const path = '/Users/alice/Downloads/chosen.iso'
const saved = { outcome: 'saved', path, reason: '', warning: '' }

function fixture() {
  const handlers = new Map<string, (p: unknown) => void>()
  const call = vi.fn((): Promise<unknown> => Promise.resolve(result))
  const dispatcher = {
    socket: null,
    call,
    subscribe(method: string, handler: (p: unknown) => void) {
      handlers.set(method, handler)
      return () => handlers.delete(method)
    },
  } as unknown as Dispatcher
  const surface = downloadSurfaceFor(dispatcher)
  return {
    ...surface,
    call,
    fetch: () => surface.flow.fetch(target),
    done(outcome: 'sent' | 'cancelled' | 'failed' = 'sent') {
      handlers.get('files.downloadDone')?.({
        transferId: result.transferId,
        name: result.name,
        bytes: result.size,
        total: result.size,
        outcome,
      })
    },
    operations: downloadOperations(surface.store),
  }
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(currentPlatform).mockReturnValue('darwin')
  native.HostChooseDownloadDestination.mockResolvedValue(destination)
  native.HostSaveDownload.mockResolvedValue(saved)
  native.HostCancelDownloadSave.mockResolvedValue(undefined)
  native.HostDropDownloadDestination.mockResolvedValue(undefined)
  native.HostRevealPath.mockResolvedValue(undefined)
})

afterEach(() => {
  clearToasts()
  setActiveLocale('en')
  vi.useRealTimers()
})

it('holds the dialog beyond the ticket TTL without minting, then saves using an opaque destination and ticket', async () => {
  vi.useFakeTimers()
  const dialog = deferred<unknown>()
  native.HostChooseDownloadDestination.mockReturnValueOnce(dialog.promise)
  const f = fixture()
  const fetching = f.fetch()
  expect(native.HostChooseDownloadDestination).toHaveBeenCalledWith('tree.iso')
  // The coordinator expires an unclaimed ticket after 60 seconds.
  await vi.advanceTimersByTimeAsync(61_000)
  expect(f.call).not.toHaveBeenCalled()
  expect(f.operations()).toEqual([])
  expect(toasts()).toEqual([])
  dialog.resolve(destination)
  await fetching
  expect(f.call.mock.calls).toEqual([
    ['files.download', { bindingId: 'b1', path: '/srv/tree.iso', save: 'native' }],
  ])
  expect(native.HostSaveDownload).toHaveBeenCalledExactlyOnceWith(
    'destination',
    result.transferId,
    result.ticket,
  )
  expect(native.HostDropDownloadDestination).toHaveBeenCalledExactlyOnceWith('destination')
})

it('does not create a row, call the server, save, or notify on dialog dismissal', async () => {
  // A dismissed dialog is a decision. Minting a ticket nothing will redeem
  // would leave a row waiting for a transfer that is already doomed.
  native.HostChooseDownloadDestination.mockResolvedValueOnce({ id: '', reason: '' })
  const f = fixture()
  await f.fetch()
  expect(f.operations()).toEqual([])
  expect(f.call).not.toHaveBeenCalled()
  expect(native.HostSaveDownload).not.toHaveBeenCalled()
  expect(native.HostDropDownloadDestination).not.toHaveBeenCalled()
  expect(toasts()).toEqual([])
})

it('says why a chosen place could not be prepared, before any transfer exists', async () => {
  native.HostChooseDownloadDestination.mockResolvedValueOnce({
    id: '',
    reason: 'destination-unavailable',
  })
  const f = fixture()
  await f.fetch()
  expect(f.call).not.toHaveBeenCalled()
  expect(f.operations()).toEqual([])
  expect(toasts()).toHaveLength(1)
  expect(toasts()[0]).toMatchObject({
    level: 'danger',
    message: 'Could not save tree.iso: The save destination is unavailable.',
  })
})

it.each([
  ['en', 'The chosen name is already in use in this folder. Choose another name.'],
  ['ru', 'Выбранное имя уже занято в этой папке. Выберите другое имя.'],
] as const)(
  'reports a taken destination once in %s without naming the source file',
  async (locale, message) => {
    setActiveLocale(locale)
    native.HostChooseDownloadDestination.mockResolvedValueOnce({ id: '', reason: 'name-taken' })
    const f = fixture()
    await f.flow.fetch({ ...target, name: 'acceptance.txt', path: '/srv/acceptance.txt' })

    expect(f.call).not.toHaveBeenCalled()
    expect(f.operations()).toEqual([])
    expect(native.HostSaveDownload).not.toHaveBeenCalled()
    expect(toasts()).toHaveLength(1)
    expect(toasts()[0]).toMatchObject({ level: 'danger', message })
  },
)

it('drops the reserved destination if mint is refused, without starting a row', async () => {
  // No transfer exists, so a row would sit unfinished for the life of the
  // session — and the refusal is the coordinator's, not a failed save.
  const f = fixture()
  f.call.mockRejectedValueOnce(new Error('raw server diagnostic'))
  await f.fetch()
  expect(native.HostDropDownloadDestination).toHaveBeenCalledExactlyOnceWith('destination')
  expect(native.HostSaveDownload).not.toHaveBeenCalled()
  expect(f.operations()).toEqual([])
  expect(toasts()).toHaveLength(1)
  expect(toasts()[0]).toMatchObject({
    level: 'danger',
    message: 'Could not download /srv/tree.iso: raw server diagnostic',
  })
})

describe.each(['coordinator first', 'window first'] as const)('%s', (order) => {
  it('reports exactly one installed file, and reveals the chosen path', async () => {
    // Both orders occur in the field: the coordinator settles when its last
    // byte is written and the window when the install returns, and neither
    // waits for the other.
    const save = deferred<unknown>()
    native.HostSaveDownload.mockReturnValueOnce(save.promise)
    const f = fixture()
    const fetching = f.fetch()
    await vi.waitFor(() => expect(native.HostSaveDownload).toHaveBeenCalled())
    if (order === 'coordinator first') {
      f.done()
      expect(f.operations()[0]).toMatchObject({ phase: 'running', done: result.size })
      expect(toasts()).toEqual([])
    }
    save.resolve(saved)
    await fetching
    if (order === 'window first') f.done('cancelled')
    expect(f.operations()[0]).toMatchObject({ phase: 'written', cancel: null })
    expect(toasts()).toHaveLength(1)
    expect(toasts()[0]).toMatchObject({
      level: 'success',
      duration: 0,
      message: `Saved measured.iso to ${path}`,
    })
    expect(toasts()[0].actions?.[0]?.label).toBe('Show in Finder')
    toasts()[0].actions?.[0]?.onClick()
    expect(native.HostRevealPath).toHaveBeenCalledExactlyOnceWith(path)
  })
})

it('does not adopt replayed coordinator outcomes into a new desktop window', () => {
  // The row would wait for a local result that died with the previous page.
  const f = fixture()
  f.done()
  expect(f.operations()).toEqual([])
  expect(toasts()).toEqual([])
})

it('keeps the saved path and reveal action on a durability warning, using the Linux label', async () => {
  vi.mocked(currentPlatform).mockReturnValue('linux')
  native.HostSaveDownload.mockResolvedValueOnce({ ...saved, warning: 'durability' })
  const f = fixture()
  await f.fetch()
  expect(f.operations()[0].phase).toBe('written')
  expect(toasts()).toHaveLength(1)
  expect(toasts()[0]).toMatchObject({ level: 'success', duration: 0 })
  expect(toasts()[0].message).toContain(path)
  expect(toasts()[0].actions?.[0]?.label).toBe('Open folder')
  toasts()[0].actions?.[0]?.onClick()
  expect(native.HostRevealPath).toHaveBeenCalledExactlyOnceWith(path)
})

it('cancels both the native save and coordinator transfer from the operations row without a failure toast', async () => {
  const save = deferred<unknown>()
  native.HostSaveDownload.mockReturnValueOnce(save.promise)
  const f = fixture()
  const fetching = f.fetch()
  await vi.waitFor(() => expect(native.HostSaveDownload).toHaveBeenCalled())
  f.done()
  const cancel = f.operations()[0].cancel
  expect(cancel).not.toBeNull()
  cancel?.()
  expect(f.call).toHaveBeenCalledWith('files.downloadCancel', { transferId: result.transferId })
  expect(native.HostDropDownloadDestination).toHaveBeenCalledExactlyOnceWith('destination')
  await vi.waitFor(() =>
    expect(native.HostCancelDownloadSave).toHaveBeenCalledExactlyOnceWith(result.transferId),
  )
  save.resolve({ outcome: 'cancelled', path: '', reason: 'cancelled', warning: '' })
  await fetching
  expect(f.operations()[0]).toMatchObject({ phase: 'cancelled', cancel: null, error: null })
  expect(toasts()).toEqual([])
})

it('keeps a completed install when cancellation races the save result', async () => {
  const save = deferred<unknown>()
  native.HostSaveDownload.mockReturnValueOnce(save.promise)
  const f = fixture()
  const fetching = f.fetch()
  await vi.waitFor(() => expect(native.HostSaveDownload).toHaveBeenCalled())
  f.operations()[0].cancel?.()
  f.done('cancelled')
  save.resolve(saved)
  await fetching
  expect(f.operations()[0]).toMatchObject({ phase: 'written', cancel: null })
  expect(toasts()).toHaveLength(1)
  expect(toasts()[0]).toMatchObject({ level: 'success', message: `Saved measured.iso to ${path}` })
})

it('reports one localized failure without retry, even after the coordinator sent all bytes', async () => {
  setActiveLocale('ru')
  const save = deferred<unknown>()
  native.HostSaveDownload.mockReturnValueOnce(save.promise)
  const f = fixture()
  const fetching = f.fetch()
  await vi.waitFor(() => expect(native.HostSaveDownload).toHaveBeenCalled())
  f.done()
  save.resolve({ outcome: 'failed', path: '', reason: 'name-taken', warning: '' })
  await fetching
  f.done('cancelled')
  expect(f.operations()[0]).toMatchObject({
    phase: 'failed',
    error: 'Выбранное имя уже занято в этой папке. Выберите другое имя.',
  })
  expect(toasts()).toHaveLength(1)
  expect(toasts()[0]).toMatchObject({
    level: 'danger',
    message: 'Выбранное имя уже занято в этой папке. Выберите другое имя.',
  })
  expect(toasts()[0].actions).toBeUndefined()
  expect(native.HostSaveDownload).toHaveBeenCalledTimes(1)
})

it('says the download did not complete when the window answers nothing at all', async () => {
  // A rejected binding means the window is gone: nothing is known about the
  // file, so the row says it failed rather than inventing a reason.
  native.HostSaveDownload.mockRejectedValueOnce(new Error('window closed'))
  const f = fixture()
  await f.fetch()
  expect(f.operations()[0]).toMatchObject({
    phase: 'failed',
    error: 'The download did not complete.',
  })
  expect(toasts()).toHaveLength(1)
  expect(toasts()[0]).toMatchObject({
    level: 'danger',
    message: 'Could not save measured.iso: The download did not complete.',
  })
})
