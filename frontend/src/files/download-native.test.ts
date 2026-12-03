// The desktop saver: what the window answers, and what each answer means.
//
// The window is the only implementation that can report an outcome, so these
// are the cases that decide what a person is told and whether a transfer is
// left waiting for a fetch that will never come. Nothing here needs a Wails
// runtime: the bindings are the seam, and a test binds doubles.
import { describe, expect, it, vi } from 'vitest'

import { createNativeDownloadSaver, revealSavedDownload } from './download-native'

function bindings(save: (url: string, name: string) => Promise<string>) {
  return {
    save: vi.fn(save),
    reveal: vi.fn(() => Promise.resolve()),
  }
}

describe('the window saving a download', () => {
  it('answers the path the person chose, and hands over URL and name unchanged', async () => {
    // The name is the dialog's suggestion and the URL is a one-shot ticket.
    // The saver interprets neither: the window's own gate refuses a name
    // that names no file and a URL that is not http(s).
    const b = bindings(() => Promise.resolve('/Users/alice/Downloads/big.iso'))
    const outcome = await createNativeDownloadSaver(b).save(
      'http://127.0.0.1:7331/download/abc',
      'big.iso',
    )
    expect(b.save).toHaveBeenCalledWith('http://127.0.0.1:7331/download/abc', 'big.iso')
    expect(outcome).toEqual({ kind: 'saved', path: '/Users/alice/Downloads/big.iso' })
  })

  it('an empty path is a dismissal, not a failure', async () => {
    // The same reading dialog.openFile has always had: the dialog was
    // closed, and nothing went wrong.
    const b = bindings(() => Promise.resolve(''))
    await expect(
      createNativeDownloadSaver(b).save('http://x/download/abc', 'a.txt'),
    ).resolves.toEqual({ kind: 'cancelled' })
  })

  it('a refusal becomes a reason a person can read, never a rejection', async () => {
    // The flow is documented never to reject, and the window's error
    // already carries no ticket (internal/downloadsave strips it).
    const b = bindings(() => Promise.reject(new Error('download: a 410 is not a file')))
    await expect(
      createNativeDownloadSaver(b).save('http://x/download/abc', 'a.txt'),
    ).resolves.toEqual({ kind: 'failed', reason: 'download: a 410 is not a file' })
  })

  it('a non-Error refusal still says something', async () => {
    // A binding is free to reject with a value that is not an Error, and
    // the saver still has to say something a person can read.
    // eslint-disable-next-line @typescript-eslint/prefer-promise-reject-errors
    const b = bindings(() => Promise.reject('dialog exploded'))
    await expect(
      createNativeDownloadSaver(b).save('http://x/download/abc', 'a.txt'),
    ).resolves.toEqual({ kind: 'failed', reason: 'dialog exploded' })
  })
})

describe('showing where the file went', () => {
  it('reveals exactly the saved path', async () => {
    const b = bindings(() => Promise.resolve(''))
    await revealSavedDownload('/Users/alice/Downloads/big.iso', b)
    expect(b.reveal).toHaveBeenCalledWith('/Users/alice/Downloads/big.iso')
  })

  it('propagates the platform`s refusal so the caller can say it', async () => {
    const b = {
      save: vi.fn(() => Promise.resolve('')),
      reveal: vi.fn(() => Promise.reject(new Error('no xdg-open on PATH'))),
    }
    await expect(revealSavedDownload('/tmp/big.iso', b)).rejects.toThrow('no xdg-open')
  })
})
