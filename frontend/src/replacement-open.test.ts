// @vitest-environment jsdom
import { afterEach, expect, it, vi } from 'vitest'
import { ClipboardGate } from './clipboard'
import { Dispatcher } from './dispatcher'
import { fixedEndpoint } from './endpoint'
import { WSClient } from './ipc'
import { Pane } from './panes'
import { SURFACE_TERMINAL } from './pane-content'
import { TerminalContent } from './terminal-content'
import {
  anchoredPane,
  makeBanner,
  makeClipboard,
  MockWebSocket,
} from './test-support/panes-fixtures'
import { encodeFrame, MSG_TYPE_METADATA } from './frame'
import type { SessionFrame } from './generated/session.frame'
import type { Open } from './generated/pane.opened'

let client: WSClient | undefined
let content: TerminalContent | undefined
afterEach(() => {
  content?.dispose()
  client?.close()
  vi.unstubAllGlobals()
  document.body.replaceChildren()
})

it('binds replacement open facts and the immediately following frame through the real socket', async () => {
  vi.stubGlobal('WebSocket', MockWebSocket)
  const dispatcher = new Dispatcher(fixedEndpoint(9876))
  client = new WSClient(dispatcher)
  client.start()
  await vi.waitFor(() => expect(MockWebSocket.last).not.toBeNull())
  const ws = MockWebSocket.last!
  ws.serverAccepts()
  content = new TerminalContent(
    client,
    anchoredPane('pane-wire'),
    makeClipboard(),
    new ClipboardGate(),
    makeBanner(),
    null,
    () => {},
    { profileId: 'p1', host: 'h' },
  )
  const tab = new Pane(
    content,
    {
      surfaceType: SURFACE_TERMINAL,
      singletonKey: null,
      restoreDescriptor: { type: 'local' },
      supportsAttention: true,
      defaultTitle: 'Terminal',
    },
    1,
    'tab-wire',
  )
  document.body.append(tab.pane)
  const starting = tab.start()
  await vi.waitFor(() => expect(ws.requests().some((r) => r.method === 'open')).toBe(true))
  const identity = { instanceId: 'fedcba9876543210fedcba9876543210', sessionEpoch: 1 }
  const first = '0123456789abcdef0011223344556677'
  const second = 'ffffffffffffffffffffffffffffffff'
  const third = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
  const open = (sessionId: string): Open => ({
    sessionId,
    ...identity,
    cwd: '/backend/replacement',
    integrationMode: 'helper',
    workspaceId: 'workspace-real',
    awaitsIntegration: true,
    accessEpoch: 17,
    effectiveSize: { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
    parent: null,
  })
  ws.deliverText({
    jsonrpc: '2.0',
    id: ws.requests().find((r) => r.method === 'open')!.id,
    result: open(first),
  })
  await starting
  const opened = (sessionId: string, generation: number) =>
    ws.deliverText({
      jsonrpc: '2.0',
      method: 'pane.opened',
      params: {
        paneId: 'pane-wire',
        generation,
        newShell: true,
        replayFrom: 0,
        open: open(sessionId),
      },
    })
  opened(second, 2)
  const frame: SessionFrame = {
    revision: 7,
    geometry: { cols: 80, rows: 24, cellWidthPx: 9, cellHeightPx: 18, revision: 1 },
    cursor: { x: 0, y: 0, visible: true },
    state: {
      bufferKind: 'normal',
      bufferInstance: '1',
      baseRow: 0,
      bracketedPaste: false,
      mouseTracking: false,
      pointerShape: null,
      title: null,
      cwd: null,
    },
    rows: Array.from({ length: 24 }, (_, i) => ({ text: i === 0 ? 'replacement prompt' : '' })),
  }
  // No promise turn between the notification and the frame. The production
  // bind must already have installed its callbacks at this point.
  ws.deliverBinary(
    encodeFrame(second, new TextEncoder().encode(JSON.stringify(frame)), MSG_TYPE_METADATA),
  )
  const pane = content as unknown as {
    session: {
      sessionId: string
      cwd: string
      integrationMode: string
      workspaceId: string
      awaitsIntegration: boolean
    }
    _awaitsIntegration: boolean
    _cellModel: { current(): { revision: number } | null }
  }
  expect(pane.session).toMatchObject({
    sessionId: second,
    cwd: '/backend/replacement',
    integrationMode: 'helper',
    workspaceId: 'workspace-real',
    awaitsIntegration: true,
  })
  expect(pane._awaitsIntegration).toBe(true)
  ws.deliverText({
    jsonrpc: '2.0',
    method: 'lifecycle.changed',
    params: {
      sessionId: second,
      lane: 'lane-real',
      lifecycle: 'prompt_ready',
      domain: 'd-real',
      epoch: 1,
    },
  })
  expect(
    (content as unknown as { lifecycle: { state: { kind: string } } }).lifecycle.state.kind,
  ).toBe('prompt_ready')
  await vi.waitFor(() => expect(pane._cellModel.current()?.revision).toBe(7))
  opened(third, 3)
  opened(second, 2)
  expect(pane.session.sessionId).toBe(third)
  expect(ws.requests().filter((r) => ['sessions.live', 'attach'].includes(r.method ?? ''))).toEqual(
    [],
  )
})

it('preserves verified cwd on same-shell reattach (newShell: false) and clears it on a new shell', async () => {
  vi.stubGlobal('WebSocket', MockWebSocket)
  const dispatcher = new Dispatcher(fixedEndpoint(9876))
  client = new WSClient(dispatcher)
  client.start()
  await vi.waitFor(() => expect(MockWebSocket.last).not.toBeNull())
  const ws = MockWebSocket.last!
  ws.serverAccepts()
  content = new TerminalContent(
    client,
    anchoredPane('pane-reattach-cwd'),
    makeClipboard(),
    new ClipboardGate(),
    makeBanner(),
    null,
    () => {},
    { profileId: 'p1', host: 'h' },
  )
  const tab = new Pane(
    content,
    {
      surfaceType: SURFACE_TERMINAL,
      singletonKey: null,
      restoreDescriptor: { type: 'local' },
      supportsAttention: true,
      defaultTitle: 'Terminal',
    },
    1,
    'tab-reattach-cwd',
  )
  document.body.append(tab.pane)
  const starting = tab.start()
  await vi.waitFor(() => expect(ws.requests().some((r) => r.method === 'open')).toBe(true))
  const sid = '0123456789abcdef0011223344556688'
  const replacementSid = '11223344556677889900aabbccddeeff'
  const open = (sessionId: string, epoch: number, cwd: string): Open => ({
    sessionId,
    instanceId: 'fedcba9876543210fedcba9876543210',
    sessionEpoch: epoch,
    cwd,
    integrationMode: 'helper',
    workspaceId: 'workspace-real',
    awaitsIntegration: true,
    accessEpoch: 17,
    effectiveSize: { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
    parent: null,
  })
  ws.deliverText({
    jsonrpc: '2.0',
    id: ws.requests().find((r) => r.method === 'open')!.id,
    result: open(sid, 1, ''),
  })
  await starting

  // Shell reports its verified working directory via OSC 7 (session.frame).
  const frameWithCwd: SessionFrame = {
    revision: 1,
    geometry: { cols: 80, rows: 24, cellWidthPx: 9, cellHeightPx: 18, revision: 1 },
    cursor: { x: 0, y: 0, visible: true },
    state: {
      bufferKind: 'normal',
      bufferInstance: '1',
      baseRow: 0,
      bracketedPaste: false,
      mouseTracking: false,
      pointerShape: null,
      title: 'repo',
      cwd: { host: 'h', path: '/srv/project' },
    },
    rows: Array.from({ length: 24 }, () => ({ text: '' })),
  }
  ws.deliverBinary(
    encodeFrame(sid, new TextEncoder().encode(JSON.stringify(frameWithCwd)), MSG_TYPE_METADATA),
  )
  await vi.waitFor(() =>
    expect(content?.activeOrigin()).toMatchObject({ cwd: '/srv/project', cwdVerified: true }),
  )

  // Transport drops: session exits as interrupted.
  ws.deliverText({
    jsonrpc: '2.0',
    method: 'exit',
    params: { sessionId: sid, cause: 'interrupted' },
  })
  expect(content.activeOrigin()).toBeNull()

  // Same shell comes back via pane.opened with newShell: false.
  ws.deliverText({
    jsonrpc: '2.0',
    method: 'pane.opened',
    params: {
      paneId: 'pane-reattach-cwd',
      generation: 2,
      newShell: false,
      replayFrom: 120,
      open: open(sid, 2, '/srv/project'),
    },
  })
  expect(content.activeOrigin()).toMatchObject({
    sessionId: sid,
    cwd: '/srv/project',
    cwdVerified: true,
  })

  // A resent screen frame after reattach must also apply its cwd even when the
  // session id is unchanged (and update if the shell cd'd while disconnected).
  const frameAfterReattach: SessionFrame = {
    ...frameWithCwd,
    revision: 2,
    state: { ...frameWithCwd.state, cwd: { host: 'h', path: '/srv/moved' } },
  }
  ws.deliverBinary(
    encodeFrame(
      sid,
      new TextEncoder().encode(JSON.stringify(frameAfterReattach)),
      MSG_TYPE_METADATA,
    ),
  )
  await vi.waitFor(() =>
    expect(content?.activeOrigin()).toMatchObject({ cwd: '/srv/moved', cwdVerified: true }),
  )

  // A replacement shell (newShell: true) must still start unverified (AD-5).
  ws.deliverText({
    jsonrpc: '2.0',
    method: 'pane.opened',
    params: {
      paneId: 'pane-reattach-cwd',
      generation: 3,
      newShell: true,
      replayFrom: 0,
      open: open(replacementSid, 3, '/srv/project'),
    },
  })
  expect(content.activeOrigin()).toMatchObject({
    sessionId: replacementSid,
    cwd: '/srv/project',
    cwdVerified: false,
  })
})

// ── The divider and the draft across a reconnect (nocx-oalo1.7.3) ──────────
//
// Design §5.4: a pane that came back as a NEW shell says where the old one's
// work ends, because what it started may still be running on its host; a pane
// that took its own running shell back says nothing, because nothing ended —
// the absence is the existing `hostWindow` gap and a divider over a live
// process would be a claim the product cannot support. C7: a command drafted
// but not sent survives the reconnect and is never sent in its place.
//
// The divider is the BACKEND's answer arriving over the real socket
// (`pane.opened.newShell`) and not a renderer guess, so these drive
// `pane.opened` the way the backend sends it.
const BOUNDARY = '[data-reconnect-boundary="true"]'
const NEW_SHELL_SENTENCE = 'New shell — what the old shell started may still be running'

interface WirePane {
  readonly ws: InstanceType<typeof MockWebSocket>
  readonly content: TerminalContent
  readonly tab: Pane
  readonly sid: string
  readonly teardown: () => void
  /** One `pane.opened`, exactly as the backend sends it after a reconnect. */
  opened(sessionId: string, generation: number, newShell: boolean): void
  /** The pane's composer — where a person types before pressing Enter. */
  editorDoc(): string
  typeDraft(text: string): void
}

/** A pane mounted on the real socket, past its opening answer. */
async function mountWirePane(
  paneId: string,
  sid = '0123456789abcdef0011223344556699',
): Promise<WirePane> {
  vi.stubGlobal('WebSocket', MockWebSocket)
  const dispatcher = new Dispatcher(fixedEndpoint(9876))
  client = new WSClient(dispatcher)
  client.start()
  await vi.waitFor(() => expect(MockWebSocket.last).not.toBeNull())
  const ws = MockWebSocket.last!
  ws.serverAccepts()
  content = new TerminalContent(
    client,
    anchoredPane(paneId),
    makeClipboard(),
    new ClipboardGate(),
    makeBanner(),
    null,
    () => {},
    { profileId: 'p1', host: 'h' },
  )
  const pane = content
  const tab = new Pane(
    pane,
    {
      surfaceType: SURFACE_TERMINAL,
      singletonKey: null,
      restoreDescriptor: { type: 'local' },
      supportsAttention: true,
      defaultTitle: 'Terminal',
    },
    1,
    `${paneId}-tab`,
  )
  document.body.append(tab.pane)
  const starting = tab.start()
  await vi.waitFor(() => expect(ws.requests().some((r) => r.method === 'open')).toBe(true))
  const opened_ = (sessionId: string, epoch: number): Open => ({
    sessionId,
    instanceId: 'fedcba9876543210fedcba9876543210',
    sessionEpoch: epoch,
    cwd: '/srv/project',
    integrationMode: 'helper',
    workspaceId: 'workspace-real',
    awaitsIntegration: true,
    accessEpoch: 17,
    effectiveSize: { cols: 80, rows: 24, xpixel: 0, ypixel: 0 },
    parent: null,
  })
  ws.deliverText({
    jsonrpc: '2.0',
    id: ws.requests().find((r) => r.method === 'open')!.id,
    result: opened_(sid, 1),
  })
  await starting
  const editor = (pane as unknown as { editor: { show(): void; insertText(text: string): void } })
    .editor
  const view = (pane as unknown as { editor: { view: { state: { doc: { toString(): string } } } } })
    .editor.view
  return {
    ws,
    content: pane,
    tab,
    sid,
    teardown: () => {
      tab.close()
      tab.pane.remove()
    },
    opened: (sessionId, generation, newShell) => {
      ws.deliverText({
        jsonrpc: '2.0',
        method: 'pane.opened',
        params: {
          paneId,
          generation,
          newShell,
          replayFrom: newShell ? 0 : 120,
          open: opened_(sessionId, generation),
        },
      })
    },
    editorDoc: () => view.state.doc.toString(),
    typeDraft: (text) => {
      editor.show()
      editor.insertText(text)
    },
  }
}

it('draws the divider only for a shell that really was replaced', async () => {
  const wire = await mountWirePane('pane-divider')
  try {
    // An ordinary first open is not a reconnect: nothing ended, so nothing is
    // said about a shell that was never lost.
    expect(wire.tab.pane.querySelector(BOUNDARY)).toBeNull()

    // The far helper still held the shell, so the pane took the SAME one back.
    // Deliver a real hostWindow output gap alongside the reattach: the divider
    // is not drawn, and the silent hostWindow gap behavior stays intact.
    wire.opened(wire.sid, 2, false)
    wire.ws.deliverText({
      jsonrpc: '2.0',
      method: 'session.outputGap',
      params: { sessionId: wire.sid, start: 0, end: 120, reason: 'hostWindow' },
    })
    expect(wire.tab.pane.querySelector(BOUNDARY)).toBeNull()
    expect(
      wire.tab.pane.querySelectorAll(
        '.nocx-recovery-notice, [data-notice-kind="live-output-gap"], .ui-status-card',
      ),
    ).toHaveLength(0)
    expect((wire.content as unknown as { session: { sessionId: string } }).session.sessionId).toBe(
      wire.sid,
    )

    // The shell was confirmed absent and a replacement was opened. This is the
    // one case where the old shell's work may still be running on its host.
    wire.opened('11223344556677889900aabbccddeeff', 3, true)
    const boundary = wire.tab.pane.querySelectorAll(BOUNDARY)
    expect(boundary).toHaveLength(1)
    expect(boundary[0]?.textContent).toBe(NEW_SHELL_SENTENCE)
  } finally {
    wire.teardown()
  }
})

it('keeps the drafted command across a replacement and sends nothing even after the new shell is ready', async () => {
  const wire = await mountWirePane('pane-draft')
  try {
    wire.typeDraft('make deploy')
    expect(wire.editorDoc()).toBe('make deploy')

    // The transport drops and the shell is gone: the pane comes back as a new
    // shell on the same host and reaches prompt_ready.
    wire.ws.deliverText({
      jsonrpc: '2.0',
      method: 'exit',
      params: { sessionId: wire.sid, cause: 'interrupted' },
    })
    const replacementSid = 'aabbccddeeff00112233445566778899'
    wire.opened(replacementSid, 2, true)
    wire.ws.deliverText({
      jsonrpc: '2.0',
      method: 'lifecycle.changed',
      params: {
        sessionId: replacementSid,
        lane: 'lane-replacement',
        lifecycle: 'prompt_ready',
        domain: 'd-replacement',
        epoch: 1,
      },
    })
    const readyFrame: SessionFrame = {
      revision: 1,
      geometry: { cols: 80, rows: 24, cellWidthPx: 9, cellHeightPx: 18, revision: 1 },
      cursor: { x: 0, y: 0, visible: true },
      state: {
        bufferKind: 'normal',
        bufferInstance: '1',
        baseRow: 0,
        bracketedPaste: false,
        mouseTracking: false,
        pointerShape: null,
        title: null,
        cwd: null,
      },
      rows: Array.from({ length: 24 }, (_, i) => ({ text: i === 0 ? 'prompt$' : '' })),
    }
    wire.ws.deliverBinary(
      encodeFrame(
        replacementSid,
        new TextEncoder().encode(JSON.stringify(readyFrame)),
        MSG_TYPE_METADATA,
      ),
    )
    await vi.waitFor(() =>
      expect(
        (wire.content as unknown as { lifecycle: { state: { kind: string } } }).lifecycle.state
          .kind,
      ).toBe('prompt_ready'),
    )
    await Promise.resolve()

    // C7: even after the replacement shell is ready at its prompt, the draft
    // stays intact, remains editable, and zero session.intent requests are sent.
    expect(wire.editorDoc()).toBe('make deploy')
    wire.typeDraft(' --dry-run')
    expect(wire.editorDoc()).toBe('make deploy --dry-run')
    expect(wire.ws.requests().filter((r) => r.method === 'session.intent')).toEqual([])
  } finally {
    wire.teardown()
  }
})
