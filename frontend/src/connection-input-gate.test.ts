// @vitest-environment jsdom
//
// The pane sends nothing into a connection the backend has declared unusable,
// and says it once (nocx-oalo1.5.1; design §5.8).
//
// The owner saw the failure on 2026-11-13 with htop in an SSH tab: the tab said
// the session was gone, and the pane kept sending input to it — a full-screen
// program with mouse reporting produces bytes on its own — so every refusal
// raised its own danger toast, one per keystroke, until the stack covered the
// window. The gate below is the fix, and this file proves both directions: a
// healthy connection still carries the person's input, and a lost one carries
// none of it.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ClipboardGate } from './clipboard'
import { Pane } from './panes'
import { ServerPanelContent } from './server/server-panel'
import { SURFACE_TERMINAL } from './pane-content'
import { showToast } from './ui/toast'
import { TerminalContent, type TerminalContentHooks } from './terminal-content'
import {
  anchoredPane,
  makeBanner,
  makeClient,
  makeClipboard,
  makeSession,
  lifecycleHandler,
  type ClientFake,
} from './test-support/panes-fixtures'
import type { PaneConnection } from './generated/pane.connection'
import type { WSClient } from './ipc'

vi.mock('./ui/toast', () => ({
  showToast: vi.fn(),
}))

function connection(over: Partial<PaneConnection> = {}): PaneConnection {
  return {
    paneId: 'pane-gate',
    connectionId: 'conn-gate',
    connectionEpoch: 1,
    generation: 1,
    instanceId: 'instance-gate',
    helper: { state: 'serving', action: 'none' },
    transport: { state: 'connected', stateMs: 10, plainShells: 1 },
    attempt: { shown: 'none', candidate: 'none', reason: '' },
    observedAt: new Date().toISOString(),
    ...over,
  }
}

let client: ClientFake
let content: TerminalContent
let tab: Pane
let sessionId = ''
let epoch = 0

async function mount(hooks: TerminalContentHooks = {}): Promise<void> {
  client = makeClient()
  content = new TerminalContent(
    client as unknown as WSClient,
    { ...anchoredPane('pane-gate'), registered: Promise.resolve(true) },
    makeClipboard(),
    new ClipboardGate(),
    makeBanner(),
    null,
    () => {},
    { profileId: 'p1', host: 'h' },
    hooks,
  )
  tab = new Pane(
    content,
    {
      surfaceType: SURFACE_TERMINAL,
      singletonKey: null,
      restoreDescriptor: { type: 'local' },
      supportsAttention: true,
      defaultTitle: 'Terminal',
    },
    1,
    'tab-gate',
  )
  const parent = document.createElement('div')
  parent.append(tab.pane)
  document.body.append(parent)
  await tab.start()
  sessionId = (client._sessions[0] ?? makeSession()).sessionId
}

/** The private intent path a physical key takes, called where the pane's
 *  input element calls it. */
function press(payload = 'a'): boolean {
  return (
    content as unknown as { onSessionIntent(intent: { kind: 'key'; payload: string }): boolean }
  ).onSessionIntent({ kind: 'key', payload })
}

beforeEach(() => {
  document.body.replaceChildren()
  vi.mocked(showToast).mockClear()
  epoch = 0
})

afterEach(() => {
  tab.close()
})

/** The next observation of this pane, in the order the backend mints them. */
function publish(over: Partial<PaneConnection> = {}): void {
  epoch += 1
  client._firePaneConnection(connection({ connectionEpoch: epoch, ...over }))
}

