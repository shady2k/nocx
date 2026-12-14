import { expect, it, vi } from 'vitest'
import { answerPanelSnippets } from './panel-snippets'

it('accepts edits only from the current frame and forwards only library fields', async () => {
  const child = { postMessage: vi.fn() }
  const frame = { contentWindow: child } as unknown as HTMLIFrameElement
  const origin = 'http://127.0.0.1:41234'
  const edit = {
    type: 'davish.panel.snippets-update',
    request: 1,
    id: 'a',
    title: 'Renamed',
    body: 'ls',
  }
  const source = child as unknown as Window
  const library = {
    list: vi.fn(),
    update: vi.fn().mockResolvedValue({ id: 'a', title: 'Renamed', body: 'ls' }),
  }
  for (const event of [
    { source, origin: 'http://127.0.0.1:41235', data: edit } as MessageEvent,
    { origin, data: edit } as MessageEvent,
    { source, origin, data: { ...edit, alias: '' } } as MessageEvent,
  ]) {
    await answerPanelSnippets(event, frame, origin, library, () => true)
  }
  expect(library.update).not.toHaveBeenCalled()

  await answerPanelSnippets(
    { source, origin, data: edit } as MessageEvent,
    frame,
    origin,
    library,
    () => true,
  )
  expect(library.update).toHaveBeenCalledExactlyOnceWith('a', 'Renamed', 'ls')
  expect(child.postMessage).toHaveBeenCalledWith(
    {
      type: 'davish.panel.snippets-result',
      request: 1,
      value: { id: 'a', title: 'Renamed', body: 'ls' },
    },
    origin,
  )
})

it('keeps late responses from reaching a retired frame', async () => {
  const child = { postMessage: vi.fn() }
  const frame = { contentWindow: child } as unknown as HTMLIFrameElement
  const origin = 'http://127.0.0.1:41234'
  const event = {
    source: child as unknown as Window,
    origin,
    data: { type: 'davish.panel.snippets-list', request: 2 },
  } as MessageEvent
  const library = { list: vi.fn().mockResolvedValue({ snippets: [] }), update: vi.fn() }
  await answerPanelSnippets(event, frame, origin, library, () => false)
  expect(library.list).toHaveBeenCalledOnce()
  expect(child.postMessage).not.toHaveBeenCalled()
})
