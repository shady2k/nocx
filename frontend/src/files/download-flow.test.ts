// The download gesture, end to end through the seam: mint, record, save.
//
// The failure paths are the point. For every external call the flow makes
// there is a test where that call fails, and the question each answers is
// not "did it go wrong" but "what is now true about the row": a refused
// mint leaves NO row, because a row for a transfer the backend never
// created can never receive a done frame and would sit unfinished for the
// life of the session.
import { describe, expect, it } from 'vitest'

import { createDownloadFlow } from './download-flow'
import { downloadResultFixture, fakeDownloadServices, fakeSaver } from './download-fixtures'
import { createDownloadStore } from './download-store'

function fixture() {
  const services = fakeDownloadServices()
  const store = createDownloadStore({ services })
  const saver = fakeSaver()
  const said: { message: string; level: string }[] = []
  const landed: { path: string; name: string }[] = []
  const flow = createDownloadFlow({
    services,
    store,
    saver,
    report: (message, level) => said.push({ message, level }),
    saved: (path, name) => landed.push({ path, name }),
  })
  return { services, store, saver, flow, said, landed }
}

describe('fetching one file', () => {
  it('names the file and nothing else — no destination crosses the seam', async () => {
    const f = fixture()
    f.services.nextResult.push(downloadResultFixture())
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    // The MACHINE is not on the wire and must not be: it is a label
    // `machine-name.ts` produced for a person, and the backend already
    // knows which host a binding names.
    expect(f.services.downloads).toEqual([{ bindingId: 'b1', path: '/srv/big.iso' }])
  })

  it('records the row from the RESULT, taking the backend`s name and size', async () => {
    // Not the tree's name: the backend measured and named the file on the
    // handle it opened, and a name carried from a row would be the
    // renderer's second opinion about it.
    const f = fixture()
    f.services.nextResult.push(downloadResultFixture({ name: 'measured.iso', size: 4096 }))
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    expect(f.store.transfers()).toHaveLength(1)
    expect(f.store.transfers()[0]).toMatchObject({
      name: 'measured.iso',
      size: 4096,
      sourcePath: '/srv/big.iso',
      phase: 'running',
    })
  })

  it('hands the platform the URL resolved against the socket, exactly once', async () => {
    // The result's url is a PATH on the backend's HTTP surface. Under
    // `dev-web` the page's origin is vite's and the backend is elsewhere,
    // so an unresolved path would fetch from the wrong server. Once,
    // because the ticket is one-shot.
    const f = fixture()
    const ticket = 'b'.repeat(64)
    f.services.nextResult.push(downloadResultFixture({ url: `/download/${ticket}` }))
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    expect(f.saver.saved).toEqual([`http://127.0.0.1:7331/download/${ticket}`])
  })

  it('hands over the backend`s name, so the native dialog opens with it', async () => {
    // The name is the one measured on the open handle, and the save dialog
    // is the first thing that needs one — the browser takes it from
    // Content-Disposition instead, which does not exist yet at this point.
    const f = fixture()
    f.services.nextResult.push(downloadResultFixture({ name: 'measured.iso' }))
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    expect(f.saver.names).toEqual(['measured.iso'])
  })

  it('says nothing on the happy path', async () => {
    // The file appearing in the person's downloads IS the report, exactly
    // as an uploaded file appearing in the destination is. Nothing names a
    // path either: the browser never told this side one.
    const f = fixture()
    f.services.nextResult.push(downloadResultFixture())
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    expect(f.said).toEqual([])
    expect(f.landed).toEqual([])
  })
})

describe('when the window saves it', () => {
  it('names the path the person chose in the dialog', async () => {
    // The path is the whole of what a person asked to be able to see: in a
    // window with no download shelf, "downloaded" and no destination is the
    // report the browser gives and the complaint this work answers.
    const f = fixture()
    f.saver.outcome = { kind: 'saved', path: '/Users/alice/Downloads/big.iso' }
    f.services.nextResult.push(downloadResultFixture({ name: 'big.iso' }))
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    expect(f.landed).toEqual([{ path: '/Users/alice/Downloads/big.iso', name: 'big.iso' }])
    expect(f.said).toEqual([])
    // The save happened, so the transfer is not cancelled behind it.
    expect(f.services.cancels).toEqual([])
  })

  it('a dismissed dialog cancels the transfer instead of leaving it fetching', async () => {
    // Nobody will fetch the ticket, and the row would sit running until the
    // ticket expired. The cancel is quiet and changes no phase: what the
    // row becomes is files.downloadDone's to say.
    const f = fixture()
    f.saver.outcome = { kind: 'cancelled' }
    f.services.nextResult.push(downloadResultFixture({ transferId: 'f'.repeat(32) }))
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    expect(f.services.cancels).toEqual(['f'.repeat(32)])
    expect(f.landed).toEqual([])
    expect(f.store.transfers()[0]).toMatchObject({ phase: 'running' })
    expect(f.said).toEqual([])
  })

  it('a save that failed says why and ends the row rather than waiting', async () => {
    // No bytes are going to be asked for, so the reason is the renderer's
    // to record — and a person who asked for a file and got an error has to
    // be told.
    const f = fixture()
    f.saver.outcome = { kind: 'failed', reason: 'download: the backend answered 410 Gone' }
    f.services.nextResult.push(downloadResultFixture({ name: 'big.iso' }))
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    expect(f.said).toEqual([
      {
        message: 'Could not save big.iso: download: the backend answered 410 Gone',
        level: 'danger',
      },
    ])
    expect(f.store.transfers()[0]).toMatchObject({
      phase: 'failed',
      error: 'big.iso: download: the backend answered 410 Gone',
    })
    expect(f.services.cancels).toHaveLength(1)
    expect(f.landed).toEqual([])
  })
})

describe('when it cannot start', () => {
  it('a refused files.download reports and leaves NO row behind', async () => {
    // A row here would never receive a done frame — nothing was created to
    // send one — so it would sit "running" until the session ended.
    const f = fixture()
    f.services.download = () => Promise.reject(new Error('binding is closed'))
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    expect(f.store.transfers()).toEqual([])
    expect(f.said).toEqual([
      {
        message: 'Could not download /srv/big.iso: binding is closed',
        level: 'danger',
      },
    ])
    expect(f.saver.saved).toEqual([])
  })

  it('never rejects, whatever the seam does', async () => {
    const f = fixture()
    f.services.download = () => Promise.reject(new Error('boom'))
    await expect(
      f.flow.fetch({ bindingId: 'b1', path: '/x', machine: 'alice@srv-01' }),
    ).resolves.toBeUndefined()
  })

  it('with no connection to fetch over, the row FAILS rather than sitting at nothing', async () => {
    // The transfer exists on the backend and its ticket will expire
    // unredeemed. A row left running would be the renderer claiming a
    // download is in progress that it has not even asked for.
    const f = fixture()
    f.services.origin = null
    f.services.nextResult.push(downloadResultFixture({ name: 'big.iso' }))
    await f.flow.fetch({ bindingId: 'b1', path: '/srv/big.iso', machine: 'alice@srv-01' })
    expect(f.saver.saved).toEqual([])
    expect(f.store.transfers()[0]).toMatchObject({ phase: 'failed' })
    expect(f.store.transfers()[0].error).toContain('no connection')
    expect(f.said).toEqual([
      {
        message: 'big.iso: there is no connection to the backend to fetch the bytes over',
        level: 'danger',
      },
    ])
  })
})