describe('the connection input gate (nocx-oalo1.5.1)', () => {
  it('carries input while the connection is usable', async () => {
    await mount()
    const session = client._sessions[0]
    session.intent.mockClear()
    client._firePaneConnection(connection({ sessionId }))
    expect(press()).toBe(true)
    await vi.waitFor(() => expect(session.intent).toHaveBeenCalledWith('key', 'a'))
  })

  it('sends nothing after the loss, and shows the one notice instead of a toast', async () => {
    await mount()
    const session = client._sessions[0]
    session.intent.mockClear()
    client._firePaneConnection(connection({ sessionId }))
    client._firePaneConnection(
      connection({
        connectionEpoch: 2,
        sessionId,
        transport: { state: 'ended', cause: 'lost-link', stateMs: 10 },
        reconnect: { endsShells: 1 },
      }),
    )
    // A pointer report and a key, the two sources the owner's htop produced.
    expect(press('mouse')).toBe(false)
    expect(press()).toBe(false)
    await Promise.resolve()
    expect(session.intent).not.toHaveBeenCalled()
    expect(showToast).not.toHaveBeenCalled()
    // ONE notice, and it is the head.
    expect(tab.pane.querySelectorAll('[data-testid="connection-head"]')).toHaveLength(1)
    expect(document.querySelectorAll('.ui-status-card')).toHaveLength(0)
  })

  it('turns an exit into the session’s end, never the connection’s verdict', async () => {
    await mount()
    const session = client._sessions[0]
    publish({ sessionId })
    const exit = session.onExit.mock.calls[0]?.[0] as (e: {
      sessionId: string
      cause: 'interrupted'
    }) => void
    exit({ sessionId: session.sessionId, cause: 'interrupted' })
    expect(content.connectionCondition()).toBe('reachable')
    expect(tab.pane.querySelector('.nocx-tab-warning')).toBeNull()
  })

  it('stops a queued intent when the gate closes behind an outstanding answer', async () => {
    await mount()
    const session = client._sessions[0]
    publish({ sessionId })
    let release!: (result: { state: 'executed'; bytesWritten: number; fenceAfter: number }) => void
    session.intent.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          release = () => resolve({ state: 'executed', bytesWritten: 1, fenceAfter: 0 })
        }),
    )
    session.intent.mockClear()
    const send = content as unknown as {
      sendIntent(i: { kind: 'text'; payload: string } | { kind: 'key'; payload: string }): boolean
    }
    expect(send.sendIntent({ kind: 'text', payload: 'first' })).toBe(true)
    expect(session.intent).toHaveBeenCalledWith('text', 'first')
    // Queued behind the answer that has not come back.
    send.sendIntent({ kind: 'text', payload: 'second' })
    send.sendIntent({ kind: 'key', payload: 'Enter' })
    // The gate closes while the first call is outstanding.
    publish({ sessionId, transport: { state: 'waiting_person', person: 'password', stateMs: 0 } })
    release({ state: 'executed', bytesWritten: 1, fenceAfter: 0 })
    await Promise.resolve()
    await Promise.resolve()
    expect(session.intent).toHaveBeenCalledTimes(1)
    expect(session.intent).not.toHaveBeenCalledWith('text', 'second')
    expect(session.intent).not.toHaveBeenCalledWith('key', 'Enter')
  })

  it('holds type-ahead until a shell exists, even after the transport connects', async () => {
    await mount()
    const session = client._sessions[0]
    session.intent.mockClear()
    // No session yet: the shell has not been adopted, but the transport is
    // already connected.
    ;(content as unknown as { session: unknown }).session = null
    publish({ transport: { state: 'opening', stage: 'shell', stateMs: 0 } })
    expect(press('x')).toBe(true)
    publish({ transport: { state: 'connected', stateMs: 10, plainShells: 1 } })
    expect(session.intent).not.toHaveBeenCalled()

    // The backend adopts the shell; the held key goes to the composer draft
    // because this pane is integrated.
    const editor = (
      content as unknown as { editor: { show(): void; getDoc(): string; isVisible: boolean } }
    ).editor
    const replacement = makeSession({ awaitsIntegration: true })
    replacement.sessionId = 'replacement-shell'
    client._sessions.push(replacement)
    client._addLiveSession({
      sessionId: 'replacement-shell',
      instanceId: 'instance-gate',
      sessionEpoch: 1,
      paneId: 'pane-gate',
      replayFrom: 0,
      attached: false,
    })
    publish({ sessionId: 'replacement-shell' })
    client._fireNotification('pane.opened', {
      paneId: 'pane-gate',
      generation: 1,
      open: { ...replacement, instanceId: 'instance-gate' },
    })
    await vi.waitFor(() =>
      expect(
        (content as unknown as { session: { sessionId: string } | null }).session?.sessionId,
      ).toBe('replacement-shell'),
    )
    // A further connected observation is NOT the shell's verdict: the session
    // awaits integration, so the keys stay held through it.
    publish({ sessionId: 'replacement-shell' })
    expect(editor.getDoc()).toBe('')
    expect(replacement.intent).not.toHaveBeenCalledWith('key', 'x')
    // The replacement shell proves itself integrated; only then do held keys
    // belong in the composer.
    lifecycleHandler(client)({
      lane: 'lane-1',
      lifecycle: 'prompt_ready',
      domain: 'd1',
      epoch: 1,
    })
    await vi.waitFor(() => expect(editor.getDoc()).toContain('x'))
    expect(replacement.intent).not.toHaveBeenCalledWith('key', 'x')
  })

  it('presses reconnect without closing or releasing the held session, and adopts the replacement', async () => {
    await mount()
    const first = client._sessions[0]
    first.close.mockClear()
    first.detach.mockClear()
    publish({ sessionId: first.sessionId })
    publish({
      sessionId: first.sessionId,
      transport: { state: 'failed', cause: 'auth-rejected', stateMs: 10 },
      reconnect: { endsShells: 1 },
    })
    expect(await content.pressReconnect()).toBe(true)
    // The renderer let the backend decide; it did not close the shell whose
    // reconnect the backend could still refuse.
    expect(first.close).not.toHaveBeenCalled()
    expect(first.detach).not.toHaveBeenCalled()
    await vi.waitFor(() => expect(client._sessions.length).toBe(2))
    const replacement = client._sessions[1]
    await vi.waitFor(() =>
      expect(
        (content as unknown as { session: { sessionId: string } | null }).session?.sessionId,
      ).toBe(replacement.sessionId),
    )
    expect(tab.pane.querySelector('[data-reconnect-boundary]')).not.toBeNull()
  })

  it('sends nothing into a healthy connection whose shell failed, and offers the shell retry', async () => {
    await mount()
    const session = client._sessions[0]
    session.intent.mockClear()
    publish({ sessionId })
    publish({
      transport: { state: 'connected', stateMs: 500, plainShells: 0 },
      shellFailure: {
        code: -32603,
        sequence: 1,
        message: 'the shell could not start',
        retryable: false,
      },
      reconnect: { endsShells: 0 },
    })
    expect(press()).toBe(false)
    expect(session.intent).not.toHaveBeenCalled()
    const head = tab.pane.querySelector('[data-testid="connection-head"]')
    expect(head?.getAttribute('data-shell-failure')).toBe('true')
    expect(head?.querySelector('.ui-button')?.textContent).toBe('Retry shell')
  })

  it('adopts an automatic replacement and retires the old Services frame', async () => {
    await mount()
    const first = client._sessions[0]
    publish({ sessionId: first.sessionId })
    const close = vi.fn()
    const back = vi.fn()
    const url = 'http://127.0.0.1:52341/old/'
    const openServices = (url: string) =>
      new ServerPanelContent(
        content.sessionId(),
        'h',
        'h',
        'ssh',
        'services',
        0,
        back,
        () => Promise.resolve({ url, sandbox: 'allow-scripts' }),
        undefined,
        close,
        undefined,
        undefined,
        content.panelLifetime(),
      )
    const root = document.createElement('div')
    document.body.append(root)
    const dispose = openServices(url).renderContent(root)
    await vi.waitFor(() => expect(root.querySelector('iframe')?.src).toBe(url))
    publish({ sessionId: first.sessionId })
    expect(root.textContent).toContain('Connected · via nocx')
    publish({
      sessionId: first.sessionId,
      transport: { state: 'reconnecting', attempt: 1, stateMs: 0 },
    })
    expect(root.querySelector('iframe')).toBeNull()
    expect(close).toHaveBeenCalledWith(url)
    const automatic = makeSession()
    automatic.sessionId = 'automatic-shell'
    client._sessions.push(automatic)
    client._addLiveSession({
      sessionId: 'automatic-shell',
      instanceId: 'instance-gate',
      sessionEpoch: 1,
      paneId: 'pane-gate',
      replayFrom: 0,
      attached: false,
    })
    publish({ sessionId: 'automatic-shell' })
    client._fireNotification('pane.opened', {
      paneId: 'pane-gate',
      generation: 1,
      newShell: true,
      replayFrom: 0,
      open: { ...automatic, instanceId: 'instance-gate' },
    })
    await vi.waitFor(() =>
      expect(
        (content as unknown as { session: { sessionId: string } | null }).session?.sessionId,
      ).toBe('automatic-shell'),
    )
    expect(tab.pane.querySelector('[data-reconnect-boundary]')).not.toBeNull()
    expect(root.textContent).not.toContain('Connected · via nocx')
    expect(root.textContent).toContain('Unavailable')
    expect(root.textContent).toContain('reopen Services')
    root.querySelector('button')?.click()
    expect(back).toHaveBeenCalledOnce()
    dispose()
    expect(close).toHaveBeenCalledOnce()
    const fresh = 'http://127.0.0.1:52342/new/'
    const closeFresh = openServices(fresh).renderContent(root)
    await vi.waitFor(() => expect(root.querySelector('iframe')?.src).toBe(fresh))
    expect(root.textContent).toContain('Connected · via nocx')
    closeFresh()
  })

  it('retires the old Services frame and mints a fresh signal when the same bind recovers', async () => {
    await mount()
    const first = client._sessions[0]
    publish({ sessionId: first.sessionId })
    const close = vi.fn()
    const back = vi.fn()
    const oldUrl = 'http://127.0.0.1:52351/old/'
    const openServices = (url: string) =>
      new ServerPanelContent(
        content.sessionId(),
        'h',
        'h',
        'ssh',
        'services',
        0,
        back,
        () => Promise.resolve({ url, sandbox: 'allow-scripts' }),
        undefined,
        close,
        undefined,
        undefined,
        content.panelLifetime(),
      )

    const oldRoot = document.createElement('div')
    document.body.append(oldRoot)
    const disposeOld = openServices(oldUrl).renderContent(oldRoot)
    await vi.waitFor(() => expect(oldRoot.querySelector('iframe')?.src).toBe(oldUrl))

    // Transport drops on the same bind/session.
    publish({
      sessionId: first.sessionId,
      transport: { state: 'reconnecting', attempt: 1, stateMs: 0 },
    })
    expect(oldRoot.querySelector('iframe')).toBeNull()
    expect(close).toHaveBeenCalledWith(oldUrl)

    // Transport recovers without replacing the bind or session ID.
    publish({
      sessionId: first.sessionId,
      transport: { state: 'connected', stateMs: 10, plainShells: 1 },
    })
    expect(content.sessionId()).toBe(first.sessionId)
    // Old frame stays retired and its return-to-terminal action still works.
    expect(oldRoot.querySelector('iframe')).toBeNull()
    expect(oldRoot.textContent).toContain('Unavailable')
    oldRoot.querySelector('button')?.click()
    expect(back).toHaveBeenCalledOnce()
    disposeOld()
    expect(close).toHaveBeenCalledOnce()

    // A newly opened Services panel on the recovered bind gets a fresh signal
    // and completes bootstrap.
    const freshUrl = 'http://127.0.0.1:52352/fresh/'
    const freshRoot = document.createElement('div')
    document.body.append(freshRoot)
    const disposeFresh = openServices(freshUrl).renderContent(freshRoot)
    await vi.waitFor(() => expect(freshRoot.querySelector('iframe')?.src).toBe(freshUrl))
    expect(freshRoot.textContent).toContain('Connected · via nocx')
    disposeFresh()
  })

  // ── type-ahead across the open order (design §5.8; nocx-oalo1.8.4) ─────
  //
  // Keys pressed before a shell exists are held, and where they go is decided
  // by the shell that wins: the composer draft of an integrated one, the stdin
  // of a plain one (whose bytes are what the backend counts as "the person
  // typed", so nothing is swapped underneath them), nowhere at all while a
  // prompt owns the keyboard, and one notice when the connection fails first.

  it('flushes held keys to a plain shell’s stdin in the order typed, never into a draft', async () => {
    await mount()
    const session = client._sessions[0]
    session.intent.mockClear()
    publish({ transport: { state: 'opening', stage: 'shell', stateMs: 0 } })
    expect(press('a')).toBe(true)
    expect(press('b')).toBe(true)

    // The pause expired and the plain shell was shown; channel 1 is still
    // trying behind it. The held keys belong to the shell the person has.
    publish({
      sessionId,
      transport: { state: 'connected', stateMs: 10, plainShells: 1 },
      attempt: { shown: 'plain', candidate: 'trying', reason: '' },
    })
    await vi.waitFor(() => expect(session.intent).toHaveBeenCalledTimes(2))
    expect(session.intent.mock.calls.map((call) => call[1])).toEqual(['a', 'b'])
    const editor = (content as unknown as { editor: { getDoc(): string } }).editor
    expect(editor.getDoc()).toBe('')
  })

  it('never replays held keys into a prompt, and they do not reach the shell after it', async () => {
    await mount()
    const session = client._sessions[0]
    session.intent.mockClear()
    publish({ transport: { state: 'opening', stage: 'sign-in', stateMs: 0 } })
    expect(press('s')).toBe(true)
    // The password prompt now owns the keyboard.
    publish({ transport: { state: 'waiting_person', person: 'password', stateMs: 0 } })
    expect(press('p')).toBe(false)
    publish({ sessionId, transport: { state: 'connected', stateMs: 10, plainShells: 1 } })
    await Promise.resolve()
    expect(session.intent).not.toHaveBeenCalled()
  })

  it('drops held keys with one notice when the connection fails first', async () => {
    await mount()
    const session = client._sessions[0]
    session.intent.mockClear()
    publish({ transport: { state: 'opening', stage: 'tcp', stateMs: 0 } })
    expect(press('x')).toBe(true)
    publish({ transport: { state: 'failed', cause: 'auth-rejected', stateMs: 10 } })
    await vi.waitFor(() => expect(showToast).toHaveBeenCalled())
    const dropped = vi
      .mocked(showToast)
      .mock.calls.filter(([arg]) =>
        String((arg as { message?: string }).message ?? '').includes(
          'before your keys could be sent',
        ),
      )
    expect(dropped).toHaveLength(1)
    expect(session.intent).not.toHaveBeenCalled()
  })

  // ── the quiet swap (design §5.2; nocx-oalo1.8.4) ────────────────────────
  it('moves onto a proved shell the backend swapped in quietly, without asking for one', async () => {
    await mount()
    const plain = client._sessions[0]
    publish({
      sessionId: plain.sessionId,
      transport: { state: 'connected', stateMs: 10, plainShells: 1 },
      attempt: { shown: 'plain', candidate: 'trying', reason: '' },
    })

    // Nobody typed, so the backend made the proved shell the pane’s and said so
    // through the attempt alone: no pane.opened travels for a quiet swap.
    const promoted = makeSession({ awaitsIntegration: true })
    promoted.sessionId = 'promoted-shell'
    client._sessions.push(promoted)
    client._addLiveSession({
      sessionId: 'promoted-shell',
      instanceId: 'instance-gate',
      sessionEpoch: 1,
      paneId: 'pane-gate',
      replayFrom: 0,
      attached: false,
    })
    publish({
      sessionId: 'promoted-shell',
      transport: { state: 'connected', stateMs: 20, plainShells: 0 },
      attempt: { shown: 'integrated', candidate: 'none', reason: '' },
    })

    await vi.waitFor(() =>
      expect(
        (content as unknown as { session: { sessionId: string } | null }).session?.sessionId,
      ).toBe('promoted-shell'),
    )
    // A rebind of a shell the backend already owns — the claim names the very
    // session the observation did, and the pane never asks for a second shell.
    expect(client.reclaimSession).toHaveBeenCalledWith(
      expect.objectContaining({ sessionId: 'promoted-shell' }),
    )
    expect(plain.close).not.toHaveBeenCalled()
  })
})
