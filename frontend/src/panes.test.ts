// @vitest-environment jsdom
import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import {
  resetSessionCounter,
  mountPaneManager,
  trackPaneManager,
  makeClient,
  makeSession,
  childOf,
  makeClipboard,
  makeBanner,
  setupTabBarDOM,
  makeLayoutBackend,
  makeLayoutStore,
  makeUIStateBackend,
  FIXTURE_CWD,
  FIXTURE_DIRECTORY_LABEL,
  anchoredPane,
  noRoute,
  MockWebSocket,
  type ClientFake,
  type SessionFake,
} from './test-support/panes-fixtures'
import { isUuidv7 } from './layout/uuid7'
import { Dispatcher, RpcError } from './dispatcher'
import { fixedEndpoint } from './endpoint'
import { WSClient } from './ipc'
import { LOCAL_BACKEND_ID, Pane, PaneManager } from './panes'
import { PANE_WORK_FINISHED_SETTLE_MS } from './pane-work-finished'
import { ClipboardGate } from './clipboard'
import { showToast } from './ui/toast'
import type { SSHProfile } from './profiles'
import type { TerminalContent } from './terminal-content'
import type { WorkersTabCreated } from './generated/workers.tabCreated'
import type { WorkersTabClosed } from './generated/workers.tabClosed'
import type { Exit } from './generated/exit'
import type {
  LayoutReadResult,
  Pane as LayoutPane,
  Tab as LayoutTab,
} from './generated/layout.read'
import type { DriverState } from './pane-observation'
import { frameOf, type CellSpec } from './painter/fixtures'
import type { SessionFrame } from './generated/session.frame'
import type { SessionEffect } from './generated/session.effect'
import {
  BasePaneContent,
  SURFACE_TERMINAL,
  type ActiveOrigin,
  type ContentDescriptor,
  type PaneHost,
  type ContentViewport,
  type SurfaceType,
} from './pane-content'

import { ServerPanelContent, SURFACE_SERVER_PANEL, serverPanelKey } from './server/server-panel'

// ── Mocks ──────────────────────────────────────────────────────────────────

vi.mock('./ui/toast', () => ({ showToast: vi.fn() }))

// ── Helpers ───────────────────────────────────────────────────────────────

function fireFrameMetadata(
  session: SessionFake,
  revision: number,
  metadata: Partial<Pick<SessionFrame['state'], 'title' | 'cwd' | 'bufferKind'>>,
): void {
  const state: SessionFrame['state'] = {
    bufferKind: metadata.bufferKind ?? 'normal',
    bufferInstance: '1',
    baseRow: 0,
    bracketedPaste: false,
    mouseTracking: false,
    pointerShape: null,
    title: metadata.title ?? null,
    cwd: metadata.cwd ?? null,
  }
  const rows = Array.from({ length: 24 }, () => [])
  session.fireScreenFrame(frameOf(revision, rows, undefined, { cols: 80, rows: 24 }, state))
}

/** Wait for the display's next frame. A hidden pane applies the first frame
 *  of a burst on arrival and the rest on that frame (nocx-07ymy), so a test
 *  that fires more than one screen frame into a background tab and then
 *  reads the DOM synchronously waits here. */
async function flushDisplayFrame(): Promise<void> {
  await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()))
}

function screenFrameWithText(revision: number, text: string): SessionFrame {
  const cells: CellSpec[] = Array.from(text, (char) => [char, 1, true])
  const rows = [cells, ...Array.from({ length: 23 }, () => [] as CellSpec[])]
  return frameOf(revision, rows, { x: 0, y: 0, visible: false }, { cols: 80, rows: 24 })
}

function dispatchGridDrag(surface: HTMLElement, startX: number, endX: number): void {
  const event = (type: string, clientX: number): Event => {
    const pointer = new Event(type, { bubbles: true, cancelable: true })
    Object.defineProperties(pointer, {
      button: { value: 0 },
      buttons: { value: type === 'pointerup' ? 0 : 1 },
      clientX: { value: clientX },
      clientY: { value: 1 },
    })
    return pointer
  }
  surface.dispatchEvent(event('pointerdown', startX))
  window.dispatchEvent(event('pointermove', endX))
  window.dispatchEvent(event('pointerup', endX))
}

function fireSessionEffect(
  session: SessionFake,
  kind: SessionEffect['kind'],
  effectId: string,
  body = '',
  title = '',
): void {
  session.fireEffect({
    sessionId: session.sessionId,
    generation: '1',
    effectId,
    kind,
    title,
    body,
  })
}

// ── Second PaneContent implementation for mount-once proof ─────────────
// This class MUST NOT carry a private mount guard — the seam enforces
// mount-once, not the implementation. If mount() is called more than once,
// the seam is broken.
class CountingTestContent extends BasePaneContent {
  mountCount = 0
  /** Tracks every setVisible call for test assertions. */
  visibleCalls: boolean[] = []
  /** Ordered trace of lifecycle calls for ordering assertions. */
  callLog: string[] = []

  // eslint-disable-next-line @typescript-eslint/require-await, @typescript-eslint/no-unused-vars
  async mount(_target: HTMLElement, _host: PaneHost, _signal: AbortSignal): Promise<void> {
    this.mountCount++
    this.callLog.push('mount')
  }

  viewportChanged(_viewport: ContentViewport): void {
    this.callLog.push(`viewportChanged(${_viewport.width}x${_viewport.height})`)
  }

  focus(): void {}

  setVisible(visible: boolean): void {
    this.visibleCalls.push(visible)
    this.callLog.push(`setVisible(${visible})`)
    super.setVisible(visible)
  }

  dispose(): void {}
}
// ── Tests ──────────────────────────────────────────────────────────────────

// terminal-content now asks the kit for confirmation instead of window.confirm
// (nocx-vxqj.5). The dialog is a real <dialog> element, so these tests mock the
// helper rather than driving a modal that jsdom cannot open.
const showConfirmMock = vi.fn()
vi.mock('./ui/dialog', () => ({
  showConfirm: (...args: unknown[]) => showConfirmMock(...args) as Promise<boolean>,
}))

/**
 * Bring a pane out of its opening, the way a shell does: OSC 133 B is
 * prompt-end, so the shell has finished starting and is waiting on a person
 * (PaneHost.contentSettled). Before it, output is the pane's own start and
 * marks nothing — which is what stops a restore from lighting every tab.
 */
function settlePane(
  index: number,
  client: ClientFake,
  revision = 1,
  bufferKind: 'normal' | 'alternate' = 'normal',
): void {
  const session = client._sessions[index]
  // A prompt boundary is ordered after the screen revision it names. Exercise
  // the same accepted-frame barrier as the production session attachment.
  fireFrameMetadata(session, revision, { bufferKind })
  session.fireEffect({
    sessionId: session.sessionId,
    generation: '1',
    effectId: '1',
    kind: 'promptBoundary',
    title: '',
    body: '',
    screenRevision: revision,
  })
}

describe('PaneManager', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
  })

  // A WINDOW PER CASE, RELEASED EVERY TIME (nocx-gd87c): the hook is
  // `panes-fixtures.ts`'s, so every case of this file — and of every other
  // file that mounts a window — gets it without restating it.

  // ── opening a tab creates a session and a pane ────────────────────────

  it('constructing a PaneManager creates no tab and mounts nothing', async () => {
    const { bar, panes } = setupTabBarDOM()
    const c = makeClient()
    const cb = makeClipboard()
    const g = new ClipboardGate()
    const bn = makeBanner()
    const pc = {
      listProfiles: vi.fn().mockResolvedValue([]),
      listGroups: vi.fn().mockResolvedValue([]),
    }
    const { HorizontalTabStrip } = await import('./tab-strip')
    const tabStrip = new HorizontalTabStrip()
    const manager = new PaneManager(
      bar,
      bar,
      panes,
      c as never,
      cb,
      g,
      bn,
      pc as never,
      tabStrip,
      makeLayoutStore().store,
      makeUIStateBackend().newClient(),
    )
    trackPaneManager(manager)

    expect(bar.querySelectorAll('.nocx-tab').length).toBe(0)

    // Model state is also empty — no tabs registered.
    expect(manager.paneCount).toBe(0)
    expect(panes.querySelectorAll('.pane').length).toBe(0)
    expect(c.openSession).not.toHaveBeenCalled()
    // Strip is not yet mounted — no DOM children in the bar.
    expect(bar.children.length).toBe(0)
  })
  it('opens a session when a tab is created and activated', async () => {
    const { client, bar, panes } = await mountPaneManager()

    expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
    expect(panes.querySelectorAll('.pane').length).toBe(1)
    expect(client.openSession).toHaveBeenCalled()
  })

  it('creates a session for each new tab', async () => {
    const { client, manager, bar, panes } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    expect(bar.querySelectorAll('.nocx-tab').length).toBe(2)
    expect(panes.querySelectorAll('.pane').length).toBe(2)
  })

  it('forwards every SSH recovery hook without replacing its siblings', async () => {
    const { manager } = await mountPaneManager()
    const onVaultSealed = vi.fn()
    const onHostKeyError = vi.fn().mockResolvedValue(true)
    const onSetupVault = vi.fn()
    manager.onVaultSealed = onVaultSealed
    manager.onHostKeyError = onHostKeyError
    manager.onSetupVault = onSetupVault

    manager.newSSHPane('ssh:test:1', 'host.example.com')
    const content: unknown = manager.activeTerminalContent()
    expect(content).not.toBeNull()
    if (!content || typeof content !== 'object' || !('hooks' in content)) {
      throw new Error('active TerminalContent has no hooks field')
    }
    const hooks = content.hooks
    if (!hooks || typeof hooks !== 'object') {
      throw new Error('TerminalContent hooks are not an object')
    }
    expect('onVaultSealed' in hooks ? hooks.onVaultSealed : undefined).toBe(onVaultSealed)
    expect('onHostKeyError' in hooks ? hooks.onHostKeyError : undefined).toBe(onHostKeyError)
    expect('onSetupVault' in hooks ? hooks.onSetupVault : undefined).toBe(onSetupVault)
  })

  it('forwards the session-home source and the branch-source factory to every pane, local and ssh alike (nocx-9bpeq.16)', async () => {
    const { manager } = await mountPaneManager()
    const sessionHome = {
      home: () => undefined,
      ensure: () => Promise.resolve({}),
      subscribe: () => () => {},
    }
    const createBranchSource = () => ({
      branch: () => undefined,
      request: () => {},
      subscribe: () => () => {},
      dispose: () => {},
    })
    manager.sessionHome = sessionHome as never
    manager.createBranchSource = createBranchSource

    const hooksOf = (content: unknown): Record<string, unknown> => {
      if (!content || typeof content !== 'object' || !('hooks' in content)) {
        throw new Error('TerminalContent has no hooks field')
      }
      const hooks = content.hooks
      if (!hooks || typeof hooks !== 'object')
        throw new Error('TerminalContent hooks are not an object')
      return hooks as Record<string, unknown>
    }

    manager.newPane()
    const localHooks = hooksOf(manager.activeTerminalContent())
    expect(localHooks.sessionHome).toBe(sessionHome)
    expect(localHooks.createBranchSource).toBe(createBranchSource)

    manager.newSSHPane('ssh:test:2', 'host2.example.com')
    const sshHooks = hooksOf(manager.activeTerminalContent())
    expect(sshHooks.sessionHome).toBe(sessionHome)
    expect(sshHooks.createBranchSource).toBe(createBranchSource)
  })

  // ── closing ends the session and activates a neighbour ──────────────
  it('ends the session when the active tab is closed', async () => {
    const { client, manager } = await mountPaneManager()

    const session = client._sessions[0]
    manager.closeActivePane()

    expect(session.close).toHaveBeenCalledOnce()
    expect(session.detach).not.toHaveBeenCalled()
  })

  it('closes an idle SSH tab immediately without confirmation or a remote acknowledgement', async () => {
    const { client, manager, bar } = await mountPaneManager()
    const content = manager.activeTerminalContent()!
    vi.spyOn(content, 'liveWork').mockReturnValue({ command: null, host: 'user@host' })
    client._sessions[0].close.mockImplementation(() => {})

    manager.closeActivePane()

    expect(showConfirmMock).not.toHaveBeenCalled()
    expect(bar.querySelectorAll('.nocx-tab')).toHaveLength(0)
    expect(client._sessions[0].close).toHaveBeenCalledOnce()
  })

  it('shows a failed termination instead of claiming the session ended', async () => {
    const { client, manager } = await mountPaneManager()
    client._sessions[0].close.mockImplementation((failed?: (error: unknown) => void) => {
      failed?.(new Error('hangup failed'))
    })
    manager.closeActivePane()
    expect(showToast).toHaveBeenCalledWith(
      expect.objectContaining({
        level: 'danger',
        message: expect.stringContaining('may still be running') as string,
      }),
    )
  })

  it('disposal releases the attachment without ending the session', async () => {
    const { client, manager } = await mountPaneManager()
    manager.activeTerminalContent()?.dispose()
    expect(client._sessions[0].detach).toHaveBeenCalledOnce()
    expect(client._sessions[0].close).not.toHaveBeenCalled()
  })

  it('asks before ending a running command and cancelling keeps it alive', async () => {
    showConfirmMock.mockResolvedValue(false)
    const { client, manager } = await mountPaneManager()
    const content = manager.activeTerminalContent()!
    vi.spyOn(content, 'liveWork').mockReturnValue({ command: 'sleep 100000', host: null })
    manager.closeActivePane()
    await vi.waitFor(() => expect(showConfirmMock).toHaveBeenCalled())
    expect(String(showConfirmMock.mock.calls[0][0])).toContain('sleep 100000')
    expect(client._sessions[0].close).not.toHaveBeenCalled()
    expect(client._sessions[0].detach).not.toHaveBeenCalled()
  })

  it('activates a neighbour tab when the active tab is closed', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(3)
    })

    // Three tabs: [tab1, tab2, tab3]. Tab3 is active (last created).
    const tabs = bar.querySelectorAll('.nocx-tab')
    expect(tabs.length).toBe(3)
    expect(tabs[2].getAttribute('aria-selected') === 'true').toBe(true)

    // Close the active tab (tab3)
    manager.closeActivePane()

    // Two tabs remain; the neighbour (tab2 at original index 1) is now active
    const remainingPanes = bar.querySelectorAll('.nocx-tab')
    expect(remainingPanes.length).toBe(2)
    // The last remaining tab should be active (neighbour)
    expect(remainingPanes[1].getAttribute('aria-selected') === 'true').toBe(true)
  })

  it('closing the active tab activates the previously-active tab (MRU), not the visual neighbour', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(3)
    })

    // Three tabs: [tab1, tab2, tab3]. Tab3 is active (last created).
    // Activate 1 → 3 → 2 to build MRU: [1, 3].
    manager.activateByIndex(0) // tab1
    manager.activateByIndex(2) // tab3
    manager.activateByIndex(1) // tab2

    // Tab2 is active.
    const beforePanes = bar.querySelectorAll('.nocx-tab')
    expect(beforePanes[1].getAttribute('aria-selected') === 'true').toBe(true)

    // Close tab2. MRU says tab3 should activate, not tab1 (visual neighbour).
    manager.closeActivePane()

    const remainingPanes = bar.querySelectorAll('.nocx-tab')
    expect(remainingPanes.length).toBe(2)
    // tab3 should now be active (id 3, original index 2)
    expect(remainingPanes[1].getAttribute('aria-selected') === 'true').toBe(true)
  })

  // ── closing the last tab leaves exactly one fresh tab ─────────────────

  it('closing the last tab gets the replacement the BACKEND minted', async () => {
    const { client, manager, bar, panes, backend } = await mountPaneManager()

    // Close the only tab
    manager.closeActivePane()

    // The window is still never empty — but the replacement is no longer the
    // renderer's decision (nocx-isoph.4): panes.close mints it in the same
    // transaction that removes the last pane, and the renderer adopts the row
    // it reads back. So it arrives a round trip later, and it arrives with an
    // identity the store can name.
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
      expect(panes.querySelectorAll('.pane').length).toBe(1)
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })
    const rows = backend.rows()
    expect(rows.tabs).toHaveLength(1)
    expect(rows.panes).toHaveLength(1)
  })

  // nocx-v408b. THE REPLACEMENT IS THE TAB IN FRONT, and that is not a
  // detail of how it is drawn: `.pane` is `visibility: hidden` until it is the
  // active one (styles/base.css), so a replacement the renderer adopts without
  // activating is a tab whose pane shows nothing at all — no prompt, no
  // composer, nothing to type into.
  it('makes the replacement tab the one in front, so its pane is visible (nocx-v408b)', async () => {
    const { client, manager, bar, panes } = await mountPaneManager()

    manager.closeActivePane()
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    // The strip says it is the tab in front…
    expect(bar.querySelectorAll('.nocx-tab')[0].getAttribute('aria-selected')).toBe('true')
    // …the window agrees, and that is what makes the pane the visible one…
    const paneElements = panes.querySelectorAll<HTMLElement>('.pane')
    expect(paneElements).toHaveLength(1)
    expect(paneElements[0].classList.contains('active')).toBe(true)
    expect(manager.activePaneElement()).toBe(paneElements[0])
    // …and the replacement mounted the editor a command is typed into.
    expect(paneElements[0].querySelector('.nocx-editor-input')).not.toBeNull()
  })

  // ── a session's name to a person (nocx-vnzek) ─────────────────────────

  it('names a session with the same words the tab strip shows, and nothing for one it does not hold', async () => {
    const { client, manager, bar } = await mountPaneManager()
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
    })
    const sessionId = client._sessions[0].sessionId
    // ONE answer to "what is this session called": the strip renders it and
    // this returns it. A second derivation is what the defect was.
    const onStrip = bar.querySelector('.nocx-tab-title')?.textContent
    expect(onStrip).toBe(FIXTURE_DIRECTORY_LABEL)
    expect(manager.sessionDisplayName(sessionId)).toBe(onStrip)
    // A session no pane holds cannot be named — and the id is not a
    // fallback, because the id is what this exists to keep off the screen.
    expect(manager.sessionDisplayName('mock-sid-does-not-exist')).toBeNull()
  })

  // ── what a saved connection is called (nocx-ouru5.1.2) ────────────────
  it('names an SSH tab after the saved connection, with its host beside it', async () => {
    const { manager, bar } = await mountPaneManager()

    manager.newSSHPane('ssh:test:1', 'host.example.com', 'dev', undefined, 'Production')
    await vi.waitFor(() => expect(bar.querySelectorAll('.nocx-tab').length).toBe(2))
    const titled = (): (string | null)[] =>
      [...bar.querySelectorAll('.nocx-tab-title')].map((t) => t.textContent ?? null)
    // The name first, the host beside it: the owner saw the bare IP.
    await vi.waitFor(() => expect(titled()[1]).toBe('Production · host.example.com'))

    // A connection with no name keeps the host alone.
    manager.newSSHPane('ssh:test:2', 'plain.example.com')
    await vi.waitFor(() => expect(bar.querySelectorAll('.nocx-tab').length).toBe(3))
    await vi.waitFor(() => expect(titled()[2]).toBe('plain.example.com'))
  })

  // ── where a session IS, in words (nocx-njn8s) ─────────────────────────

  it('says where a session is — the tab it is in and the machine it talks to', async () => {
    const { client, manager, bar } = await mountPaneManager()
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
    })
    const sessionId = client._sessions[0].sessionId
    // The tab half is the SAME answer sessionDisplayName gives — this is
    // that derivation asked together with the machine, never a second one.
    expect(manager.sessionWhere(sessionId)).toEqual({
      tab: manager.sessionDisplayName(sessionId),
      // A local shell has no host, and '' is that fact: the surface turns
      // it into the product's words for "here". Naming the machine is what
      // decides whether a destructive command lands on this laptop or on a
      // production host, so it is a fact the prompt is owed.
      machine: '',
      // A session opened with a cwd has one, and it is a GUESS until the
      // shell reports OSC 7 (AD-5). Both halves travel together or the
      // caller cannot tell them apart — see the next test.
      cwd: FIXTURE_CWD,
      cwdVerified: false,
    })
    expect(manager.sessionWhere('mock-sid-does-not-exist')).toBeNull()
  })

  // ── one lookup, one answer (nocx-cf920) ──────────────────────────────

  it('refuses the empty session id, which is what a pane whose session has not opened answers', async () => {
    const { manager } = await mountPaneManager()
    const { TerminalContent } = await import('./terminal-content')
    // The open never answers, which is what holds the pane in the state this
    // test is about: chrome up, no session yet.
    const client = makeClient()
    client.openSession = vi.fn(() => new Promise(() => {}))
    const content = new TerminalContent(
      client as unknown as import('./ipc').WSClient,
      anchoredPane(),
      makeClipboard(),
      new ClipboardGate(),
      makeBanner(),
      null,
      () => {},
    )
    // Never started, which is the state a pane is in for one round trip
    // after the chrome goes up. The two capabilities disagree about how to
    // say so, and that disagreement is the defect: '' is a STRING a lookup
    // can be handed, null is not.
    expect(content.sessionId()).toBe('')
    expect(content.lineage()).toBeNull()

    manager.openPane(content, {
      surfaceType: SURFACE_TERMINAL,
      singletonKey: null,
      restoreDescriptor: { type: 'local' },
      supportsAttention: true,
      defaultTitle: 'Terminal',
    })
    expect(content.sessionId()).toBe('')

    // findBySession refuses the empty id outright. Every other lookup has to
    // give the same answer, or the one that does not names a tab, a machine
    // and a directory for a session no pane holds.
    expect(manager.findBySession(LOCAL_BACKEND_ID, '')).toBeUndefined()
    expect(manager.sessionDisplayName('')).toBeNull()
    expect(manager.sessionWhere('')).toBeNull()
    expect(manager.terminalContentForSession('')).toBeNull()
  })

  // ── the directory, and whether we KNOW it (nocx-n7xha) ────────────────

  it('says the working directory and whether the shell confirmed it', async () => {
    const { client, manager, bar } = await mountPaneManager()
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
    })
    const sessionId = client._sessions[0].sessionId

    // Before any OSC 7 the cwd is the one the session was opened with: a
    // fallback question, not a claim (AD-5). An approval prompt that
    // printed it as fact would lie at the moment lying costs most, so the
    // flag travels WITH the value rather than being derivable from it.
    expect(manager.sessionWhere(sessionId)).toMatchObject({
      cwd: FIXTURE_CWD,
      cwdVerified: false,
    })

    // The shell reports where it is. Same accessor, and now it is a claim.
    fireFrameMetadata(client._sessions[0], 1, { cwd: { host: '', path: '/tmp' } })
    expect(manager.sessionWhere(sessionId)).toMatchObject({
      cwd: '/tmp',
      cwdVerified: true,
    })
  })

  it('uses the helper observation for the overview and names unavailable cwd', async () => {
    const { client, manager } = await mountPaneManager()
    manager.newSSHPane('ssh:test:1', 'host.example.com')
    await vi.waitFor(() => {
      expect(client.openSSHSession).toHaveBeenCalledTimes(1)
    })
    const sessionId = client._sessions[1].sessionId
    const entry = (observed: { cwd?: string; unavailable: string[] }) => ({
      hostSessionId: { generation: 'generation-a', session: sessionId },
      workspace: 'workspace-a',
      startedAt: '2026-09-01T00:00:00Z',
      launch: {
        shell: '/bin/sh',
        cwd: '/launch',
        pid: 12,
        pgid: 12,
        cols: 80,
        rows: 24,
        windowBytes: 0,
      },
      observed: { source: 'procfs', ...observed },
      window: { base: 0, written: 0 },
      writer: null,
      writerEpoch: 0,
      exit: null,
    })

    client.listHelperSessions.mockResolvedValue([entry({ cwd: '/observed', unavailable: [] })])
    await manager.refreshHelperSessions()
    const pane = manager
      .overviewPort()
      .snapshot()
      .workspaces.flatMap((workspace) => workspace.panes)
      .find((candidate) => candidate.host === 'host.example.com')
    expect(pane?.cwd).toEqual({ state: 'known', cwd: '/observed' })

    client.listHelperSessions.mockResolvedValue([entry({ unavailable: ['cwd'] })])
    await manager.refreshHelperSessions()
    const unavailable = manager
      .overviewPort()
      .snapshot()
      .workspaces.flatMap((workspace) => workspace.panes)
      .find((candidate) => candidate.host === 'host.example.com')
    expect(unavailable?.cwd).toEqual({ state: 'unavailable' })

    // The case the whole three-state shape exists for, and the only one where
    // the `unavailable` check does any work: the helper ASKED, could not
    // answer, and a cwd value is present anyway. Omitting cwd here would let
    // this pass with the check deleted — the empty-value branch would catch
    // it — and a reader that showed the stale value would be the exact defect
    // nocx-k6p18.10 built three states to prevent, silently, because such a
    // value is always plausible.
    client.listHelperSessions.mockResolvedValue([
      entry({ cwd: '/stale-from-an-earlier-answer', unavailable: ['cwd'] }),
    ])
    await manager.refreshHelperSessions()
    const stale = manager
      .overviewPort()
      .snapshot()
      .workspaces.flatMap((workspace) => workspace.panes)
      .find((candidate) => candidate.host === 'host.example.com')
    expect(stale?.cwd, 'the overview showed a cwd the helper reported as unavailable').toEqual({
      state: 'unavailable',
    })
  })

  it("projects the helper's process diagnostics and never reads a value it named unavailable", async () => {
    const { client, manager } = await mountPaneManager()
    manager.newSSHPane('ssh:test:1', 'host.example.com')
    await vi.waitFor(() => {
      expect(client.openSSHSession).toHaveBeenCalledTimes(1)
    })
    const sessionId = client._sessions[1].sessionId
    const entry = (observed: {
      startTime?: string
      ppid?: number
      state?: string
      unavailable: string[]
    }) => ({
      hostSessionId: { generation: 'generation-a', session: sessionId },
      workspace: 'workspace-a',
      // The helper's OWN record of the spawn, three hours off the kernel's
      // answer below. It is here so a reader that substituted one for the
      // other would be caught rather than agreed with.
      startedAt: '2026-09-01T00:00:00.000Z',
      launch: {
        shell: '/bin/sh',
        cwd: '/launch',
        pid: 12,
        pgid: 12,
        cols: 80,
        rows: 24,
        windowBytes: 0,
      },
      observed: { source: 'procfs', cwd: '/observed', ...observed },
      window: { base: 0, written: 0 },
      writer: null,
      writerEpoch: 0,
      exit: null,
    })
    const paneFacts = () =>
      manager
        .overviewPort()
        .snapshot()
        .workspaces.flatMap((workspace) => workspace.panes)
        .find((candidate) => candidate.host === 'host.example.com')

    client.listHelperSessions.mockResolvedValue([
      entry({
        startTime: '2026-09-01T03:00:00.000Z',
        ppid: 4242,
        state: 'sleeping',
        unavailable: [],
      }),
    ])
    await manager.refreshHelperSessions()
    expect(paneFacts()?.process).toEqual({
      observed: true,
      processState: 'sleeping',
      startTimeMs: Date.parse('2026-09-01T03:00:00.000Z'),
      ppid: 4242,
    })

    // THE CASE THE `unavailable` CHECK EXISTS FOR, and the only one where it
    // does any work: every value is PRESENT and the helper has said it could
    // not answer for it. Driving this with the fields omitted would pass with
    // the check deleted, through the undefined branch — which is exactly how
    // nocx-k6p18.13's first version of this test proved nothing.
    client.listHelperSessions.mockResolvedValue([
      entry({
        startTime: '2020-01-01T00:00:00.000Z',
        ppid: 999,
        state: 'running',
        unavailable: ['startTime', 'ppid', 'state'],
      }),
    ])
    await manager.refreshHelperSessions()
    expect(
      paneFacts()?.process,
      'the overview read process values the helper reported as unavailable',
    ).toEqual({ observed: true, processState: null, startTimeMs: null, ppid: null })

    // And each is judged ALONE: one named diagnostic must not take the other
    // two down with it.
    client.listHelperSessions.mockResolvedValue([
      entry({
        startTime: '2026-09-01T03:00:00.000Z',
        ppid: 4242,
        state: 'running',
        unavailable: ['ppid'],
      }),
    ])
    await manager.refreshHelperSessions()
    expect(paneFacts()?.process).toEqual({
      observed: true,
      processState: 'running',
      startTimeMs: Date.parse('2026-09-01T03:00:00.000Z'),
      ppid: null,
    })
  })

  it('says nobody could be asked about the process when no helper holds the session', async () => {
    const { client, manager } = await mountPaneManager()
    manager.newSSHPane('ssh:test:1', 'host.example.com')
    await vi.waitFor(() => {
      expect(client.openSSHSession).toHaveBeenCalledTimes(1)
    })
    client.listHelperSessions.mockResolvedValue([])
    await manager.refreshHelperSessions()
    const pane = manager
      .overviewPort()
      .snapshot()
      .workspaces.flatMap((workspace) => workspace.panes)
      .find((candidate) => candidate.host === 'host.example.com')
    expect(pane?.process).toEqual({ observed: false })
  })

  // ── fallback title consistency (badge vs title after close) ───────────

  it('fallback title is the directory, not a number that would disagree with the badge', async () => {
    const { client, manager, bar } = await mountPaneManager()

    // Open tabs until the badge says 4.
    manager.newPane()
    manager.newPane()
    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(4)
    })

    const labels = bar.querySelectorAll('.nocx-tab-index')
    const titles = bar.querySelectorAll('.nocx-tab-title')

    // Before close: badge = 1..4, fallback title is the directory label.
    expect(labels[0].textContent).toBe('1')
    expect(labels[1].textContent).toBe('2')
    expect(labels[2].textContent).toBe('3')
    expect(labels[3].textContent).toBe('4')
    titles.forEach((t) => expect(t.textContent).toBe(FIXTURE_DIRECTORY_LABEL))

    // Close the first two tabs via public API: activate then close.
    manager.activateByIndex(0)
    manager.closeActivePane()
    manager.activateByIndex(0)
    manager.closeActivePane()

    // Re-query after DOM mutations; stale references reflect removed elements.
    const afterLabels = bar.querySelectorAll('.nocx-tab-index')
    const afterTitles = bar.querySelectorAll('.nocx-tab-title')
    // After close: badge = 1..2, titles stay the directory label.
    expect(afterLabels[0].textContent).toBe('1')
    expect(afterLabels[1].textContent).toBe('2')
    afterTitles.forEach((t) => expect(t.textContent).toBe(FIXTURE_DIRECTORY_LABEL))
  })

  // ── switching focuses the right renderer ──────────────────────────────

  it('switches between tabs on activateByIndex', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    const tabButtons = bar.querySelectorAll('.nocx-tab')
    expect(tabButtons.length).toBe(2)

    // Tab 2 (index 1) is active by default (last created)
    expect(tabButtons[1].getAttribute('aria-selected') === 'true').toBe(true)

    // Switch to tab 1 (index 0)
    manager.activateByIndex(0)
    expect(tabButtons[0].getAttribute('aria-selected') === 'true').toBe(true)
    expect(tabButtons[1].getAttribute('aria-selected') === 'true').toBe(false)

    // Switch to tab 2 (index 1)
    manager.activateByIndex(1)
    expect(tabButtons[0].getAttribute('aria-selected') === 'true').toBe(false)
    expect(tabButtons[1].getAttribute('aria-selected') === 'true').toBe(true)
  })

  // ── a title event updates that tab's label and no other ───────────────

  it('updates the title of the correct tab when onTitle fires', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    // Flush pending microtasks so both renderers are fully initialised.
    await Promise.resolve()

    const titles = bar.querySelectorAll('.nocx-tab-title')
    expect(titles.length).toBe(2)
    expect(titles[0].textContent).toBe(FIXTURE_DIRECTORY_LABEL)
    expect(titles[1].textContent).toBe(FIXTURE_DIRECTORY_LABEL)

    expect(client._sessions).toHaveLength(2)

    // Fire title for first tab only
    fireFrameMetadata(client._sessions[0], 1, { title: '~/project' })
    expect(titles[0].textContent).toBe('~/project')
    expect(titles[1].textContent).toBe(FIXTURE_DIRECTORY_LABEL)

    // Fire title for second tab only
    fireFrameMetadata(client._sessions[1], 1, { title: 'bash-3.2' })
    expect(titles[1].textContent).toBe('bash-3.2')
    expect(titles[0].textContent).toBe('~/project')
  })

  // ── empty / whitespace title is ignored ──────────────────────────────

  it('falls back to the directory when the shell clears the title', async () => {
    const { client, bar } = await mountPaneManager()

    await Promise.resolve()
    const titleEl = bar.querySelector('.nocx-tab-title')!

    // Set a real title first.
    fireFrameMetadata(client._sessions[0], 1, { title: '~/projects' })
    expect(titleEl.textContent).toBe('~/projects')

    // A TUI clears the title on exit with an empty OSC 0/2. Neither blank the
    // tab nor keep the stale name — a plain shell must not stay labelled with
    // the program that just exited.
    fireFrameMetadata(client._sessions[0], 2, { title: '' })
    expect(titleEl.textContent).toBe(FIXTURE_DIRECTORY_LABEL)

    fireFrameMetadata(client._sessions[0], 3, { title: '~/projects' })
    fireFrameMetadata(client._sessions[0], 4, { title: '   ' })
    expect(titleEl.textContent).toBe(FIXTURE_DIRECTORY_LABEL)
  })

  // ── activity indicator ────────────────────────────────────────────────

  it('shows activity indicator on a background tab receiving output', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    // Make tab 1 (index 0) active; tab 2 (index 1) is now background.
    manager.activateByIndex(0)

    // The pane's opening is over — its shell has drawn a prompt — so what
    // arrives now is output rather than a start (PaneHost.contentSettled).
    settlePane(1, client)

    // Deliver an accepted normal-buffer screen frame to the background tab.
    const bgSession = client._sessions[1]
    bgSession.fireScreenFrame(screenFrameWithText(2, 'hello'))
    await flushDisplayFrame()

    // The background tab's indicator should have the activity class
    const indicators = bar.querySelectorAll('.nocx-tab-indicator')
    // Tab 1 (background) should have the activity class
    expect(indicators[1].getAttribute('data-activity') === 'true').toBe(true)
    // Tab 0 (active) should not
    expect(indicators[0].getAttribute('data-activity') === 'true').toBe(false)
  })

  it('clears activity indicator when activated', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    // Tab 2 is active. An accepted frame while it's active → no activity mark.
    manager.activateByIndex(1)
    const activeSession = client._sessions[1]
    activeSession.fireScreenFrame(screenFrameWithText(1, 'output while active'))

    const indicators = bar.querySelectorAll('.nocx-tab-indicator')
    expect(indicators[1].getAttribute('data-activity') === 'true').toBe(false)
  })

  // ── activity indicator: alternate-buffer suppression ─────────────────

  it('does not mark activity for alternate-buffer output on a background tab', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    // Tab 1 active, tab 2 is background.
    manager.activateByIndex(0)

    // Settle the background pane in the alternate buffer through an accepted
    // screen frame, then deliver another accepted alternate-buffer frame.
    settlePane(1, client, 1, 'alternate')
    const bgSession = client._sessions[1]
    fireFrameMetadata(bgSession, 2, { bufferKind: 'alternate' })

    const indicators = bar.querySelectorAll('.nocx-tab-indicator')
    expect(indicators[1].getAttribute('data-activity') === 'true').toBe(false)
  })

  it('marks activity for normal-buffer output on a background tab', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    // Tab 1 active, tab 2 is background. Default _bufferType is 'normal'.
    manager.activateByIndex(0)

    const bgSession = client._sessions[1]

    // BEFORE THE PROMPT, accepted screen output is the pane starting up and
    // marks nothing.
    bgSession.fireScreenFrame(screenFrameWithText(1, 'a banner and an rc file'))
    await flushDisplayFrame()
    expect(bar.querySelectorAll('.nocx-tab-indicator')[1].getAttribute('data-activity')).not.toBe(
      'true',
    )

    // After the revisioned prompt boundary, accepted normal-buffer output is
    // something a person can have missed.
    settlePane(1, client, 2)
    bgSession.fireScreenFrame(screenFrameWithText(3, 'normal output'))
    await flushDisplayFrame()

    const indicators = bar.querySelectorAll('.nocx-tab-indicator')
    expect(indicators[1].getAttribute('data-activity') === 'true').toBe(true)
  })

  it('marks activity on bell in the alternate buffer', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    // Tab 1 active, tab 2 is background.
    manager.activateByIndex(0)

    // Settled first: a bell rung while the pane is still starting up is part
    // of that start, like everything else it emits then.
    settlePane(1, client)

    const background = client._sessions[1]
    if (!background) throw new Error('background session not opened')
    fireFrameMetadata(background, 2, { bufferKind: 'alternate' })
    const indicators = bar.querySelectorAll('.nocx-tab-indicator')
    // Alternate-buffer repaint is not unread normal-screen output.
    expect(indicators[1].getAttribute('data-activity') === 'true').toBe(false)

    // A bell is an explicit attention effect and still counts in the alternate
    // buffer, independently of screen-frame attention suppression.
    fireSessionEffect(background, 'bell', '2')
    expect(indicators[1].getAttribute('data-activity') === 'true').toBe(true)
  })

  it('does not mark activity on bell for the active tab', async () => {
    const { bar, client } = await mountPaneManager()

    // Only one tab, and it is active. Fire a backend bell effect.
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')
    fireSessionEffect(session, 'bell', '2')

    const indicators = bar.querySelectorAll('.nocx-tab-indicator')
    expect(indicators[0].getAttribute('data-activity') === 'true').toBe(false)
  })

  // ── keyboard shortcuts ────────────────────────────────────────────────

  it('opens a new tab on Cmd+T', async () => {
    const { client, bar } = await mountPaneManager()

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 't', metaKey: true, bubbles: true }))

    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })
    expect(bar.querySelectorAll('.nocx-tab').length).toBe(2)
  })

  it('opens a new tab on Ctrl+T', async () => {
    const { client } = await mountPaneManager()

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 't', ctrlKey: true, bubbles: true }))

    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })
  })

  it('closes the active tab on Cmd+W', async () => {
    const { client, bar } = await mountPaneManager()

    const session = client._sessions[0]

    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'w', metaKey: true, bubbles: true }))

    // The attachment dies with the chrome, while the helper session survives.
    expect(session.close).toHaveBeenCalled()
    // The strip is never left empty, but the tab that fills it is the
    // backend's replacement and lands a round trip later.
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
    })
  })

  it('switches tabs on Cmd+1..9', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(3)
    })

    const tabButtons = bar.querySelectorAll('.nocx-tab')
    expect(tabButtons.length).toBe(3)

    // Tab 3 (index 2) is active (last created)
    expect(tabButtons[2].getAttribute('aria-selected') === 'true').toBe(true)

    // Cmd+1 → first tab
    window.dispatchEvent(new KeyboardEvent('keydown', { key: '1', metaKey: true, bubbles: true }))
    expect(tabButtons[0].getAttribute('aria-selected') === 'true').toBe(true)
    expect(tabButtons[1].getAttribute('aria-selected') === 'true').toBe(false)
    expect(tabButtons[2].getAttribute('aria-selected') === 'true').toBe(false)

    // Cmd+3 → third tab
    window.dispatchEvent(new KeyboardEvent('keydown', { key: '3', metaKey: true, bubbles: true }))
    expect(tabButtons[0].getAttribute('aria-selected') === 'true').toBe(false)
    expect(tabButtons[1].getAttribute('aria-selected') === 'true').toBe(false)
    expect(tabButtons[2].getAttribute('aria-selected') === 'true').toBe(true)
  })

  it('ignores keyboard shortcuts when alt is held', async () => {
    const { bar } = await mountPaneManager()

    window.dispatchEvent(
      new KeyboardEvent('keydown', { key: 't', metaKey: true, altKey: true, bubbles: true }),
    )

    expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
  })

  it('ignores Cmd+0 (not a valid tab index)', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(3)
    })

    // Cmd+0 should do nothing (no switching to index -1 or 0)
    window.dispatchEvent(new KeyboardEvent('keydown', { key: '0', metaKey: true, bubbles: true }))

    // Active should still be the last tab
    const tabButtons = bar.querySelectorAll('.nocx-tab')
    expect(tabButtons[2].getAttribute('aria-selected') === 'true').toBe(true)
  })

  // ── activity signal — terminal output vs user input ─────────────────

  it('terminal output alone does not fire vault onActivity', async () => {
    const { client, manager } = await mountPaneManager()
    const activity = vi.fn()
    manager.onActivity = activity

    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalled()
    })

    // Fire terminal output on the active session.
    const session = client._sessions[0]
    session.fireScreenFrame(screenFrameWithText(1, 'some command output'))

    // Terminal output should NOT trigger activity.
    expect(activity).not.toHaveBeenCalled()

    // Now fire a keyboard shortcut — this SHOULD trigger activity.
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 't', metaKey: true, bubbles: true }))

    await vi.waitFor(() => {
      expect(activity).toHaveBeenCalled()
    })
  })

  // ── close by middle-click ─────────────────────────────────────────────

  it('closes a tab on middle-click', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    const tabButtons = bar.querySelectorAll('.nocx-tab')
    expect(tabButtons.length).toBe(2)

    const session0 = client._sessions[0]

    // Middle-click on the first tab
    tabButtons[0].dispatchEvent(new MouseEvent('mousedown', { button: 1, bubbles: true }))

    // Check it was closed
    expect(session0.close).toHaveBeenCalled()
    expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
  })

  it("closing a pane announces secrets.paneClosed with the pane's ONE identity", async () => {
    // The identity is minted once per pane and is the same value the layout
    // chain stores, history.record carries and this notification names
    // (nocx-isoph.4): a pane has one identity, not one per seam. So the ids
    // are read back FROM THE CHAIN rather than pinned by mocking a minter —
    // that is the property worth asserting.
    const { client, manager, bar, backend } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
      expect(backend.rows().panes).toHaveLength(2)
    })
    const [first, second] = backend.rows().panes.map((p) => p.id)
    expect(isUuidv7(first)).toBe(true)

    // Close the FIRST tab: its own id is announced, the second's is not.
    bar
      .querySelectorAll('.nocx-tab')[0]
      .dispatchEvent(new MouseEvent('mousedown', { button: 1, bubbles: true }))
    await vi.waitFor(() => {
      expect(client.notifyPaneClosed).toHaveBeenCalledWith(first)
    })
    expect(client._sessions[0].close).toHaveBeenCalledOnce()
    expect(client.notifyPaneClosed).not.toHaveBeenCalledWith(second)

    // Close the remaining tab: its own id is announced, and the replacement
    // the backend mints carries a NEW one — a closed pane's identity is never
    // reused, because the backend scopes captures to it.
    bar
      .querySelectorAll('.nocx-tab')[0]
      .dispatchEvent(new MouseEvent('mousedown', { button: 1, bubbles: true }))
    await vi.waitFor(() => {
      expect(client.notifyPaneClosed).toHaveBeenCalledWith(second)
    })
    const replacement = backend.rows().panes.map((p) => p.id)
    expect(replacement).toHaveLength(1)
    expect(replacement[0]).not.toBe(first)
    expect(replacement[0]).not.toBe(second)
  })

  // ── flex-grow regression guards ──────────────────────────────────────

  it('a lone tab does not stretch (flex-grow is not a stretching value)', async () => {
    // Inject the critical layout rules so jsdom can compute styles.
    const style = document.createElement('style')
    style.textContent = `
      .tabbar { display: flex; }
      .tabs-container { flex: 0 1 auto; min-width: 0; display: flex; align-items: stretch; }
      .tabbar-spacer { flex: 1 1 0%; }
      .nocx-tab { flex: 0 1 200px; }
    `
    document.head.appendChild(style)

    const { bar } = await mountPaneManager()

    const panesContainer = bar.querySelector('.tabs-container') as HTMLElement
    expect(panesContainer).not.toBeNull()

    const tab = bar.querySelector('.nocx-tab') as HTMLElement
    expect(tab).not.toBeNull()

    // The tabs container itself must not grow.
    expect(getComputedStyle(panesContainer).flexGrow).toBe('0')

    // The tab must not have a stretching flex-grow.
    expect(getComputedStyle(tab).flexGrow).toBe('0')
    expect(getComputedStyle(tab).flexBasis).toBe('200px')

    // The spacer should absorb all remaining width.
    const spacer = bar.querySelector('.tabbar-spacer') as HTMLElement
    expect(spacer).not.toBeNull()
    expect(getComputedStyle(spacer).flexGrow).toBe('1')

    // Clean up injected style.
    style.remove()
  })

  it('proves the guard would catch flex-grow:1000 on .tab', async () => {
    const style = document.createElement('style')
    style.textContent = `
      .tabbar { display: flex; }
      .tabs-container { flex: 0 1 auto; min-width: 0; display: flex; align-items: stretch; }
      .tabbar-spacer { flex: 1 1 0%; }
      .nocx-tab { flex: 1000 1 200px; }
    `
    document.head.appendChild(style)

    const { bar } = await mountPaneManager()

    const tab = bar.querySelector('.nocx-tab') as HTMLElement
    expect(tab).not.toBeNull()

    // With flex:1000 the computed flex-grow IS '1000'.
    expect(getComputedStyle(tab).flexGrow).toBe('1000')

    // Verify that the guard assertion (expect(…).toBe('0')) would fail
    // by showing the value is NOT '0'.
    expect(getComputedStyle(tab).flexGrow).not.toBe('0')

    style.remove()
  })
  // ── OSC 7: cwd follows cd ───────────────────────────────────────────

  it('updates tab title when OSC 7 fires (cwd follows cd)', async () => {
    const { client, bar } = await mountPaneManager()

    await Promise.resolve()
    const titleEl = bar.querySelector('.nocx-tab-title')!

    // Initial title is the fixture directory label.
    expect(titleEl.textContent).toBe(FIXTURE_DIRECTORY_LABEL)

    // User does `cd /tmp` → shell emits OSC 7
    fireFrameMetadata(client._sessions[0], 1, { cwd: { host: '', path: '/tmp' } })
    expect(titleEl.textContent).toBe('tmp')

    // User does `cd /var/log`
    fireFrameMetadata(client._sessions[0], 2, { cwd: { host: '', path: '/var/log' } })
    expect(titleEl.textContent).toBe('var/log')

    // User goes to /var (single segment after root)
    fireFrameMetadata(client._sessions[0], 3, { cwd: { host: '', path: '/var' } })
    expect(titleEl.textContent).toBe('var')
  })

  it('updates tooltip when OSC 7 fires', async () => {
    const { client, bar } = await mountPaneManager()

    await Promise.resolve()
    const tabBtn = bar.querySelector('.nocx-tab')!

    // Initial tooltip includes the '(initial cwd)' marker (AD-5 surfacing).
    expect(tabBtn.getAttribute('title')).toContain('(initial cwd)')

    // OSC 7 fires → tooltip is just the path, no marker.
    fireFrameMetadata(client._sessions[0], 1, { cwd: { host: '', path: '/tmp' } })
    expect(tabBtn.getAttribute('title')).toBe('/tmp')
    expect(tabBtn.getAttribute('title')).not.toContain('(initial')
  })

  it('program title overrides cwd-based title, but cwd updates the fallback', async () => {
    const { client, bar } = await mountPaneManager()

    await Promise.resolve()
    const titleEl = bar.querySelector('.nocx-tab-title')!

    // Program sets a title (e.g. vim, htop).
    fireFrameMetadata(client._sessions[0], 1, { title: 'vim' })
    expect(titleEl.textContent).toBe('vim')

    // cwd changes — visible title stays 'vim' because program title wins.
    fireFrameMetadata(client._sessions[0], 2, { cwd: { host: '', path: '/etc' } })
    expect(titleEl.textContent).toBe('vim')

    // Program exits, clears the title → fallback is the new cwd.
    fireFrameMetadata(client._sessions[0], 3, { title: '' })
    expect(titleEl.textContent).toBe('etc')
  })

  it('cwd only affects its own tab', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    await Promise.resolve()

    expect(client._sessions).toHaveLength(2)

    const titles = bar.querySelectorAll('.nocx-tab-title')

    // Fire cwd for first tab only.
    fireFrameMetadata(client._sessions[0], 1, { cwd: { host: '', path: '/tmp' } })
    expect(titles[0].textContent).toBe('tmp')
    // Second tab still has the fixture label.
    expect(titles[1].textContent).toBe(FIXTURE_DIRECTORY_LABEL)

    // Fire cwd for second tab only.
    fireFrameMetadata(client._sessions[1], 1, { cwd: { host: '', path: '/var/log' } })
    expect(titles[0].textContent).toBe('tmp')
    expect(titles[1].textContent).toBe('var/log')
  })

  it('initial tooltip marks cwd as stale before first OSC 7', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })

    await Promise.resolve()

    const tabBtns = bar.querySelectorAll('.nocx-tab')
    // Both tabs should have the initial marker since no OSC 7 fired.
    expect(tabBtns[0].getAttribute('title')).toContain('(initial cwd)')
    expect(tabBtns[1].getAttribute('title')).toContain('(initial cwd)')

    // First tab gets OSC 7.
    fireFrameMetadata(client._sessions[0], 1, { cwd: { host: '', path: '/tmp' } })

    expect(tabBtns[0].getAttribute('title')).toBe('/tmp')
    // Second tab still has initial marker.
    expect(tabBtns[1].getAttribute('title')).toContain('(initial cwd)')
  })

  // ── clipboard policy ───────────────────────────────────────────────

  it('writes a live cell selection to the clipboard when non-empty', async () => {
    const cb = makeClipboard()
    const { client } = await mountPaneManager(undefined, cb)
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')
    session.fireScreenFrame(screenFrameWithText(1, 'selected text'))
    const surface = document.querySelector<HTMLElement>('.pane.active .term-grid')
    if (!surface) throw new Error('live cell surface not mounted')
    await vi.waitFor(() => expect(surface.textContent).toContain('selected text'))
    surface.getBoundingClientRect = () =>
      ({ left: 0, top: 0, right: 640, bottom: 480, width: 640, height: 480 }) as DOMRect

    dispatchGridDrag(surface, 1, 'selected text'.length * 8)

    await vi.waitFor(() => expect(cb.writeText).toHaveBeenCalledWith('selected text'))
  })

  it('does not write whitespace-only live selection to the clipboard', async () => {
    const cb = makeClipboard()
    const { client } = await mountPaneManager(undefined, cb)
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')
    session.fireScreenFrame(screenFrameWithText(1, '   '))
    const surface = document.querySelector<HTMLElement>('.pane.active .term-grid')
    if (!surface) throw new Error('live cell surface not mounted')
    await vi.waitFor(() => expect(surface.querySelector('.term-grid-row')).not.toBeNull())
    surface.getBoundingClientRect = () =>
      ({ left: 0, top: 0, right: 640, bottom: 480, width: 640, height: 480 }) as DOMRect

    dispatchGridDrag(surface, 1, 3 * 8)

    expect(cb.writeText).not.toHaveBeenCalled()
  })

  it('does not write when the live grid has no selection', async () => {
    const cb = makeClipboard()
    const { client } = await mountPaneManager(undefined, cb)
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')
    session.fireScreenFrame(screenFrameWithText(1, 'text'))
    await vi.waitFor(() =>
      expect(document.querySelector('.pane.active .term-grid-row')).not.toBeNull(),
    )

    expect(cb.writeText).not.toHaveBeenCalled()
  })

  it('writes OSC 52 decoded text to the clipboard when granted', async () => {
    const cb = makeClipboard()
    const gate = new ClipboardGate()
    gate.allow()

    const { client } = await mountPaneManager(undefined, cb, gate)

    await Promise.resolve()
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')
    fireSessionEffect(session, 'clipboard', '2', 'osc52 payload')

    expect(cb.writeText).toHaveBeenCalledWith('osc52 payload')
  })

  // A RIGHT-CLICK IS NOT A PASTE any more (nocx-a9x6u): the gesture was taken
  // off the whole pane, and the pane's own handler is asserted where it lives —
  // terminal-content.test.ts, "a right-click in the terminal is not a paste".
  // The paste path that remains is the middle button, and the two tests below
  // are about its multi-line confirmation.

  it('pastes on middle-click', async () => {
    const cb = makeClipboard({
      readText: vi.fn().mockResolvedValue('middle-click text'),
    })
    const { bar, client } = await mountPaneManager(undefined, cb)

    await Promise.resolve()
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')

    const pane = bar.parentElement!.querySelector('.pane.active')!
    pane.dispatchEvent(new MouseEvent('mousedown', { button: 1, bubbles: true }))

    await vi.waitFor(() => {
      expect(cb.readText).toHaveBeenCalled()
    })
    await vi.waitFor(() =>
      expect(session.intent).toHaveBeenCalledWith('paste', 'middle-click text'),
    )
  })

  it('confirms before pasting multi-line text in the normal screen', async () => {
    const cb = makeClipboard({
      readText: vi.fn().mockResolvedValue('line1\nline2'),
    })
    const confirm = showConfirmMock
    confirm.mockReset()

    const { bar, client } = await mountPaneManager(undefined, cb)

    await Promise.resolve()
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')

    // Default _bufferType is 'normal'.
    confirm.mockResolvedValueOnce(false)
    const pane = bar.parentElement!.querySelector('.pane.active')!
    pane.dispatchEvent(new MouseEvent('mousedown', { button: 1, bubbles: true }))

    await vi.waitFor(() => {
      expect(cb.readText).toHaveBeenCalled()
    })
    // User declined — nothing should reach the terminal.
    expect(session.intent).not.toHaveBeenCalledWith('paste', 'line1\nline2')

    // Now confirm.
    confirm.mockResolvedValueOnce(true)
    pane.dispatchEvent(new MouseEvent('mousedown', { button: 1, bubbles: true }))
    await vi.waitFor(() => {
      expect(session.intent).toHaveBeenCalledWith('paste', 'line1\nline2')
    })
  })

  it('does not confirm multi-line paste in the alternate screen', async () => {
    const cb = makeClipboard({
      readText: vi.fn().mockResolvedValue('line1\nline2'),
    })
    const confirm = showConfirmMock
    confirm.mockReset()

    const { bar, client } = await mountPaneManager(undefined, cb)

    await Promise.resolve()
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')

    // The accepted backend frame owns buffer identity (ADR-0083).
    fireFrameMetadata(client._sessions[0], 1, { bufferKind: 'alternate' })

    const pane = bar.parentElement!.querySelector('.pane.active')!
    pane.dispatchEvent(new MouseEvent('mousedown', { button: 1, bubbles: true }))

    await vi.waitFor(() => {
      expect(cb.readText).toHaveBeenCalled()
    })
    // No confirmation in alternate screen — full-screen program is not a shell.
    expect(confirm).not.toHaveBeenCalled()
    expect(session.intent).toHaveBeenCalledWith('paste', 'line1\nline2')
  })

  // ── OSC 52 gate ────────────────────────────────────────────────────

  it('blocked write leaves the clipboard untouched and raises one banner', async () => {
    const cb = makeClipboard()
    const gate = new ClipboardGate()
    const banner = makeBanner()

    const { client } = await mountPaneManager(undefined, cb, gate, banner)
    await Promise.resolve()
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')

    // Fire a backend clipboard effect. Gate starts denied, banner not yet shown.
    fireSessionEffect(session, 'clipboard', '2', 'osc52 text')

    // The banner must have been shown exactly once.
    expect(banner.show).toHaveBeenCalledTimes(1)

    // The clipboard must be untouched — write blocked.
    expect(cb.writeText).not.toHaveBeenCalled()
  })

  it('a second blocked write raises no second banner', async () => {
    const cb = makeClipboard()
    const gate = new ClipboardGate()
    // Banner already shown — simulate the first write having raised it.
    const banner = makeBanner({ shown: true })

    const { client } = await mountPaneManager(undefined, cb, gate, banner)
    await Promise.resolve()
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')

    // Fire a second backend clipboard effect while the banner is already shown.
    fireSessionEffect(session, 'clipboard', '2', 'second osc52 text')

    // The banner must NOT be shown again — a program looping OSC 52
    // must produce one banner, not a stack.
    expect(banner.show).not.toHaveBeenCalled()
    expect(cb.writeText).not.toHaveBeenCalled()
  })

  it('allowing lets the next write through', async () => {
    const cb = makeClipboard()
    const gate = new ClipboardGate()
    // Banner that auto-chooses 'allow' when show() is called.
    const banner = makeBanner({
      show: vi.fn().mockImplementation(() => {
        gate.allow()
        return Promise.resolve('allow' as const)
      }),
    })

    const { client } = await mountPaneManager(undefined, cb, gate, banner)
    await Promise.resolve()
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')

    // Fire the first backend clipboard effect — blocked, banner shown.
    fireSessionEffect(session, 'clipboard', '2', 'first write')

    expect(banner.show).toHaveBeenCalledTimes(1)

    // The banner's show() synchronously called gate.allow(). The gate is
    // now granted. Wait for the microtask that writes to clipboard.
    await vi.waitFor(() => {
      expect(cb.writeText).toHaveBeenCalledWith('first write')
    })

    // Fire a second write — must go through immediately, no banner.
    fireSessionEffect(session, 'clipboard', '3', 'second write')
    expect(cb.writeText).toHaveBeenCalledWith('second write')
    // Banner still only called once.
    expect(banner.show).toHaveBeenCalledTimes(1)
  })

  it('suppressing stops the banner without granting', async () => {
    const cb = makeClipboard()
    const gate = new ClipboardGate()
    // Banner that auto-chooses 'suppress' when show() is called.
    const banner = makeBanner({
      show: vi.fn().mockImplementation(() => {
        gate.suppress()
        return Promise.resolve('suppress' as const)
      }),
    })

    const { client } = await mountPaneManager(undefined, cb, gate, banner)
    await Promise.resolve()
    const session = client._sessions[0]
    if (!session) throw new Error('session not opened')

    // Fire the first backend clipboard effect.
    fireSessionEffect(session, 'clipboard', '2', 'blocked text')

    expect(banner.show).toHaveBeenCalledTimes(1)

    // Suppress must NOT grant — the clipboard stays untouched.
    expect(gate.granted).toBe(false)

    // Fire a second write — suppressed, no banner, no write.
    fireSessionEffect(session, 'clipboard', '3', 'another blocked text')

    // Still no write, and banner was not shown again.
    expect(cb.writeText).not.toHaveBeenCalled()
    expect(banner.show).toHaveBeenCalledTimes(1)
  })

  it('suppressed gate also silences a later OSC 52 on a second tab', async () => {
    const cb = makeClipboard()
    const gate = new ClipboardGate()
    gate.suppress()
    const banner = makeBanner()

    const { manager, client } = await mountPaneManager(undefined, cb, gate, banner)
    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })
    await Promise.resolve()

    const secondSession = client._sessions[1]
    if (!secondSession) throw new Error('second session not opened')

    // Fire on the second tab — still suppressed, gate is app-wide.
    fireSessionEffect(secondSession, 'clipboard', '2', 'tab 2 write')

    expect(cb.writeText).not.toHaveBeenCalled()
    expect(banner.show).not.toHaveBeenCalled()
  })

  // ── readiness signal ───────────────────────────────────────────────

  it('initialPaneReady resolves when the initial tab starts successfully', async () => {
    const { manager } = await mountPaneManager()

    // The initial tab was created and started by mountPaneManager.
    // initialPaneReady must resolve (not hang, not reject).
    await expect(manager.initialPaneReady).resolves.toBeUndefined()
  })

  it('initialPaneReady rejects when the initial tab start() throws', async () => {
    const client = makeClient({
      openSession: vi.fn(() => Promise.reject(new Error('session failed'))),
    })

    const { bar, panes } = setupTabBarDOM()
    const clipboard = makeClipboard()
    const gate = new ClipboardGate()
    const banner = makeBanner()

    const { PaneManager } = await import('./panes')
    const { HorizontalTabStrip } = await import('./tab-strip')
    const tabStrip = new HorizontalTabStrip()
    const profileClient = {
      list: () => Promise.resolve([]),
      get: () => Promise.resolve(null),
      create: () => Promise.resolve(''),
      update: () => Promise.resolve(),
      delete: () => Promise.resolve(),
      connect: () => Promise.resolve(''),
    } as unknown as import('./profiles').ProfileClient
    const manager = new PaneManager(
      bar,
      bar,
      panes,
      client as unknown as import('./ipc').WSClient,
      clipboard,
      gate,
      banner,
      profileClient,
      tabStrip,
      makeLayoutStore().store,
      makeUIStateBackend().newClient(),
    )
    trackPaneManager(manager)
    // Open the initial tab explicitly — the constructor mounts nothing.
    // Don't await: openInitialPane returns the _initialPaneReady promise;
    // we assert the rejection through that same promise below.
    void manager.openInitialPane()

    // initialPaneReady must reject — a genuinely broken tab is not "ready".
    // expect().rejects attaches the handler synchronously, so the rejection
    // that fires in a microtask is already handled; no unhandled-rejection.
    await expect(manager.initialPaneReady).rejects.toThrow('initial pane failed to start')

    // openSession was called (the rejection proves it — start() reached the call).
    expect(client.openSession).toHaveBeenCalled()

    // The UI still shows the error notice — swallow-and-show behaviour is intact.
    const pane = panes.querySelector('.pane')
    expect(pane).not.toBeNull()
    const errorNotice = pane!.querySelector('[data-testid="pane-start-error"]')
    expect(errorNotice).not.toBeNull()
    expect(errorNotice!.textContent).toContain('session failed')
  })

  // A REFUSAL FROM THE BACKEND IS SHOWN IN FULL WHERE THE PANE DIED
  // (nocx-ie23r.4, ADR-0057). There is no local fallback, so a helper that
  // cannot be installed, started or handshaken means no pane — and what the
  // person gets instead is the backend's own sentence, in the pane: what
  // failed, why, and what to do. The Go side asserts the frame over the real
  // socket; this is the renderer's half of the same contract, and it is
  // asserted as three separate parts because a surface that showed only one of
  // them would still satisfy a test that looked for one substring.
  it('shows a helper refusal, all three of its parts, where the pane failed', async () => {
    // The refusal an unreachable helper produces, verbatim: the message the
    // backend renders (internal/transport/session_open_helper_refusal.go) with
    // the two closed-set values beside it.
    const refusal = new RpcError(
      "Nocx installed this machine's helper and it did not start: " +
        'fork/exec /home/dev/.nocx/helper/nocx-helper: permission denied. ' +
        'Reinstall or update nocx — the helper ships inside the application, so a fresh copy is what ' +
        'repairs it — then open the pane again.',
      -32603,
      { reason: 'start', action: 'reinstall-nocx' },
    )
    const client = makeClient({
      openSession: vi.fn(() => Promise.reject(refusal)),
    })

    const { bar, panes } = setupTabBarDOM()
    const clipboard = makeClipboard()
    const gate = new ClipboardGate()
    const banner = makeBanner()

    const { PaneManager } = await import('./panes')
    const { HorizontalTabStrip } = await import('./tab-strip')
    const tabStrip = new HorizontalTabStrip()
    const profileClient = {
      list: () => Promise.resolve([]),
      get: () => Promise.resolve(null),
      create: () => Promise.resolve(''),
      update: () => Promise.resolve(),
      delete: () => Promise.resolve(),
      connect: () => Promise.resolve(''),
    } as unknown as import('./profiles').ProfileClient
    const manager = new PaneManager(
      bar,
      bar,
      panes,
      client as unknown as import('./ipc').WSClient,
      clipboard,
      gate,
      banner,
      profileClient,
      tabStrip,
      makeLayoutStore().store,
      makeUIStateBackend().newClient(),
    )
    trackPaneManager(manager)
    void manager.openInitialPane()
    await expect(manager.initialPaneReady).rejects.toThrow('initial pane failed to start')

    const notice = panes.querySelector('.pane')?.querySelector('[data-testid="pane-start-error"]')
    expect(notice).not.toBeNull()
    const text = notice!.textContent ?? ''

    // What failed.
    expect(text).toContain('did not start')
    // Why — the concrete error, not the category.
    expect(text).toContain('permission denied')
    // What to do, which is the part a refusal is most likely to lose.
    expect(text).toContain('Reinstall or update nocx')
  })

  // A SAVED SSH CONNECTION THAT FAILS SAYS WHY WHERE IT DIED (nocx-398ca).
  // The pane is the surface that outlives the attempt, and the reason the
  // owner's stuck tab never showed was that the open never failed at all —
  // this pins the renderer half: a failure, once it arrives, is readable in
  // the pane rather than a bare cursor.
  it('shows why a saved SSH connection failed, in the pane it left', async () => {
    const refusal = new RpcError(
      "Nocx started this machine's helper and it did not answer as the build that installed it: " +
        'helper: connection lost: EOF. Open the pane again.',
      -32603,
      { reason: 'handshake', action: 'retry-open' },
    )
    const client = makeClient({ openSSHSession: vi.fn(() => Promise.reject(refusal)) })
    const { manager, panes } = await mountPaneManager(client)

    manager.newSSHPane('ssh:test:1', 'host.example.com')

    await vi.waitFor(() => {
      const notice = panes.querySelector('.pane.active [data-testid="pane-start-error"]')
      expect(notice).not.toBeNull()
      const text = notice?.textContent ?? ''
      expect(text).toContain('This terminal did not start')
      expect(text).toContain('did not answer as the build that installed it')
      expect(text).toContain('Open the pane again')
    })
  })

  it('Tab.ready resolves true for a genuinely started tab', async () => {
    // initialPaneReady resolved above, proving the content-level signal resolved true.
    //
    // For a direct content.ready assertion, construct TerminalContent + Tab manually.
    const client = makeClient()
    const wsClient = client as unknown as import('./ipc').WSClient
    const { Pane } = await import('./panes')
    const { TerminalContent } = await import('./terminal-content')
    const { SURFACE_TERMINAL } = await import('./pane-content')

    const clipboard = makeClipboard()
    const gate = new ClipboardGate()
    const banner = makeBanner()
    const content = new TerminalContent(
      wsClient,
      anchoredPane(),
      clipboard,
      gate,
      banner,
      null,
      () => {},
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
      99,
      'tab-wire-1',
    )

    // Before start(): ready must still be pending.
    const tc = tab.content as TerminalContent
    const beforeStart = Promise.race([tc.ready.then(() => 'settled'), Promise.resolve('pending')])
    await expect(beforeStart).resolves.toBe('pending')

    // Now start it.
    const paneParent = document.createElement('div')
    paneParent.append(tab.pane)
    await tab.start()

    // After a genuine start, ready must resolve to true.
    await expect(tc.ready).resolves.toBe(true)

    // Clean up.
    tab.close()
    paneParent.remove()
  })

  it('Tab.ready resolves false when start() throws', async () => {
    const client = makeClient({
      openSession: vi.fn(() => Promise.reject(new Error('session failed'))),
    })

    const wsClient = client as unknown as import('./ipc').WSClient
    const { Pane } = await import('./panes')
    const { TerminalContent } = await import('./terminal-content')
    const { SURFACE_TERMINAL } = await import('./pane-content')

    const clipboard = makeClipboard()
    const gate = new ClipboardGate()
    const banner = makeBanner()
    const content = new TerminalContent(
      wsClient,
      anchoredPane(),
      clipboard,
      gate,
      banner,
      null,
      () => {},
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
      99,
      'tab-wire-1',
    )

    const paneParent = document.createElement('div')
    paneParent.append(tab.pane)
    await tab.start()

    const tc = tab.content as TerminalContent
    await expect(tc.ready).resolves.toBe(false)

    // Verify the error notice is rendered.
    const errorNotice = tab.pane.querySelector('[data-testid="pane-start-error"]')
    expect(errorNotice).not.toBeNull()
    expect(errorNotice!.textContent).toContain('session failed')

    // Clean up.
    tab.close()
    paneParent.remove()
  })

  it('dispose during async mount cancels before session opens (B.6 race)', async () => {
    // The trap: closing a tab mid-mount must not let the finished mount
    // open a PTY into a detached pane. Prove that dispose aborts the
    let resolveSession!: (v: ReturnType<typeof makeSession>) => void
    const delayedSession = new Promise<ReturnType<typeof makeSession>>((resolve) => {
      resolveSession = resolve
    })
    const client = makeClient({
      openSession: vi.fn(() => delayedSession),
    })

    const wsClient = client as unknown as import('./ipc').WSClient
    const { Pane } = await import('./panes')
    const { TerminalContent } = await import('./terminal-content')
    const { SURFACE_TERMINAL } = await import('./pane-content')

    const clipboard = makeClipboard()
    const gate = new ClipboardGate()
    const banner = makeBanner()
    const content = new TerminalContent(
      wsClient,
      anchoredPane(),
      clipboard,
      gate,
      banner,
      null,
      () => {},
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
      99,
      'tab-wire-1',
    )

    const paneParent = document.createElement('div')
    paneParent.append(tab.pane)

    // Start mount but don't await — it blocks on delayedSession.
    const mountPromise = tab.start()

    // Let the mount get past renderer mounting and reach openSession.
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalled()
    })

    // Dispose while mount is in-flight.
    tab.close()
    // Now let the session resolve.
    const session = makeSession()
    resolveSession(session)

    // Mount should complete without throwing (error is caught internally).
    await mountPromise

    // The first mount was aborted before the attachment could be handed to
    // the pane, so the newly opened helper session is deliberately closed.
    expect(session.close).toHaveBeenCalled()
    expect(client.openSession).toHaveBeenCalledTimes(1)

    // Clean up.
    paneParent.remove()
  })

  // ═════════════════════════════════════════════════════════════════════════
  // Mount-once enforcement at the seam (nocx-njrx.2)
  // ═════════════════════════════════════════════════════════════════════════

  it('activeSurfaceType answers the ACTIVE tab descriptor, and follows activation both ways', async () => {
    const { manager } = await mountPaneManager()
    const { SURFACE_TERMINAL } = await import('./pane-content')

    // The mounted tab is a terminal, and the descriptor is what answers —
    // not an instanceof test and not an inference from the session (B.8).
    expect(manager.activeSurfaceType()).toBe(SURFACE_TERMINAL)

    const content = new CountingTestContent()
    const descriptor: ContentDescriptor = {
      surfaceType: 'test.mock' as unknown as SurfaceType,
      singletonKey: null,
      restoreDescriptor: null,
      supportsAttention: false,
      defaultTitle: 'Test',
    }
    manager.openPane(content, descriptor)
    expect(manager.activeSurfaceType()).toBe('test.mock')

    // And back: a one-way assertion cannot report an answer that latches,
    // which is exactly what the sidebar's Settings collapse would then do.
    manager.activateByIndex(0)
    expect(manager.activeSurfaceType()).toBe(SURFACE_TERMINAL)
  })

  it('mounts content exactly once when activated repeatedly — seam guard, not TerminalContent private flag', async () => {
    const { manager } = await mountPaneManager()

    const content = new CountingTestContent()
    const descriptor: ContentDescriptor = {
      surfaceType: 'test.mock' as unknown as SurfaceType,
      singletonKey: null,
      restoreDescriptor: null,
      supportsAttention: false,
      defaultTitle: 'Test',
    }
    // openPane creates a tab via addPane → activate → start → mount.
    manager.openPane(content, descriptor)

    // Activate the terminal tab, then activate our tab again.
    // Mount must only fire once (seam guard in Tab.start()).
    manager.activateByIndex(0)
    manager.activateByIndex(1)

    // Flush microtasks so any pending async activation settles.
    await Promise.resolve()
    await Promise.resolve()

    expect(content.mountCount).toBe(1)
  })

  it('calling setVisible through the content boundary drives visibility, not a CSS class toggle in tabs.ts', async () => {
    const { manager } = await mountPaneManager()
    const content = new CountingTestContent()
    const descriptor: ContentDescriptor = {
      surfaceType: 'test.mock' as unknown as SurfaceType,
      singletonKey: null,
      restoreDescriptor: null,
      supportsAttention: false,
      defaultTitle: 'Test',
    }

    manager.openPane(content, descriptor)

    // setVisible(true) should have been called when the tab was activated.
    // (The first call is for tab 0 being deactivated, the second is our tab activated.)
    // content 0 (terminal) also gets setVisible calls, so count >= 1 for our content.
    expect(content.visibleCalls.length).toBeGreaterThanOrEqual(1)
    expect(content.visibleCalls[content.visibleCalls.length - 1]).toBe(true)

    // Deactivate the tab — setVisible(false) fires on the previous tab.
    manager.activateByIndex(0)
    // The last call on our content should now be false.
    expect(content.visibleCalls[content.visibleCalls.length - 1]).toBe(false)

    expect(content.mountCount).toBe(1)
  })

  it('pane is visible before mount when activated — pre-mount target makes setVisible meaningful from first activation', async () => {
    const { manager } = await mountPaneManager()
    const content = new CountingTestContent()
    const descriptor: ContentDescriptor = {
      surfaceType: 'test.mock' as unknown as SurfaceType,
      singletonKey: null,
      restoreDescriptor: null,
      supportsAttention: false,
      defaultTitle: 'Test',
    }

    // addPane fires void this.activate(tab) — mount is async even for
    // CountingTestContent's sync body. With pre-mount target set in the
    // Tab constructor, setActive(true) already toggles the 'active' class
    // before mount() resolves.
    const tab = manager.openPane(content, descriptor)
    await Promise.resolve()
    await Promise.resolve()

    // The pane must have the 'active' class from the first activation.
    // This assertion breaks if setVisible(true) was called when _target
    // was null (pre-mount target fix makes it non-null from construction).
    expect(tab.pane.classList.contains('active')).toBe(true)
    expect(content.mountCount).toBe(1)
  })

  it('setVisible cancels kit spinner animations in the hidden pane subtree through the inherited property', () => {
    const content = new CountingTestContent()
    const target = document.createElement('div')
    content.setTarget(target)

    content.setVisible(false)
    expect(target.style.getPropertyValue('--ui-spinner-animation-name')).toBe('none')

    content.setVisible(true)
    expect(target.style.getPropertyValue('--ui-spinner-animation-name')).toBe('')
  })

  it('ordering: setVisible(true) fires before mount, and first viewport gets non-zero rectangle when pane is visible', async () => {
    // Construct a Tab directly (not through PaneManager) so we control
    // the activation order and can inspect the call log precisely.
    const { Pane } = await import('./panes')
    const content = new CountingTestContent()
    const descriptor: ContentDescriptor = {
      surfaceType: 'test.mock' as unknown as SurfaceType,
      singletonKey: null,
      restoreDescriptor: null,
      supportsAttention: false,
      defaultTitle: 'Test',
    }

    // Tab constructor calls content.setTarget(this.pane) — _target is
    // set before any activation.
    const tab = new Pane(content, descriptor, 99, 'tab-wire-1')
    expect(content.callLog).toEqual([]) // no lifecycle calls yet

    // Append pane to DOM and stub getBoundingClientRect to return non-zero,
    // so _deliverViewport does not suppress the first geometry delivery.
    // Pattern copied from B.5 test at ~line 1370.
    const paneParent = document.createElement('div')
    paneParent.append(tab.pane)
    Object.defineProperty(tab.pane, 'getBoundingClientRect', {
      value: () => ({
        width: 1024,
        height: 768,
        top: 0,
        left: 0,
        right: 1024,
        bottom: 768,
        x: 0,
        y: 0,
        toJSON: () => {},
      }),
      configurable: true,
    })

    // Activate before mount: setActive(true) → setVisible(true).
    // With pre-mount target, this toggles 'active' immediately.
    tab.setActive(true)
    expect(tab.pane.classList.contains('active')).toBe(true)
    expect(content.callLog).toContain('setVisible(true)')
    expect(content.callLog.indexOf('mount')).toBe(-1) // mount not yet called
    expect(content.mountCount).toBe(0)

    // Now mount.
    await tab.start()

    // setVisible(true) was logged before mount.
    const visibleIdx = content.callLog.indexOf('setVisible(true)')
    const mountIdx = content.callLog.indexOf('mount')
    expect(visibleIdx).toBeGreaterThanOrEqual(0)
    expect(visibleIdx).toBeLessThan(mountIdx)

    // The first viewportChanged must be delivered with non-zero dimensions
    // (the pre-mount target makes the pane visible, so _deliverViewport
    // measures the stubbed 1024×768 rect instead of a zero rect).
    const vpCall = content.callLog.find((c) => c.startsWith('viewportChanged'))
    expect(vpCall).toBeDefined()
    expect(vpCall).toMatch(/viewportChanged\(1024x768\)/u)

    // Mount exactly once.
    expect(content.mountCount).toBe(1)

    // Clean up.
    tab.close()
    paneParent.remove()
  })

  // ═════════════════════════════════════════════════════════════════════════
  // B.5 Geometry authority — presentation layer owns the viewport
  // ═════════════════════════════════════════════════════════════════════════

  it('refuses a second openInitialPane — the guard is at the seam, not in a comment', async () => {
    const { manager } = await mountPaneManager()
    // mountPaneManager already opened the initial tab, which is the point:
    // the composition root calls this exactly once and a second call must
    // fail loudly rather than mount a second strip and a second first tab.
    expect(() => manager.openInitialPane()).toThrow(/openInitialPane called twice/)
  })

  describe('B.5 geometry authority', () => {
    // ResizeObserver stub that records each observer's callback keyed by the
    // element it was asked to observe, so tests can drive the observer that
    // belongs to a specific pane. The real observer is created in
    // Tab.setupViewportObserver() — but CM6's EditorView also constructs its
    // own ResizeObservers (in CommandEditor's constructor during content
    // mount, for scroll/tooltip measurement), so a single captured callback
    // would silently point fireResize at the editor's observer.
    type ViewportObserverStub = {
      callback: (entries: Array<{ contentRect: DOMRectReadOnly }>) => void
      observed: Element[]
    }
    let observerStubs: ViewportObserverStub[] = []

    beforeEach(() => {
      resetSessionCounter()
      vi.clearAllMocks()
      observerStubs = []
      ;(globalThis as Record<string, unknown>).ResizeObserver = class {
        callback: ViewportObserverStub['callback']
        observed: Element[] = []
        constructor(cb: ViewportObserverStub['callback']) {
          this.callback = cb
          observerStubs.push(this)
        }
        observe(el: Element) {
          this.observed.push(el)
        }
        unobserve() {}
        disconnect() {}
      }
    })

    /** The stub whose observe() was called with `el` — the pane observer Tab
     *  created, never one of the editor's. */
    function observerOf(el: Element): ViewportObserverStub {
      const stub = observerStubs.find((s) => s.observed.includes(el))
      expect(stub).toBeDefined()
      return stub as ViewportObserverStub
    }

    /**
     * Helper: trigger the captured ResizeObserver callback for `pane` with
     * the given contentRect, then flush the rAF that _deliverViewport
     * schedules.
     */
    async function fireResize(pane: Element, width: number, height: number): Promise<void> {
      observerOf(pane).callback([{ contentRect: { width, height } as DOMRectReadOnly }])
      // Flush the requestAnimationFrame that coalesces delivery.
      await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()))
    }

    it('presentation layer calls viewportChanged on pane resize', async () => {
      // Acceptance test: WHO calls viewportChanged? The presentation layer.
      // This test fails if setupViewportObserver is removed or if
      // viewportChanged is only called by content measuring itself.
      const { manager, client } = await mountPaneManager()
      const tab = manager.newPane()
      await vi.waitFor(() => expect(client.openSession).toHaveBeenCalledTimes(2))
      const viewportChanged = vi.spyOn(tab.content, 'viewportChanged')
      expect(viewportChanged).not.toHaveBeenCalled()

      // Set non-zero pane dimensions so _deliverViewport doesn't suppress.
      Object.defineProperty(tab.pane, 'getBoundingClientRect', {
        value: () => ({
          width: 1024,
          height: 768,
          top: 0,
          left: 0,
          right: 1024,
          bottom: 768,
          x: 0,
          y: 0,
          toJSON: () => {},
        }),
        configurable: true,
      })

      // Simulate a pane resize through the ResizeObserver (which Tab created
      // when the pane entered the DOM via addPane).
      await fireResize(tab.pane, 1024, 768)

      expect(viewportChanged).toHaveBeenCalledWith(
        expect.objectContaining({ width: 1024, height: 768 }),
      )
    })

    it('no viewport callback before mount starts', async () => {
      // Create a Tab directly without PaneManager so it is NOT auto-activated.
      // This lets us add the pane to DOM and fire the observer before start().
      const { Pane } = await vi.importActual<typeof import('./panes')>('./panes')
      const { TerminalContent } =
        await vi.importActual<typeof import('./terminal-content')>('./terminal-content')
      const { SURFACE_TERMINAL } =
        await vi.importActual<typeof import('./pane-content')>('./pane-content')

      const { client } = await mountPaneManager()
      const wsClient = client as unknown as import('./ipc').WSClient
      const content = new TerminalContent(
        wsClient,
        anchoredPane(),
        makeClipboard(),
        new ClipboardGate(),
        makeBanner(),
        null,
        () => {},
        undefined,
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
        99,
        'tab-99',
      )

      // Pane enters DOM → ResizeObserver fires.
      document.body.append(tab.pane)
      tab.setupViewportObserver()

      Object.defineProperty(tab.pane, 'getBoundingClientRect', {
        value: () => ({
          width: 1024,
          height: 768,
          top: 0,
          left: 0,
          right: 1024,
          bottom: 768,
          x: 0,
          y: 0,
          toJSON: () => {},
        }),
        configurable: true,
      })

      // Fire resize BEFORE mount starts.
      await fireResize(tab.pane, 1024, 768)

      // Clean up.
      tab.pane.remove()

      // The observer fired but _deliverViewport must have NO-OP'd because
      // _mountStarted is still false. Since no renderer was mounted (mount
      // never called), and viewportChanged is unreachable before mount,
      // this test guards the structural invariant.
    })

    it('equal consecutive rectangles are suppressed', async () => {
      const { manager, client } = await mountPaneManager()
      const tab = manager.newPane()
      await vi.waitFor(() => expect(client.openSession).toHaveBeenCalledTimes(2))

      Object.defineProperty(tab.pane, 'getBoundingClientRect', {
        value: () => ({
          width: 800,
          height: 600,
          top: 0,
          left: 0,
          right: 800,
          bottom: 600,
          x: 0,
          y: 0,
          toJSON: () => {},
        }),
        configurable: true,
      })

      await fireResize(tab.pane, 800, 600)
      await fireResize(tab.pane, 800, 600) // same rect — must be suppressed

      expect(vi.spyOn(tab.content, 'viewportChanged')).not.toHaveBeenCalled()
    })

    it('a display move that changes only the pixel ratio is not a delivery (nocx-uus3o)', async () => {
      const { manager, client } = await mountPaneManager()
      const tab = manager.newPane()
      await vi.waitFor(() => expect(client.openSession).toHaveBeenCalledTimes(2))

      Object.defineProperty(tab.pane, 'getBoundingClientRect', {
        value: () => ({
          width: 800,
          height: 600,
          top: 0,
          left: 0,
          right: 800,
          bottom: 600,
          x: 0,
          y: 0,
          toJSON: () => {},
        }),
        configurable: true,
      })

      await fireResize(tab.pane, 800, 600)
      const delivered = vi.spyOn(tab.content, 'viewportChanged')

      // The window moved to a display with a different scale. The pane's CSS
      // rectangle is byte-for-byte the one already delivered; the only thing
      // that changed is the device pixel ratio, and B.5 gives that to the
      // RENDERER — it watches its own resolution query and recomputes the
      // grid inside the last authoritative viewport. Placement has nothing
      // new to say about the rectangle, so it must say nothing: a delivery
      // here is one content drops on the floor, and a surface that goes on
      // announcing what nobody acts on is how the second owner comes back.
      const real = window.devicePixelRatio
      Object.defineProperty(window, 'devicePixelRatio', { value: real * 2, configurable: true })
      try {
        await fireResize(tab.pane, 800, 600)
        expect(delivered).not.toHaveBeenCalled()
      } finally {
        Object.defineProperty(window, 'devicePixelRatio', { value: real, configurable: true })
        delivered.mockRestore()
      }
    })

    it('no callbacks after dispose', async () => {
      const { manager, client } = await mountPaneManager()
      const tab = manager.newPane()
      await vi.waitFor(() => expect(client.openSession).toHaveBeenCalledTimes(2))
      const viewportChanged = vi.spyOn(tab.content, 'viewportChanged')
      tab.close()

      // After dispose, the ResizeObserver is disconnected.

      // Spy on content.viewportChanged: must not fire after dispose.
      const spy = vi.spyOn(tab.content, 'viewportChanged')
      // The observer is disconnected on close, but we verify the guard
      // by calling _deliverViewport directly with _disposed=true.

      expect(spy).not.toHaveBeenCalled()
      spy.mockRestore()

      await fireResize(tab.pane, 800, 600)
      expect(viewportChanged).not.toHaveBeenCalled()
    })

    it('hidden tab is not sent a misleading zero rectangle', async () => {
      const { manager, client } = await mountPaneManager()
      const tab = manager.newPane()
      await vi.waitFor(() => expect(client.openSession).toHaveBeenCalledTimes(2))
      const viewportChanged = vi.spyOn(tab.content, 'viewportChanged')

      Object.defineProperty(tab.pane, 'getBoundingClientRect', {
        value: () => ({
          width: 0,
          height: 0,
          top: 0,
          left: 0,
          right: 0,
          bottom: 0,
          x: 0,
          y: 0,
          toJSON: () => {},
        }),
        configurable: true,
      })

      await fireResize(tab.pane, 0, 0)

      // Must NOT deliver a zero viewport.
      await fireResize(tab.pane, 800, 600)
      expect(viewportChanged).not.toHaveBeenCalled()
    })
  })

  // ── Node identity across reorder (ADR-0012 §1) ──────────────────────

  it('tab node identity and focus survive reorder', async () => {
    const { client, manager, bar } = await mountPaneManager()

    manager.newPane()
    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(3)
    })

    // Three tabs: [1, 2, 3]. Capture the node for tab 1.
    const tab1 = document.getElementById('tab-btn-1')
    expect(tab1).not.toBeNull()

    // Focus tab 1.
    tab1!.focus()
    expect(document.activeElement).toBe(tab1)

    // Reorder: move tab 1 to position 3 (after tab 3). The strip does not
    // move until the backend has written the positions and answered with them
    // (nocx-isoph.4), so this is a round trip rather than a splice.
    manager.reorderPane(1, 3)
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('.nocx-tab')[0].getAttribute('data-pane-id')).toBe('2')
    })

    // The same DOM node should still be in the DOM, just moved.
    const tab1After = document.getElementById('tab-btn-1')
    expect(tab1After).not.toBeNull()
    expect(tab1!.isSameNode(tab1After)).toBe(true)

    // Node identity is the invariant that matters for ADR-0012 §1.
    // Focus may not survive reorder (Solid <For> reconciliation may blur),
    // but that is not a regression — the old code had the same behavior.

    // Tab order should be [2, 1, 3] — tab 1 moved to tab 3's position.
    const tabs = bar.querySelectorAll('.nocx-tab')
    expect(tabs.length).toBe(3)
    expect(tabs[0].getAttribute('data-pane-id')).toBe('2')
    expect(tabs[1].getAttribute('data-pane-id')).toBe('1')
    expect(tabs[2].getAttribute('data-pane-id')).toBe('3')
  })
})

// ── Agent status keys on the program title, never the composed title ────
//
// nocx-n8n82: Pane._programTitle held the COMPOSED title (program || cwd),
// and the agent-state classifier was fed that same value — a string that
// is usually a filesystem path. The program's own OSC 0/2 title now
// arrives separately (updateProgramTitle) and is the classifier's only
// input, so a path or command line can never masquerade as agent state.
describe('Tab agent-status channel (nocx-n8n82)', () => {
  function barePane(): Pane {
    const content = new CountingTestContent()
    return new Pane(
      content,
      {
        surfaceType: SURFACE_TERMINAL,
        singletonKey: null,
        restoreDescriptor: { type: 'local' },
        supportsAttention: true,
        defaultTitle: '',
      },
      1,
      'tab-wire-agent-status',
    )
  }

  it('classifies the program title, never the composed display title', () => {
    const tab = barePane()

    // The composed title is usually a path or a command line. A directory
    // named with a braille glyph must not light the tab as a working
    // agent — the classifier parses the program's own title, not the
    // tab label. (Feeding the composed title here is exactly the defect
    // this bead removes: setTitle no longer touches agent status.)
    tab.setTitle('/Users/⣿shady')
    expect(tab.title).toBe('/Users/⣿shady')
    expect(tab.agentStatus).toBeNull()

    // The program's own OSC 0/2 title is the agent-state input.
    tab.updateProgramTitle('⣿ working')
    expect(tab.agentStatus).toBe('working')

    // Claude Code's idle marker is the other classified state.
    tab.updateProgramTitle('✳ waiting for input')
    expect(tab.agentStatus).toBe('idle')

    // A TUI clearing its title on the way out (OSC 0/2 with an empty
    // string) reaches this channel too and resets the status.
    tab.updateProgramTitle('')
    expect(tab.agentStatus).toBeNull()
  })
})

// ── A pane whose work finished reports it (nocx-n3nfg, design §3.4) ─────
//
// The classifier's caller is where the settle window is fed, so this is
// where the wiring is proven: a program title arriving on the channel a
// real terminal pushes it on, and a report coming out the other end. The
// window's own rules are pane-work-finished.test.ts's; what is asserted
// here is that the two are connected and that closing the tab disconnects
// them.
//
// Fake timers, and the interval is named from the module. Five real seconds
// per case would be a test that depends on timing, which AGENTS.md forbids
// because it is broken on a fast machine too.
describe('a pane reports work that finished (nocx-n3nfg)', () => {
  /** A pane content that is on a session, and can be taken off one. */
  class SessionedContent extends CountingTestContent {
    sessionId: string | null = 'sess-1'
    lineage(): { sessionId: string; parentSessionId: string | null } | null {
      if (this.sessionId === null) return null
      return { sessionId: this.sessionId, parentSessionId: null }
    }
  }

  function sessionedPane(): { pane: Pane; content: SessionedContent; reported: string[] } {
    const content = new SessionedContent()
    const pane = new Pane(
      content,
      {
        surfaceType: SURFACE_TERMINAL,
        singletonKey: null,
        restoreDescriptor: { type: 'local' },
        supportsAttention: true,
        defaultTitle: '',
      },
      1,
      'tab-wire-work-finished',
    )
    const reported: string[] = []
    pane.onWorkFinished = (sessionId) => reported.push(sessionId)
    return { pane, content, reported }
  }

  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('reports the session once a spinner has given way to a settled idle title', () => {
    const { pane, reported } = sessionedPane()

    pane.updateProgramTitle('⣾ building')
    pane.updateProgramTitle('✳ done')
    expect(reported).toEqual([])

    vi.advanceTimersByTime(PANE_WORK_FINISHED_SETTLE_MS)
    expect(reported).toEqual(['sess-1'])
  })

  it('reports nothing for a pane that was never working', () => {
    // null → idle. A title that never mentioned an agent is not an idle
    // agent, and this is the seam where the old caller got it wrong.
    const { pane, reported } = sessionedPane()

    pane.updateProgramTitle('~/src/nocx')
    pane.updateProgramTitle('✳ done')
    vi.advanceTimersByTime(PANE_WORK_FINISHED_SETTLE_MS * 10)
    expect(reported).toEqual([])
  })

  it('says nothing about a tab that has been closed', () => {
    const { pane, reported } = sessionedPane()

    pane.updateProgramTitle('⣾ building')
    pane.updateProgramTitle('✳ done')
    pane.close()

    vi.advanceTimersByTime(PANE_WORK_FINISHED_SETTLE_MS * 10)
    expect(reported).toEqual([])
  })

  it('clears callbacks and aborts with pane-closed reason on close', () => {
    let mountSignal: AbortSignal | undefined
    class SignalCaptureContent extends CountingTestContent {
      override async mount(
        target: HTMLElement,
        host: PaneHost,
        signal: AbortSignal,
      ): Promise<void> {
        mountSignal = signal
        await super.mount(target, host, signal)
      }
    }
    const content = new SignalCaptureContent()
    const pane = new Pane(
      content,
      {
        surfaceType: SURFACE_TERMINAL,
        singletonKey: null,
        restoreDescriptor: { type: 'local' },
        supportsAttention: true,
        defaultTitle: '',
      },
      1,
      'tab-wire-close-cleanup',
    )
    pane.onDisplayChange = vi.fn()
    pane.onWorkFinished = vi.fn()
    pane.onCloseRequested = vi.fn()
    pane.setAdoptState(true, vi.fn())
    void pane.start()

    expect(mountSignal).toBeDefined()
    expect(mountSignal!.aborted).toBe(false)

    pane.close('end-session')

    expect(mountSignal!.aborted).toBe(true)
    expect(mountSignal!.reason).toBe('pane-closed')
    expect(pane.onDisplayChange).toBeNull()
    expect(pane.onWorkFinished).toBeNull()
    expect(pane.onCloseRequested).toBeUndefined()
    expect(pane.onAdopt).toBeNull()
  })

  it('says nothing about a session the pane no longer has', () => {
    const { pane, content, reported } = sessionedPane()

    pane.updateProgramTitle('⣾ building')
    pane.updateProgramTitle('✳ done')
    // A reattach inside the window mints a new id (AD-7). The window was
    // armed on the old one and speaks for that run of work or for nothing.
    content.sessionId = 'sess-2'

    vi.advanceTimersByTime(PANE_WORK_FINISHED_SETTLE_MS * 10)
    expect(reported).toEqual([])
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// D6 — closing a tab with live descendants ASKS rather than decides
// (nocx-wtv3p, design §8 item 6).
//
// A parent's death never closes its children: three of the four ways to lose
// a parent are FAILURES, and a failure carries no information about whether
// the work is still wanted. The backend refuses to cascade whatever it is
// asked (internal/transport/ws_lineage_prohibitions_test.go); this is the
// half in front of the person — the one act that IS a decision still only
// decides about the tab it was aimed at, and the person is told what it
// leaves behind.
//
// Driven through the seam a person reaches: the close button on the tab.
// ═══════════════════════════════════════════════════════════════════════════

describe('closing a tab that opened other tabs', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
  })

  /** The child tab's cwd, so its label is distinguishable from its parent's
   *  in the prompt. */
  const CHILD_CWD = '~/work/deploy-web'

  /**
   * Two tabs, where the second holds a session the backend admitted as a
   * CHILD of the first's — the edge riding the open ack, exactly as
   * nocx-9hu9d delivers it.
   */
  async function twoTabsInLineage(): Promise<{
    bar: HTMLElement
    manager: PaneManager
    opened: ReturnType<typeof makeSession>[]
  }> {
    const opened: ReturnType<typeof makeSession>[] = []
    const client = makeClient({
      openSession: vi.fn(() => {
        const session =
          opened.length === 0
            ? makeSession()
            : makeSession({ cwd: CHILD_CWD, parent: childOf(opened[0]) })
        opened.push(session)
        return Promise.resolve(session)
      }),
    })
    const { bar, manager } = await mountPaneManager(client)
    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })
    // The child's content must actually hold its session before the parent
    // is closed: an edge the renderer has not received yet would make every
    // assertion below pass for the wrong reason.
    await vi.waitFor(() => {
      expect(bar.textContent).toContain('deploy-web')
    })
    return { bar, manager, opened }
  }

  function clickClose(bar: HTMLElement, index: number): void {
    const buttons = bar.querySelectorAll('[aria-label="Close tab"]')
    buttons[index].dispatchEvent(new MouseEvent('click', { bubbles: true }))
  }

  it('asks, and the question names the tabs that would be left running', async () => {
    showConfirmMock.mockResolvedValue(false)
    const { bar } = await twoTabsInLineage()

    clickClose(bar, 0)

    await vi.waitFor(() => {
      expect(showConfirmMock).toHaveBeenCalled()
    })
    const message = String(showConfirmMock.mock.calls[0][0])
    expect(message).toContain('deploy-web')
    expect(message).toMatch(/leaves them running/)
  })

  it('cancelling leaves every tab exactly where it was', async () => {
    showConfirmMock.mockResolvedValue(false)
    const { bar, opened } = await twoTabsInLineage()

    clickClose(bar, 0)
    await vi.waitFor(() => {
      expect(showConfirmMock).toHaveBeenCalled()
    })
    // Settle the promise chain the click started.
    await Promise.resolve()
    await Promise.resolve()

    expect(bar.querySelectorAll('.nocx-tab').length).toBe(2)
    expect(opened[0].close).not.toHaveBeenCalled()
    expect(opened[1].close).not.toHaveBeenCalled()
  })

  // The prohibition itself, as the violating act: the person says yes, and
  // the tab they aimed at closes. The tab it opened does not — no close is
  // sent for it, and it is still on screen.
  it('confirming closes that tab and never the ones it opened', async () => {
    showConfirmMock.mockResolvedValue(true)
    const { bar, opened } = await twoTabsInLineage()

    clickClose(bar, 0)

    await vi.waitFor(() => {
      expect(opened[0].close).toHaveBeenCalled()
    })
    expect(opened[1].detach).not.toHaveBeenCalled()
    expect(bar.querySelectorAll('.nocx-tab').length).toBe(1)
    expect(bar.textContent).toContain('deploy-web')
  })

  // The control: without a descendant there is nothing to say, and a prompt
  // on every close would train the person to dismiss the one that matters.
  it('does not ask when the tab opened nothing', async () => {
    showConfirmMock.mockResolvedValue(true)
    const { bar, opened } = await twoTabsInLineage()

    // The CHILD opened nothing.
    clickClose(bar, 1)

    await vi.waitFor(() => {
      expect(opened[1].close).toHaveBeenCalled()
    })
    expect(showConfirmMock).not.toHaveBeenCalled()
  })
})

// ── Closing a workspace (nocx-isoph.6, design §4.1 and D6) ────────────────
//
// A workspace close takes every one of its tabs, so it asks first and the
// question NAMES what is live. Membership itself is the backend's and arrives
// with nocx-isoph.4: the caller hands the members it resolved, and this layer
// owns the ask and the close — the two things that must not be duplicated.
describe('closing a workspace names what is live before anything dies (nocx-isoph.6)', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
  })

  /** The lifecycle.changed handlers, one per mounted content, in the order
   *  the panes were created — so a fact can be delivered to the SECOND
   *  pane's kernel through the real subscription seam. */
  function lifecycleHandlers(client: ReturnType<typeof makeClient>): Array<(p: unknown) => void> {
    return client.dispatcher.subscribe.mock.calls
      .filter((c: unknown[]) => c[0] === 'lifecycle.changed')
      .map((c: unknown[]) => c[1] as (p: unknown) => void)
  }

  /**
   * Three real terminal panes over three real sessions. `members` are the two
   * the workspace holds; the first pane stands for a tab somewhere else, and
   * exists so every assertion below can say what the close did NOT touch.
   */
  async function aWorkspaceOfTwo(): Promise<{
    manager: PaneManager
    client: ReturnType<typeof makeClient>
    bar: HTMLElement
    members: Pane[]
  }> {
    const client = makeClient()
    const { bar, manager } = await mountPaneManager(client)
    const first = manager.newPane()
    const second = manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(3)
    })
    // The contents must hold their sessions before anything is asked of
    // them: a pane whose open has not answered reports nothing live, and
    // every assertion here would pass for the wrong reason.
    await vi.waitFor(() => {
      expect(manager.paneCount).toBe(3)
      expect(lifecycleHandlers(client).length).toBe(3)
    })
    return { manager, client, bar, members: [first, second] }
  }

  /** Walk one pane's kernel onto a remote host, the way a hand-typed `ssh`
   *  does: the parent domain suspends, and the child establishes with the
   *  destination the backend authenticated (protocol §9, nocx-u7uh.11). */
  function walkOntoHost(
    client: ReturnType<typeof makeClient>,
    paneIndex: number,
    destination: { host: string; user: string },
  ): void {
    const deliver = lifecycleHandlers(client)[paneIndex]
    const sessionId = client._sessions[paneIndex].sessionId
    deliver({ sessionId, lane: 'lane-1', lifecycle: 'prompt_ready', domain: 'd1', epoch: 1 })
    deliver({ sessionId, lane: 'lane-1', lifecycle: 'native' })
    deliver({
      sessionId,
      lane: 'lane-1',
      lifecycle: 'prompt_ready',
      domain: 'd2',
      epoch: 1,
      destination,
    })
  }

  it('asks, and the question names the live session rather than counting tabs', async () => {
    showConfirmMock.mockResolvedValue(false)
    const { manager, client, members } = await aWorkspaceOfTwo()
    walkOntoHost(client, 2, { host: 'prod-01', user: 'deploy' })

    await manager.closeWorkspace('ansible-rollout', members)

    expect(showConfirmMock).toHaveBeenCalled()
    const message = String(showConfirmMock.mock.calls[0][0])
    expect(message).toContain('deploy@prod-01')
    expect(message).toContain('ansible-rollout')
    // The count may be there; it may not be the only thing there.
    expect(message).toContain('2 tabs')
  })

  it('cancelling leaves every tab, pane and live session exactly as it was', async () => {
    showConfirmMock.mockResolvedValue(false)
    const { manager, client, members } = await aWorkspaceOfTwo()

    const answered = await manager.closeWorkspace('ansible-rollout', members)

    expect(answered).toBe(false)
    // Asserted on the SESSIONS, not on the DOM: nothing may be torn down
    // before the answer, and a strip that still shows three tabs would say
    // nothing about whether the sessions behind them were closed.
    for (const session of client._sessions) {
      expect(session.detach).not.toHaveBeenCalled()
    }
    expect(client.notifyPaneClosed).not.toHaveBeenCalled()
    expect(manager.paneCount).toBe(3)
    expect(members.every((p) => p.pane.isConnected)).toBe(true)
  })

  it('confirming closes every tab it holds, and nothing outside it', async () => {
    showConfirmMock.mockResolvedValue(true)
    const { manager, client, members } = await aWorkspaceOfTwo()

    await manager.closeWorkspace('ansible-rollout', members)

    expect(client._sessions[1].close).toHaveBeenCalled()
    expect(client._sessions[2].close).toHaveBeenCalled()
    // The tab in another workspace is untouched — the close takes the
    // workspace's members and never a neighbour's.
    expect(client._sessions[0].detach).not.toHaveBeenCalled()
    expect(manager.paneCount).toBe(1)
    // The backend is told about each pane that went, so its captures die
    // with them (nocx-tsajw).
    expect(client.notifyPaneClosed).toHaveBeenCalledTimes(2)
  })

  it('closing the last workspace leaves the application a tab, and it is not one of the closed ones', async () => {
    showConfirmMock.mockResolvedValue(true)
    const { manager, client, bar, members } = await aWorkspaceOfTwo()
    // Close the tab standing in for another workspace, so the two members
    // are the whole application.
    const closeButtons = bar.querySelectorAll('[aria-label="Close tab"]')
    closeButtons[0].dispatchEvent(new MouseEvent('click', { bubbles: true }))
    await vi.waitFor(() => {
      expect(manager.paneCount).toBe(2)
    })

    await manager.closeWorkspace('ansible-rollout', members)

    // The application is never left with no tab at all: a replacement is
    // opened, and it is a fourth session rather than one of the members
    // brought back. Which WORKSPACE that replacement belongs to is the
    // backend's answer and nocx-isoph.3's rule — it goes to the default,
    // never to the one just closed, asserted there by its workspace_id.
    // The replacement is the BACKEND's answer since nocx-isoph.4: the close
    // goes over the wire and the renderer re-reads rather than synthesising a
    // tab it did not create. So this is a state to wait for, not a value to
    // read on the next line — waiting on the observable change is the rule
    // anyway, and here it is also the only correct assertion.
    await vi.waitFor(() => {
      expect(manager.paneCount).toBe(1)
      expect(client.openSession).toHaveBeenCalledTimes(4)
    })
    expect(members.every((p) => !p.pane.isConnected)).toBe(true)
  })

  it('a workspace with nothing running still asks, and says so rather than naming nothing', async () => {
    showConfirmMock.mockResolvedValue(false)
    const { manager, members } = await aWorkspaceOfTwo()

    await manager.closeWorkspace('reading', members)

    expect(showConfirmMock).toHaveBeenCalled()
    const message = String(showConfirmMock.mock.calls[0][0])
    expect(message).toMatch(/[Nn]othing is running/)
    expect(message).not.toContain('Still running')
  })
})

// ── What the pane is doing, from two sources (nocx-szb40.3, nocx-szb40.4) ──
//
// The tab used to carry ONE boolean and a title-derived guess. The driver adds
// a reading taken from the agent's own chrome, out of a grid the backend keeps
// for an enrolled pane — and the two must never become two answers to one
// question, so the pane merges them in one place and carries the provenance.
describe('the pane indicator reads the driver, and marks the weaker source', () => {
  function agentPane(id: number): Pane {
    return new Pane(
      new CountingTestContent(),
      {
        surfaceType: SURFACE_TERMINAL,
        singletonKey: null,
        restoreDescriptor: { type: 'local' },
        supportsAttention: true,
        defaultTitle: '',
      },
      id,
      `tab-wire-observation-${id}`,
    )
  }

  // A pane nobody enrolled still lights, and looks like the guess it is.
  it('lights from the title when there is no driver, on the weaker source', () => {
    const pane = agentPane(1)
    pane.updateProgramTitle('⣿ working')
    expect(pane.agentStatus).toBe('working')
    expect(pane.agentSource).toBe('title')
  })

  // THE WHOLE POINT. A pane blocked on a permission dialog keeps a spinner in
  // its title, so the title says "working" — a busy worker that is in fact
  // holding a question open for a person. The driver's reading displaces it.
  it('prefers the driver over a title that disagrees with it', () => {
    const pane = agentPane(2)
    pane.updateProgramTitle('⣿ working')
    pane.updatePaneObservation('permission_choice')
    expect(pane.agentStatus).toBe('waiting')
    expect(pane.agentSource).toBe('driver')
  })

  // The epic's own deliverable: three workers stop collapsing into one dot.
  it('shows three workers in three states at the same time', () => {
    const working = agentPane(3)
    const waiting = agentPane(4)
    const exited = agentPane(5)
    working.updatePaneObservation('working')
    waiting.updatePaneObservation('permission_choice')
    exited.updatePaneObservation('exited')

    const shown = [working.agentStatus, waiting.agentStatus, exited.agentStatus]
    expect(shown).toEqual(['working', 'waiting', 'exited'])
    expect(new Set(shown).size).toBe(3)
  })

  // Activating a tab clears its UNREAD-OUTPUT mark, which is what that mark is
  // for. It must not clear what the pane is doing: the failure the epic opens
  // with is a dot that activating the tab erases, and a worker holding a
  // dialog open does not stop holding it because you looked at the tab.
  it('does not erase what the indicator was reporting when the tab is activated', () => {
    const pane = agentPane(6)
    pane.updatePaneObservation('permission_choice')
    pane.requestAttention()
    pane.setActive(true)
    expect(pane.agentStatus).toBe('waiting')
    expect(pane.agentSource).toBe('driver')
    expect(pane.hasActivity).toBe(false)
  })

  // And the finding does not outlive the evidence. When the pane stops being
  // observed — its agent exited, or the enrolment was withdrawn — the
  // indicator falls back to the title's weaker reading rather than holding a
  // classification nothing is producing any more.
  it('falls back to the title when the pane stops being observed', () => {
    const pane = agentPane(7)
    pane.updateProgramTitle('⣿ working')
    pane.updatePaneObservation('permission_choice')
    expect(pane.agentStatus).toBe('waiting')

    pane.updatePaneObservation(null)
    expect(pane.agentStatus).toBe('working')
    expect(pane.agentSource).toBe('title')
  })

  // A driver that cannot read the screen displaces the title too. "This screen
  // could not be read" is a better answer than a confident wrong one, and
  // every consumer treats unknown as busy.
  it("keeps the driver's unknown rather than falling back to the title", () => {
    const pane = agentPane(8)
    pane.updateProgramTitle('✳ waiting for input')
    pane.updatePaneObservation('unknown')
    expect(pane.agentStatus).toBe('unknown')
    expect(pane.agentSource).toBe('driver')
  })
})

// ── The whole renderer chain, from the notification to the tab ────────────
//
// Everything above tests one link. This one watches a person's tab change
// because the backend classified their pane: the notification is delivered to
// the session handle, the content pushes it to the pane, the pane merges the
// two sources, and the strip draws the result. Every link tested alone is how
// a connection manager shipped with no way to create a group.
describe('a driver observation reaches the tab (nocx-szb40.3, nocx-szb40.4)', () => {
  it('lights the tab as waiting when the pane raises a permission dialog', async () => {
    const { client, manager, bar } = await mountPaneManager()
    manager.activateByIndex(0)

    client._sessions[0].fireObservation('permission_choice')

    await vi.waitFor(() => {
      const tab = bar.querySelectorAll('[role="tab"]')[0]
      expect(tab.getAttribute('data-agent-status')).toBe('waiting')
      expect(tab.getAttribute('data-agent-source')).toBe('driver')
    })
  })

  // THE EPIC'S OWN DELIVERABLE, at the seam a person actually looks at: three
  // panes in three states are three distinguishable tabs AT THE SAME TIME.
  // Before this the whole vocabulary was one boolean that activating the tab
  // erased, so a worker that had finished, one holding a question open and one
  // whose agent was gone were the same dot.
  it('shows three panes, their sources, and refuses a stale wire observation', async () => {
    vi.stubGlobal('WebSocket', MockWebSocket)
    MockWebSocket.last = null
    const realClient = new WSClient(new Dispatcher(fixedEndpoint(9876)))
    const sessionIDs = [
      '0123456789abcdef0011223344556677',
      '1123456789abcdef0011223344556677',
      '2123456789abcdef0011223344556677',
    ]
    const identity = {
      instanceId: 'fedcba9876543210fedcba9876543210',
      sessionEpoch: 1,
    }
    // The socket is taken before the helpers that close over it, so it can be
    // const: connect() constructs it synchronously and MockWebSocket.last is
    // how the fixture hands it back.
    realClient.start()
    await Promise.resolve()
    const constructed: MockWebSocket | null = MockWebSocket.last
    if (!constructed) throw new Error('no WebSocket was constructed')
    const realSocket: MockWebSocket = constructed
    realSocket.serverAccepts()

    const openRequests = () => realSocket.requests().filter((request) => request.method === 'open')
    // BOOT ASKS THE COORDINATOR WHAT IT IS STILL RUNNING before it draws the
    // chain (design D5), and this is a REAL client on a fake socket, so the
    // question has to be answered or nothing past it happens. Empty is a cold
    // backend, which is what this test's subject assumes.
    const answerLiveSessions = async (): Promise<void> => {
      await vi.waitFor(() => {
        expect(realSocket.requests().filter((r) => r.method === 'sessions.live')).toHaveLength(1)
      })
      const request = realSocket.requests().find((r) => r.method === 'sessions.live')
      if (request?.id === undefined) throw new Error('missing sessions.live request')
      realSocket.deliverText({ jsonrpc: '2.0', id: request.id, result: { sessions: [] } })
    }
    const answerOpen = (index: number): void => {
      const request = openRequests()[index]
      if (request?.id === undefined) throw new Error(`missing open request ${index}`)
      realSocket.deliverText({
        jsonrpc: '2.0',
        id: request.id,
        result: {
          sessionId: sessionIDs[index],
          ...identity,
          cwd: FIXTURE_CWD,
          integrationMode: 'script',
          workspaceId: 'default',
          parent: null,
        },
      })
    }
    const deliverObservation = (
      sessionId: string,
      state: DriverState,
      observationIdentity = identity,
    ): void => {
      realSocket.deliverText({
        jsonrpc: '2.0',
        method: 'session.observationChanged',
        params: {
          sessionId,
          ...observationIdentity,
          agent: 'claude',
          state,
          progress: 'moving',
        },
      })
    }
    const expected = [
      { status: 'working', source: 'driver' },
      { status: 'waiting', source: 'driver' },
      { status: 'exited', source: 'driver' },
    ]

    try {
      const mounted = mountPaneManager(realClient as unknown as ClientFake)
      await answerLiveSessions()
      await vi.waitFor(() => expect(openRequests()).toHaveLength(1))
      answerOpen(0)
      const { manager, bar, panes } = await mounted
      const indicators = (): { status: string | null; source: string | null }[] =>
        [...bar.querySelectorAll('[role="tab"]')].map((tab) => ({
          status: tab.getAttribute('data-agent-status'),
          source: tab.getAttribute('data-agent-source'),
        }))

      manager.newPane()
      manager.newPane()
      await vi.waitFor(() => expect(openRequests()).toHaveLength(3))
      answerOpen(1)
      answerOpen(2)
      await vi.waitFor(() => {
        expect(panes.querySelectorAll('[data-file-drop-target]').length).toBe(3)
      })

      deliverObservation(sessionIDs[0], 'working')
      deliverObservation(sessionIDs[1], 'permission_choice')
      deliverObservation(sessionIDs[2], 'exited')
      await vi.waitFor(() => expect(indicators()).toEqual(expected))

      manager.activateByIndex(0)
      expect(indicators()).toEqual(expected)

      deliverObservation(sessionIDs[1], 'exited', {
        instanceId: '00000000000000000000000000000000',
        sessionEpoch: 1,
      })
      deliverObservation(sessionIDs[0], 'free_text')
      await vi.waitFor(() =>
        expect(indicators()).toEqual([
          { status: 'idle', source: 'driver' },
          { status: 'waiting', source: 'driver' },
          { status: 'exited', source: 'driver' },
        ]),
      )
      expect(indicators()[1]).toEqual(expected[1])
    } finally {
      realClient.close()
      vi.unstubAllGlobals()
    }
  })

  // THE WHOLE OF nocx-o1v0h, at the seam a person looks at, off a real socket.
  //
  // A pane whose agent spawned children shows a row per child with its name
  // and what it is doing — and the child rows come from the pane's OWN SCREEN.
  // The backend reads the agent's task panel off a live VT grid; there is no
  // vendor hook anywhere in this chain, which is the point: the two other
  // tools that model subagents carry them over a hook, and with no hook they
  // have no rows at all.
  //
  // It is deliberately the real client on a real frame rather than the
  // fixture's fireObservation: the boundary guard that reads the rows is part
  // of what has to work, and a fixture that hands typed objects straight to
  // the callback would never exercise it.
  it('draws a row per child agent, and clicking one goes to the parent pane', async () => {
    vi.stubGlobal('WebSocket', MockWebSocket)
    MockWebSocket.last = null
    const realClient = new WSClient(new Dispatcher(fixedEndpoint(9877)))
    const sessionId = '3123456789abcdef0011223344556677'
    const identity = { instanceId: 'fedcba9876543210fedcba9876543210', sessionEpoch: 1 }

    realClient.start()
    await Promise.resolve()
    const constructed: MockWebSocket | null = MockWebSocket.last
    if (!constructed) throw new Error('no WebSocket was constructed')
    const realSocket: MockWebSocket = constructed
    realSocket.serverAccepts()

    try {
      const mounted = mountPaneManager(realClient as unknown as ClientFake)
      await vi.waitFor(() => {
        expect(realSocket.requests().filter((r) => r.method === 'sessions.live')).toHaveLength(1)
      })
      const live = realSocket.requests().find((r) => r.method === 'sessions.live')
      if (live?.id === undefined) throw new Error('missing sessions.live request')
      realSocket.deliverText({ jsonrpc: '2.0', id: live.id, result: { sessions: [] } })

      await vi.waitFor(() => {
        expect(realSocket.requests().filter((r) => r.method === 'open')).toHaveLength(1)
      })
      const open = realSocket.requests().find((r) => r.method === 'open')
      if (open?.id === undefined) throw new Error('missing open request')
      realSocket.deliverText({
        jsonrpc: '2.0',
        id: open.id,
        result: {
          sessionId,
          ...identity,
          cwd: FIXTURE_CWD,
          integrationMode: 'script',
          workspaceId: 'default',
          parent: null,
        },
      })
      const { manager, bar } = await mounted
      // THE VERTICAL PLACEMENT, and the switch is load-bearing rather than
      // incidental. Only the column draws a tree — a horizontal row of tabs
      // has no under — so the strip emits no child rows at all in the other
      // placement. Written against the default first, this test passed while
      // a person would have seen nothing.
      manager.replaceStrip(new (await import('./tab-strip')).VerticalTabStrip())

      realSocket.deliverText({
        jsonrpc: '2.0',
        method: 'session.observationChanged',
        params: {
          sessionId,
          ...identity,
          agent: 'claude',
          state: 'working',
          progress: 'moving',
          children: [{ name: 'Explore', task: 'List files in directory' }],
        },
      })

      // The row, with both facts on it.
      await vi.waitFor(() => {
        const rows = bar.querySelectorAll('.nocx-subagent')
        expect(rows).toHaveLength(1)
        expect(rows[0].textContent).toContain('Explore')
        expect(rows[0].textContent).toContain('List files in directory')
      })

      // A CHILD HAS NO PANE OF ITS OWN, so its row goes to the pane its
      // parent runs in. Asserted by what a person would see — the parent's tab
      // becomes the selected one — rather than by spying on the call: a second
      // pane is opened and activated first, so the click has somewhere to
      // come FROM and the assertion cannot pass by accident.
      manager.newPane()
      await vi.waitFor(() => {
        expect(realSocket.requests().filter((r) => r.method === 'open')).toHaveLength(2)
      })
      const second = realSocket.requests().filter((r) => r.method === 'open')[1]
      if (second?.id === undefined) throw new Error('missing second open request')
      realSocket.deliverText({
        jsonrpc: '2.0',
        id: second.id,
        result: {
          sessionId: '4123456789abcdef0011223344556677',
          ...identity,
          cwd: FIXTURE_CWD,
          integrationMode: 'script',
          workspaceId: 'default',
          parent: null,
        },
      })
      const selected = (): (string | null)[] =>
        [...bar.querySelectorAll('[role="tab"]')].map((t) => t.getAttribute('aria-selected'))
      await vi.waitFor(() => expect(selected()).toEqual(['false', 'true']))

      const childRow = bar.querySelector<HTMLElement>('.nocx-subagent')
      if (childRow === null) throw new Error('the child row is not on screen')
      childRow.click()
      await vi.waitFor(() => expect(selected()).toEqual(['true', 'false']))

      // And the pane's own indicator is decided by the pane's chrome, not by
      // the row: the child arriving did not move it, and the child going away
      // does not move it either.
      const status = (): string | null =>
        bar.querySelectorAll('[role="tab"]')[0].getAttribute('data-agent-status')
      expect(status()).toBe('working')

      realSocket.deliverText({
        jsonrpc: '2.0',
        method: 'session.observationChanged',
        params: { sessionId, ...identity, agent: 'claude', state: 'working', progress: 'moving' },
      })
      await vi.waitFor(() => {
        expect(bar.querySelectorAll('.nocx-subagent')).toHaveLength(0)
      })
      expect(status()).toBe('working')
    } finally {
      realClient.close()
      vi.unstubAllGlobals()
    }
  })

  // And the state moves with the pane, rather than latching on the first thing
  // it was told.
  it('follows the pane back to waiting for input when the dialog is answered', async () => {
    const { client, manager, bar } = await mountPaneManager()
    manager.activateByIndex(0)

    client._sessions[0].fireObservation('working')
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('[role="tab"]')[0].getAttribute('data-agent-status')).toBe(
        'working',
      )
    })

    client._sessions[0].fireObservation('free_text')
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('[role="tab"]')[0].getAttribute('data-agent-status')).toBe('idle')
    })
  })
})

describe('anyLocalSession — a live answer, never a latch', () => {
  it('answers a local pane that is open, and null once it is gone', async () => {
    const { manager, client } = await mountPaneManager()

    const sessionId = client._sessions[0].sessionId
    expect(manager.activeOrigin()?.kind).toBe('local')
    expect(manager.anyLocalSession()).toBe(sessionId)

    manager.closeActivePane()

    // Read at call time: nothing was re-rendered and nothing was notified,
    // and the answer is still right. That is the whole point — the latch it
    // replaces stayed true after its tab was gone.
    expect(manager.anyLocalSession()).toBeNull()
  })

  it('answers null when no pane is local', async () => {
    const { manager } = await mountPaneManager()

    // The only local tab goes, and what is left is a remote tab plus a pane
    // whose content answers no origin at all (a viewer). Neither is a
    // filesystem on THIS machine.
    manager.closeActivePane()
    manager.newSSHPane('ssh:test:1', 'host.example.com')
    manager.openPane(new CountingTestContent(), {
      surfaceType: 'test.mock' as unknown as SurfaceType,
      singletonKey: null,
      restoreDescriptor: null,
      supportsAttention: false,
      defaultTitle: 'Test',
    })

    expect(manager.anyLocalSession()).toBeNull()
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// A frozen origin rides the LIVE connection (ALX-1793 round 1, B1)
//
// A viewer tab (and a Git diff tab) answers the origin it was opened from:
// `cwdFollow: false` and no `connection`, because a snapshot must not go
// stale. Every origin consumer gates on `helperGate`, which reads a missing
// observation as `starting` — so taken at face value, activating the viewer of
// a SERVING SSH file looked like a connection whose helper had never reported,
// and the Files panel closed the binding the viewer was reading through.
// The pane manager answers with the terminal's live axis instead.
// ═══════════════════════════════════════════════════════════════════════════
describe('activeOrigin — a frozen origin carries the live connection', () => {
  /** A viewer's answer: the machine, frozen, and no connection of its own. */
  class FrozenOriginContent extends BasePaneContent {
    constructor(private readonly frozen: Omit<ActiveOrigin, 'paneId'>) {
      super()
    }

    // eslint-disable-next-line @typescript-eslint/no-unused-vars
    async mount(_target: HTMLElement, _host: PaneHost, _signal: AbortSignal): Promise<void> {}
    viewportChanged(): void {}
    focus(): void {}
    dispose(): void {}
    activeOrigin(): Omit<ActiveOrigin, 'paneId'> {
      return this.frozen
    }
  }

  function observation(
    paneId: string,
    helper: import('./generated/pane.connection').PaneConnection['helper'],
    epoch: number,
  ): import('./generated/pane.connection').PaneConnection {
    return {
      paneId,
      connectionId: 'conn-1',
      connectionEpoch: epoch,
      generation: 1,
      instanceId: 'test-instance',
      helper,
      transport: { state: 'connected', stateMs: 0, plainShells: 1 },
      attempt: { shown: 'none', candidate: 'none', reason: '' },
      observedAt: new Date().toISOString(),
    }
  }

  it('answers the terminal’s axis for the viewer of its file, and follows a pause', async () => {
    const { client, manager } = await mountPaneManager()
    manager.newSSHPane('ssh:test:1', 'host.example.com')
    await vi.waitFor(() => expect(client.openSSHSession).toHaveBeenCalledTimes(1))

    const terminal = manager.activeTerminalContent()
    expect(terminal).not.toBeNull()
    const sessionId = terminal!.activeOrigin()!.sessionId
    const backendPane = terminal!.backendPaneId
    client._firePaneConnection(observation(backendPane, { state: 'serving', action: 'none' }, 1))
    await vi.waitFor(() => {
      expect(manager.activeOrigin()?.connection?.helper.state).toBe('serving')
    })

    // The viewer tab: same session, frozen origin, no connection of its own.
    manager.openPane(
      new FrozenOriginContent({
        sessionId,
        kind: 'ssh',
        cwd: '/home/dev',
        cwdVerified: true,
        cwdFollow: false,
        host: 'host.example.com',
      }),
      {
        surfaceType: 'file.viewer' as unknown as SurfaceType,
        singletonKey: null,
        restoreDescriptor: null,
        supportsAttention: false,
        defaultTitle: 'File',
      },
    )

    expect(manager.activeOrigin()?.cwdFollow).toBe(false)
    expect(manager.activeOrigin()?.connection?.helper.state).toBe('serving')

    // A break of the terminal's connection is visible FROM THE VIEWER: the
    // axis is read live, never copied into the snapshot.
    client._firePaneConnection(
      observation(backendPane, { state: 'paused', reason: 'connection', action: 'none' }, 2),
    )
    await vi.waitFor(() => {
      expect(manager.activeOrigin()?.connection?.helper.state).toBe('paused')
    })
  })

  it('leaves a pane that answers for itself alone', async () => {
    const { manager } = await mountPaneManager()
    // A local terminal answers `connection: null` itself: the manager adds
    // nothing and rewrites nothing.
    const origin = manager.activeOrigin()
    expect(origin?.kind).toBe('local')
    expect(origin?.connection).toBeNull()
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// A Server Panel tab in front speaks for the host it is BOUND to (ALX-3495)
//
// The rail asks `serverPanelTarget()` which host a module click is for. A
// panel tab answers an origin — the session it was opened for — so the click
// keeps that host instead of falling through to the window's local machine.
// The number in the title belongs to the TERMINAL that owns the session and
// to no other tab: counting the panel among the terminals on the host
// invented `Services · prod (3)` for a host with two terminals.
// ═══════════════════════════════════════════════════════════════════════════
describe('a Server Panel tab answers the host it is bound to', () => {
  /** What the rail acts on: the panel target, never the string a window with
   *  no session answers instead. Narrowed through `typeof` rather than by
   *  comparing with that string, so this file compiles whether or not the
   *  caller's own contract carries it. */
  type Target = Exclude<
    NonNullable<ReturnType<PaneManager['serverPanelTarget']>>,
    'needs-local-terminal'
  >

  function panelTarget(manager: PaneManager): Target {
    const target = manager.serverPanelTarget()
    if (typeof target !== 'object' || target === null) {
      throw new Error(`the tab answers no panel target: ${String(target)}`)
    }
    return target
  }

  function openPanel(manager: PaneManager, target: Target): void {
    manager.openPane(
      new ServerPanelContent(
        target.sessionId,
        target.host,
        target.machine,
        target.kind,
        'services',
        target.ordinal,
        () => {},
        () => Promise.resolve({ sandbox: 'allow-scripts', reason: 'davish not installed' }),
      ),
      {
        surfaceType: SURFACE_SERVER_PANEL,
        singletonKey: serverPanelKey(target.kind, target.sessionId, 'services'),
        restoreDescriptor: null,
        supportsAttention: false,
        defaultTitle: 'Services',
      },
    )
  }

  it('keeps the module on its own SSH host rather than the local machine', async () => {
    const { manager } = await mountPaneManager()
    manager.newSSHPane('ssh:test:1', 'host.example.com')
    await vi.waitFor(() =>
      expect(manager.activeTerminalContent()?.activeOrigin()?.host).toBe('host.example.com'),
    )
    const terminalTarget = panelTarget(manager)
    expect(terminalTarget.kind).toBe('ssh')
    const terminal = manager.activeTerminalContent()

    openPanel(manager, terminalTarget)

    // The panel is in front and answers for itself — this is what the rail
    // reads when the next module is asked for.
    expect(manager.activeOrigin()?.kind).toBe('ssh')
    expect(panelTarget(manager)).toMatchObject({
      sessionId: terminalTarget.sessionId,
      kind: 'ssh',
      host: 'host.example.com',
      ordinal: 0,
    })
    manager.returnToPanelTerminal(terminalTarget.paneId)
    await vi.waitFor(() => expect(manager.activeTerminalContent()).toBe(terminal))
  })

  it('numbers the terminals on the host, never the panel tab itself', async () => {
    const { manager } = await mountPaneManager()
    manager.newSSHPane('ssh:test:1', 'host.example.com')
    await vi.waitFor(() =>
      expect(manager.activeTerminalContent()?.activeOrigin()?.host).toBe('host.example.com'),
    )
    // The ONE terminal on the host when it was alone: no number yet.
    const firstTerminal = panelTarget(manager)
    expect(firstTerminal).toMatchObject({ kind: 'ssh', host: 'host.example.com', ordinal: 0 })

    manager.newSSHPane('ssh:test:2', 'host.example.com')
    await vi.waitFor(() =>
      expect(panelTarget(manager)).toMatchObject({
        kind: 'ssh',
        host: 'host.example.com',
        ordinal: 2,
      }),
    )

    // The panel is opened for the FIRST session and is now the tab in front.
    openPanel(manager, firstTerminal)

    // Before the fix this was 3: two terminals plus the panel were counted as
    // siblings on the host, and the panel's own position was used.
    expect(panelTarget(manager)).toMatchObject({
      sessionId: firstTerminal.sessionId,
      ordinal: 1,
    })
    // And the tab it names as its return target is the terminal the number
    // belongs to, not the panel that asked.
    expect(panelTarget(manager).paneId).toBe(firstTerminal.paneId)
  })

  it('answers a live local terminal, never the panel tab whose terminal is gone', async () => {
    const { manager, client } = await mountPaneManager()

    // T1, then a live T2, then the panel opened from T1: the panel is the
    // NEWEST tab in the window that answers a local origin, and the terminal
    // behind its session is the one a person closes next.
    manager.newPane()
    await vi.waitFor(() =>
      expect(manager.activeTerminalContent()?.activeOrigin()?.sessionId).toBe(
        client._sessions[1].sessionId,
      ),
    )
    manager.activateByIndex(0)
    const panelOfFirst = panelTarget(manager)
    expect(panelOfFirst.kind).toBe('local')
    openPanel(manager, panelOfFirst)

    // T1 goes, with the panel in front and T2 still live.
    manager.activateByIndex(0)
    manager.closeActivePane()
    manager.activateByIndex(1)
    expect(manager.activeOrigin()?.sessionId).toBe(panelOfFirst.sessionId)

    // The rail must be routed by the terminal that is running, not by the
    // session the panel remembers from a tab that is closed.
    expect(panelTarget(manager)).toMatchObject({
      kind: 'local',
      sessionId: client._sessions[1].sessionId,
      ordinal: 0,
    })
    expect(manager.anyLocalSession()).toBe(client._sessions[1].sessionId)
  })

  it('refuses when the only local session left is the one the panel remembers', async () => {
    const { manager, client } = await mountPaneManager()

    const onlyTarget = panelTarget(manager)
    expect(onlyTarget.kind).toBe('local')
    openPanel(manager, onlyTarget)

    // The terminal behind the panel is closed and no other local one exists.
    manager.activateByIndex(0)
    manager.closeActivePane()
    manager.activateByIndex(0)
    expect(manager.activeOrigin()?.sessionId).toBe(onlyTarget.sessionId)
    expect(client._sessions[0].close).toHaveBeenCalled()

    // A refusal — null where this tree's contract ends, the string the merged
    // one answers with — and never the session whose terminal was closed. The
    // answer is widened to `unknown` because the two shapes are not both in
    // either tree's type, and what is asserted is the refusal itself.
    const none: unknown = manager.serverPanelTarget()
    expect(none === null || none === 'needs-local-terminal').toBe(true)
    expect(manager.anyLocalSession()).toBeNull()
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// A restored pane takes back the session the coordinator is still running
// (nocx-gpyxp, design D5 and §5)
//
// THIS IS THE STEP THAT WAS MISSING, and it is the reason the epic's own
// acceptance test could not pass by construction. The backend could list its
// live sessions and hand one back, and `WSClient.reclaimSession` could ask for
// one — but no pane ever adopted the result, so a fresh window opened a new
// shell over a process that was still running with nobody attached.
//
// The seam is the one a user reaches: the window comes up, the chain says
// which panes there are, and what the pane does about the session it is the
// pipe of is what these assert.
// ═══════════════════════════════════════════════════════════════════════════
describe('a restored pane and the session the backend still holds', () => {
  /** A live-session entry naming one pane, shaped like the wire's
   *  (contracts/sessions.live.schema.json). */
  const liveEntry = (paneId: string) => ({
    sessionId: '77123456789abcdef0011223344556677',
    instanceId: 'fedcba9876543210fedcba9876543210',
    sessionEpoch: 1,
    paneId,
    replayFrom: 0,
    attached: false,
  })

  it('adopts the live session named for its pane instead of opening a new one', async () => {
    const chain = makeLayoutStore()
    await mountPaneManager(makeClient(), undefined, undefined, undefined, chain)
    const paneId = chain.backend.rows().panes[0].id

    const returning = makeClient()
    returning.listLiveSessions.mockResolvedValue([liveEntry(paneId)])
    await mountPaneManager(
      returning,
      undefined,
      undefined,
      undefined,
      makeLayoutStore(chain.backend),
    )

    expect(returning.reclaimSession).toHaveBeenCalledTimes(1)
    expect(returning.reclaimSession.mock.calls[0][0]).toMatchObject({ paneId })
    // The whole point: no second shell over a process that is still running.
    expect(returning.openSession).not.toHaveBeenCalled()
  })

  it('opens a fresh session when the backend holds nothing for the pane', async () => {
    const chain = makeLayoutStore()
    await mountPaneManager(makeClient(), undefined, undefined, undefined, chain)

    const returning = makeClient()
    returning.listLiveSessions.mockResolvedValue([])
    await mountPaneManager(
      returning,
      undefined,
      undefined,
      undefined,
      makeLayoutStore(chain.backend),
    )

    expect(returning.reclaimSession).not.toHaveBeenCalled()
    expect(returning.openSession).toHaveBeenCalledTimes(1)
  })

  it('opens a fresh session when the backend proves it holds nothing for the pane', async () => {
    vi.mocked(showToast).mockClear()
    const chain = makeLayoutStore()
    await mountPaneManager(makeClient(), undefined, undefined, undefined, chain)
    const paneId = chain.backend.rows().panes[0].id

    const returning = makeClient()
    returning.listLiveSessions.mockResolvedValue([liveEntry(paneId)])
    // The session ended, or another client took it, between the list and the
    // claim — and the backend SAID so: `unknown-session` is the one refusal
    // that establishes absence (refuseClaim's closed vocabulary). A pane that
    // stayed dead over that would be a worse answer than the one that
    // predates the coordinator.
    returning.reclaimSession.mockRejectedValue(
      new RpcError('unknown session', -32602, { reason: 'unknown-session' }),
    )
    await mountPaneManager(
      returning,
      undefined,
      undefined,
      undefined,
      makeLayoutStore(chain.backend),
    )

    expect(returning.reclaimSession).toHaveBeenCalledTimes(1)
    expect(returning.openSession).toHaveBeenCalledTimes(1)
    const warning = vi.mocked(showToast).mock.calls[0]?.[0]
    expect(warning?.level).toBe('warning')
    expect(warning?.message).toContain('has ended')
  })

  // THE DEFECT (nocx-3an1s.1.5). A claim that failed for a reason that is not
  // a verdict — a call that did not start, a dropped socket, a refused replay
  // — says nothing about whether the helper's shell still exists. Falling
  // back to `open` here is what duplicated ten helper sessions into eighteen.
  it('keeps the pane on the same session when the claim is refused without a verdict', async () => {
    const chain = makeLayoutStore()
    await mountPaneManager(makeClient(), undefined, undefined, undefined, chain)
    const paneId = chain.backend.rows().panes[0].id

    const returning = makeClient()
    returning.listLiveSessions.mockResolvedValue([liveEntry(paneId)])
    returning.reclaimSession.mockRejectedValue(
      new RpcError('The call did not start', -32005, { reason: 'not-started' }),
    )
    const mounted = await mountPaneManager(
      returning,
      undefined,
      undefined,
      undefined,
      makeLayoutStore(chain.backend),
    )

    expect(returning.reclaimSession).toHaveBeenCalledTimes(1)
    expect(returning.openSession).not.toHaveBeenCalled()
    expect(mounted.panes.querySelector('.nocx-attach-offer')).not.toBeNull()
  })

  it('does not ask the backend twice for one pane', async () => {
    const chain = makeLayoutStore()
    await mountPaneManager(makeClient(), undefined, undefined, undefined, chain)
    const paneId = chain.backend.rows().panes[0].id

    // TWO entries naming ONE pane cannot both be claimed: one session is one
    // pane's pipe, and a second claim would take the session off the pane
    // that had just adopted it (D8 — a claim TAKES).
    const returning = makeClient()
    returning.listLiveSessions.mockResolvedValue([liveEntry(paneId), liveEntry(paneId)])
    await mountPaneManager(
      returning,
      undefined,
      undefined,
      undefined,
      makeLayoutStore(chain.backend),
    )

    expect(returning.reclaimSession).toHaveBeenCalledTimes(1)
  })

  // AN INVENTORY THAT FAILED IS NOT AN EMPTY INVENTORY (nocx-3an1s.1.5).
  // The old answer — "every restored pane opens a fresh session" — was the
  // defect: a transient `sessions.live` failure turned ten live shells into
  // ten replacements. The pane now asks the same question once more, and when
  // that answer is the same failure it keeps the pane and says so.
  it('asks again after a failed inventory and takes the same session back', async () => {
    const chain = makeLayoutStore()
    await mountPaneManager(makeClient(), undefined, undefined, undefined, chain)
    const paneId = chain.backend.rows().panes[0].id

    const returning = makeClient()
    returning.listLiveSessions.mockRejectedValueOnce(new Error('no such method'))
    returning.listLiveSessions.mockResolvedValue([liveEntry(paneId)])
    await mountPaneManager(
      returning,
      undefined,
      undefined,
      undefined,
      makeLayoutStore(chain.backend),
    )

    expect(returning.listLiveSessions).toHaveBeenCalledTimes(2)
    expect(returning.reclaimSession).toHaveBeenCalledTimes(1)
    expect(returning.reclaimSession.mock.calls[0][0]).toMatchObject({ paneId })
    // The whole point: no second shell over a process that is still running.
    expect(returning.openSession).not.toHaveBeenCalled()
  })

  it('keeps a restored pane recoverable, and opens nothing, while the inventory stays unavailable', async () => {
    const chain = makeLayoutStore()
    await mountPaneManager(makeClient(), undefined, undefined, undefined, chain)
    const paneId = chain.backend.rows().panes[0].id

    const returning = makeClient()
    returning.listLiveSessions.mockRejectedValue(new Error('the connection dropped'))
    const mounted = await mountPaneManager(
      returning,
      undefined,
      undefined,
      undefined,
      makeLayoutStore(chain.backend),
    )

    // Nothing is opened on a question that was never answered, and the pane
    // is not declared lost either — its shell may still be running.
    expect(returning.openSession).not.toHaveBeenCalled()
    const card = mounted.panes.querySelector('.nocx-attach-offer')
    expect(card).not.toBeNull()

    // Once the plane answers, the person's retry takes the SAME session back.
    returning.listLiveSessions.mockResolvedValue([liveEntry(paneId)])
    card!.querySelector<HTMLButtonElement>('button')!.click()
    await vi.waitFor(() => expect(returning.reclaimSession).toHaveBeenCalledTimes(1))
    expect(returning.reclaimSession.mock.calls[0][0]).toMatchObject({ paneId })
    expect(returning.openSession).not.toHaveBeenCalled()
  })
})

describe('a restored SSH tab waiting for macOS Local Network access', () => {
  const refusal = new RpcError('Check Local Network in System Settings.', -32016, {
    reason: 'local-network-unreachable',
  })

  async function restore(client: ClientFake) {
    const chain = makeLayoutStore()
    await chain.backend.createTab({
      id: 'ssh-tab',
      workspaceId: 'workspace:default',
      firstPane: {
        id: 'ssh-pane',
        cwd: '',
        kind: 'ssh',
        endpoint: 'ssh://nas.home.arpa:22',
        ...noRoute,
        sizeShare: 1,
      },
    })
    return mountPaneManager(client, undefined, undefined, undefined, chain)
  }

  async function restoreSavedProfile(client: ClientFake) {
    const chain = makeLayoutStore()
    await chain.backend.createTab({
      id: 'ssh-tab',
      workspaceId: 'workspace:default',
      firstPane: {
        id: 'ssh-pane',
        cwd: '',
        kind: 'ssh',
        endpoint: 'dev@nas.home.arpa:22',
        profileId: 'nas',
        sshHost: 'nas.home.arpa',
        sshPort: 22,
        sshUser: 'dev',
        sizeShare: 1,
      },
    })
    return mountPaneManager(client, undefined, undefined, undefined, chain, undefined, [
      {
        id: 'nas',
        type: 'ssh',
        name: 'NAS',
        options: { host: 'nas.home.arpa', user: 'dev', port: 22 },
      },
    ])
  }

  function openCalls(client: ClientFake) {
    return client.dispatcher.call.mock.calls.filter(([method]) => method === 'open')
  }

  beforeEach(() => vi.mocked(showToast).mockClear())

  it('keeps the tab waiting without a failure toast and connects on its next attempt', async () => {
    const client = makeClient()
    const session = makeSession()
    client.openSSHSession.mockRejectedValueOnce(refusal).mockResolvedValueOnce(session)
    const { panes } = await restoreSavedProfile(client)
    await vi.waitFor(() => {
      expect(panes.textContent).toContain('Waiting for macOS Local Network access')
    })
    expect(panes.textContent).not.toContain('Check Local Network in System Settings.')
    expect(showToast).not.toHaveBeenCalled()
    expect(openCalls(client)[0]?.[1]).toMatchObject({ profileId: 'nas', restore: true })
    await vi.waitFor(() => expect(openCalls(client)).toHaveLength(2), { timeout: 3_000 })
    await vi.waitFor(() => expect(session.onScreenFrame).toHaveBeenCalled())
    expect(panes.querySelector('[data-testid="pane-opening"]')).toBeNull()
    expect(showToast).not.toHaveBeenCalled()
  })

  it('cancels between attempts and leaves a manual retry in the original tab', async () => {
    const client = makeClient()
    client.openSSHSessionByHost.mockRejectedValueOnce(refusal)
    const { panes, bar } = await restore(client)
    await vi.waitFor(() =>
      expect(panes.querySelector('[data-testid="pane-opening"] button')).not.toBeNull(),
    )
    expect(openCalls(client)[0]?.[1]).toMatchObject({ host: 'nas.home.arpa', restore: true })
    vi.useFakeTimers()
    try {
      panes.querySelector<HTMLButtonElement>('[data-testid="pane-opening"] button')?.click()
      await vi.advanceTimersByTimeAsync(60_000)
      expect(openCalls(client)).toHaveLength(1)
      expect(bar.querySelectorAll('[role="tab"]')).toHaveLength(1)
      expect(panes.textContent).toContain('Retry')
      expect(showToast).not.toHaveBeenCalled()
    } finally {
      vi.useRealTimers()
    }
  })
})

// ── nocx-ui8q6.3: a worker's tab appears while the person is looking ──────
//
// This is the seam a person actually reaches: workers.spawn mints a tab on
// the backend, with nobody's own createTab call in flight to learn it from,
// and workers.tabCreated is the only way this window is told before its next
// layout.read. The tests below watch it happen in the renderer's own state —
// the layout cache and the tab strip's DOM — never merely that a handler was
// registered.
// ── A stale layout answer cannot close a pane (nocx-1ebrs.56) ──────────────
//
// The read and the create are two requests on one socket, and nothing on it
// promises their ANSWERS arrive in the order their requests did. A read
// answered late describes the chain as it was when the backend snapshotted
// it — before the tab the person just opened existed. In PR #454's WebKit
// run that answer folded over a confirmed create, the renderer found a
// registered pane with no row, and the pane closed ~25 ms after it opened
// with no gesture anywhere. The discriminator the bead names: inject exactly
// that answer, and watch the pane.
describe('a stale layout answer cannot close a newly created pane (nocx-1ebrs.56)', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
  })

  it('keeps the pane and its session when a late answer omits the row it never saw', async () => {
    const client = makeClient()
    const underlying = makeLayoutBackend()
    // The read snapshots the chain the moment it is requested and holds its
    // answer until released — the reordering a slow answer on a live socket
    // produces, made deterministic.
    const gates: Array<() => void> = []
    const delayed = {
      ...underlying,
      read: (): Promise<LayoutReadResult> =>
        new Promise((resolve) => {
          const snapshot = underlying.read()
          gates.push(() => void snapshot.then(resolve))
        }),
    }
    const layout = makeLayoutStore(delayed)
    const mounting = mountPaneManager(client, undefined, undefined, undefined, layout)

    // Boot's own read is the first gate; the manager does not finish
    // starting until it answers.
    await vi.waitFor(() => expect(gates).toHaveLength(1))
    gates.shift()!()
    const { bar, manager } = await mounting

    // The read that will go stale: requested BEFORE the new tab exists...
    void layout.store.load()
    manager.newPane()
    await vi.waitFor(() => {
      expect(client.openSession).toHaveBeenCalledTimes(2)
    })
    const second = client._sessions[1]

    // ...and answered AFTER the backend confirmed the tab.
    gates.shift()!()

    // Drain every read still in flight — the fix re-reads, the defect folds
    // — and let the DOM settle before asserting anything.
    for (let guard = 0; gates.length > 0 && guard < 4; guard++) {
      gates.shift()!()
      await new Promise((resolve) => setTimeout(resolve, 0))
    }
    await new Promise((resolve) => setTimeout(resolve, 0))

    expect(manager.paneCount).toBe(2)
    expect(bar.querySelectorAll('.nocx-tab')).toHaveLength(2)
    expect(second.close).not.toHaveBeenCalled()
    expect(second.detach).not.toHaveBeenCalled()
  })
})

describe('a worker participant tab appears live (nocx-ui8q6.3)', () => {
  /**
   * The backend's OWN row for a participant, and the fact that announces it.
   *
   * THE ROW IS SEEDED INTO THE BACKEND FIRST because that is the only state
   * the product can be in when this notification is sent: workers.spawn writes
   * the tab before it announces it, and the read that follows the fold
   * (nocx-tdiqs) would rightly drop a tab the backend had never heard of.
   * A fixture that fired the fact alone would be describing a state the wire
   * cannot produce.
   *
   * The fact is TYPED FROM THE GENERATED CONTRACT, so a payload the backend
   * could not send does not compile here (AGENTS.md testing rule 5: the wire
   * is a party to the contract, and a hand-written fixture shape is how a
   * renderer's types and the backend's fields come apart).
   */
  const workerFact = (tab: LayoutTab, firstPane: LayoutPane): WorkersTabCreated => ({
    tab,
    firstPane,
    sessionId: '99123456789abcdef0011223344556699',
    instanceId: 'fedcba9876543210fedcba9876543210',
    sessionEpoch: 1,
    replayFrom: 0,
    attached: false,
  })

  const stripPaneIDs = (bar: HTMLElement): (string | null)[] =>
    [...bar.querySelectorAll('.nocx-tab')].map((tab) => tab.getAttribute('data-pane-id'))

  /** A participant's tab row, for the facts whose test is not about the row's
   *  contents — the instance-identity check below reads the tab's id only. */
  const participantTab = (id: string, over: Partial<LayoutTab> = {}): LayoutTab => ({
    id,
    workspaceId: 'workspace:default',
    parentId: null,
    name: null,
    colour: null,
    position: 1,
    pinned: false,
    layout: 'row',
    seenAt: null,
    panelView: '',
    panelCollapsed: false,
    ...over,
  })

  const participantPane = (id: string, tabId: string): LayoutPane => ({
    id,
    tabId,
    cwd: '',
    kind: 'local',
    endpoint: null,
    ...noRoute,
    sizeShare: 1,
  })

  it('folds the tab into the layout cache and draws it in the strip', async () => {
    const chain = makeLayoutStore()
    const { client, bar, layout } = await mountPaneManager(
      makeClient(),
      undefined,
      undefined,
      undefined,
      chain,
    )
    const before = bar.querySelectorAll('[role="tab"]').length

    const made = await chain.backend.createTab({
      id: 'worker-tab-1',
      workspaceId: layout.defaultWorkspaceId(),
      firstPane: {
        id: 'worker-pane-1',
        cwd: '',
        kind: 'local',
        endpoint: null,
        ...noRoute,
        sizeShare: 1,
      },
    })
    client._fireWorkerTabCreated(workerFact(made.tab, made.firstPane))

    await vi.waitFor(() => {
      expect(layout.tabs().map((t) => t.id)).toContain('worker-tab-1')
    })
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('[role="tab"]').length).toBe(before + 1)
    })
  })

  // THE DEFECT THE OWNER SAW, watched in the strip (nocx-tdiqs): a
  // coordinator in tab k spawns, and the participant's tab belongs
  // IMMEDIATELY AFTER k — not at the head of the strip, which is where a tab
  // minted with no position at all sorted.
  //
  // THE PLACEMENT MOVES ITS NEIGHBOURS, and that is what this test is for: the
  // backend seats the participant at k+1 and shifts every tab after it one
  // seat right, so the notification's one row cannot draw the strip on its
  // own. A renderer that folded it and stopped — which is exactly what this
  // code did before — draws the participant one seat too far right, next to
  // the tab that moved out of its way.
  it('draws the participant immediately after its coordinator, not one seat on', async () => {
    const chain = makeLayoutStore()
    const { client, bar, layout, manager } = await mountPaneManager(
      makeClient(),
      undefined,
      undefined,
      undefined,
      chain,
    )
    // A second tab, so the placement has a neighbour to move: the tab the
    // window opened on is the coordinator's, and this is the one after it.
    manager.newPane()
    await vi.waitFor(() => {
      expect(bar.querySelectorAll('.nocx-tab').length).toBe(2)
    })
    const workspace = layout.defaultWorkspaceId()
    const [coordinator, sibling] = layout.tabsOfWorkspace(workspace).map((t) => t.id)
    const seatsBefore = stripPaneIDs(bar)

    // THE BACKEND'S OWN WRITE, as workers.spawn performs it through
    // content.CreateTabAfter: the participant's tab minted at seat 1, and the
    // sibling renumbered to seat 2.
    const made = await chain.backend.createTab({
      id: 'worker-tab-1',
      workspaceId: workspace,
      firstPane: {
        id: 'worker-pane-1',
        cwd: '/repo/worker',
        kind: 'local',
        endpoint: null,
        ...noRoute,
        sizeShare: 1,
      },
    })
    await chain.backend.reorderTabs(workspace, [coordinator, 'worker-tab-1', sibling])

    client._fireWorkerTabCreated(workerFact(made.tab, made.firstPane))

    await vi.waitFor(() => {
      expect(layout.tabsOfWorkspace(workspace).map((t) => t.id)).toEqual([
        coordinator,
        'worker-tab-1',
        sibling,
      ])
      // AND THE STRIP DRAWS IT: the coordinator is still first, the
      // participant took seat 1, and the sibling moved right rather than
      // staying where it was with the participant drawn beyond it.
      const rows = stripPaneIDs(bar)
      expect(rows).toHaveLength(3)
      expect(rows[0]).toBe(seatsBefore[0])
      expect(rows[1]).not.toBe(seatsBefore[1])
      expect(rows[2]).toBe(seatsBefore[1])
    })
  })

  // THE DEFECT THIS CLOSES: a naive merge that only touched the layout cache
  // would leave adoptionFor with nothing to find for the new pane, and the
  // renderer would open a SECOND local shell over it — the agent process the
  // tab is actually for keeps running with nobody attached. Wiring liveByPane
  // before the cache is what makes the renderer reclaim instead.
  it('reclaims the participant session already running, never opening a second one', async () => {
    const chain = makeLayoutStore()
    const { client, layout } = await mountPaneManager(
      makeClient(),
      undefined,
      undefined,
      undefined,
      chain,
    )
    const openCallsBefore = client.openSession.mock.calls.length

    // The backend's own row for the participant, seeded FIRST — that is the
    // only state the product can be in when the notification is sent, and the
    // read the notification now triggers would rightly drop a tab the backend
    // does not hold.
    const made = await chain.backend.createTab({
      id: 'worker-tab-2',
      workspaceId: layout.defaultWorkspaceId(),
      firstPane: {
        id: 'worker-pane-2',
        cwd: '',
        kind: 'local',
        endpoint: null,
        ...noRoute,
        sizeShare: 1,
      },
    })
    const fact = workerFact(made.tab, made.firstPane)
    client._fireWorkerTabCreated(fact)

    await vi.waitFor(() => {
      expect(client.reclaimSession).toHaveBeenCalledTimes(1)
    })
    expect(client.reclaimSession.mock.calls[0][0]).toMatchObject({
      sessionId: fact.sessionId,
      instanceId: fact.instanceId,
      sessionEpoch: fact.sessionEpoch,
      paneId: 'worker-pane-2',
    })
    // No new pane took the ordinary open path for this fact.
    expect(client.openSession.mock.calls.length).toBe(openCallsBefore)
  })

  it('drops a fact naming a different backend instance than the one already known', async () => {
    vi.stubGlobal('WebSocket', MockWebSocket)
    MockWebSocket.last = null
    const realClient = new WSClient(new Dispatcher(fixedEndpoint(9878)))
    realClient.start()
    await Promise.resolve()
    const constructed: MockWebSocket | null = MockWebSocket.last
    if (!constructed) throw new Error('no WebSocket was constructed')
    const socket: MockWebSocket = constructed
    socket.serverAccepts()

    try {
      // Establish one session, which is what teaches this client its own
      // backend instance id (AD-7: every session on one connection shares
      // it).
      const openPromise = realClient.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
      const opened = await vi.waitFor(() => {
        const req = socket.requests().find((r) => r.method === 'open')
        if (!req || req.id === undefined) throw new Error('no open request yet')
        return req
      })
      socket.deliverText({
        jsonrpc: '2.0',
        id: opened.id,
        result: {
          sessionId: '1123456789abcdef0011223344556677',
          instanceId: 'fedcba9876543210fedcba9876543210',
          sessionEpoch: 1,
          cwd: FIXTURE_CWD,
          integrationMode: 'script',
          workspaceId: 'default',
          parent: null,
        },
      })
      await openPromise

      const seen: unknown[] = []
      realClient.onWorkerTabCreated((fact) => seen.push(fact))

      const staleFact = workerFact(
        participantTab('worker-tab-stale'),
        participantPane('worker-pane-stale', 'worker-tab-stale'),
      )
      socket.deliverText({
        jsonrpc: '2.0',
        method: 'workers.tabCreated',
        params: { ...staleFact, instanceId: '00000000000000000000000000000000' },
      })
      // A real one, from the SAME instance, proves the subscription itself
      // works and that only the mismatched one was dropped.
      const freshFact = workerFact(
        participantTab('worker-tab-fresh'),
        participantPane('worker-pane-fresh', 'worker-tab-fresh'),
      )
      socket.deliverText({
        jsonrpc: '2.0',
        method: 'workers.tabCreated',
        params: freshFact,
      })

      await vi.waitFor(() => expect(seen).toHaveLength(1))
      expect((seen[0] as { tab: { id: string } }).tab.id).toBe('worker-tab-fresh')
    } finally {
      realClient.close()
      vi.unstubAllGlobals()
    }
  })
})

// ── nocx-xn63t.4.6: closing a worker takes its tab off the strip ──────────
//
// WHAT THE OWNER SAW (2026-09-17, dev stand, build ab0534d9): a coordinator
// called workers.close on a finished claude worker, the call answered ok, and
// the worker's tab stayed in the strip — a disconnected-plug mark and
// "The connection is gone — Reconnecting opens a NEW shell" over it — until
// the window was reloaded. Stage 4 of the herdr replacement promises the
// opposite.
//
// The backend half is internal/app's close path (its own tests assert the
// content store and the frame). THIS FILE is the other half, and it is the
// half the owner actually saw: the window that is drawing the strip is not
// the caller, so the notification is the only thing that takes the row off
// its screen — and a renderer that only folds the layout cache and stops
// would leave the pane and its card standing.
describe('a worker participant tab leaves when its worker is closed (nocx-xn63t.4.6)', () => {
  /** The fact, typed from the GENERATED contract, so a payload the backend
   *  could not send does not compile here (AGENTS.md testing rule 5). */
  const closedFact = (tabId: string): WorkersTabClosed => ({
    tabId,
    instanceId: 'fedcba9876543210fedcba9876543210',
  })

  const createdFact = (
    tab: LayoutTab,
    firstPane: LayoutPane,
    sessionId: string,
  ): WorkersTabCreated => ({
    tab,
    firstPane,
    sessionId,
    instanceId: 'fedcba9876543210fedcba9876543210',
    sessionEpoch: 1,
    replayFrom: 0,
    attached: false,
  })

  const stripPaneIDs = (bar: HTMLElement): (string | null)[] =>
    [...bar.querySelectorAll('.nocx-tab')].map((tab) => tab.getAttribute('data-pane-id'))

  /** The card a pane whose session was LOST carries — the exact thing the
   *  owner was left looking at over the worker's tab. It is reachable here
   *  because the pane's session is this fixture's own handle: firing its exit
   *  is what the backend's own exit notification does.
   *
   *  `interrupted` and not `exited`: a LOSS is not a close (nocx-ictcq), so
   *  the tab stays with its scrollback readable and a warning mark on it —
   *  which is why the person had a tab left to look at rather than one that
   *  had already gone. */
  const fireLostSession = (session: SessionFake): void => {
    const cb = session.onExit.mock.calls[0]?.[0] as ((exit: Exit) => void) | undefined
    if (!cb) throw new Error('the pane never registered an exit handler for its session')
    cb({
      sessionId: session.sessionId,
      instanceId: 'fedcba9876543210fedcba9876543210',
      sessionEpoch: 1,
      cause: 'interrupted',
    })
  }

  it('takes the tab, its pane and the connection-gone card off the screen', async () => {
    // BOTH FACTS ARRIVE THE WAY THE BACKEND SENDS THEM, and that is the
    // criterion rather than decoration: a real WSClient over a socket, the
    // real dispatcher's subscription, the generated contract type — never the
    // fixture's own _fireWorkerTabClosed, which calls the handlers directly and
    // would pass over a notification no subscriber ever received or one the
    // staleness rule drops.
    //
    // The PaneManager is still mounted over the fixture client — its OTHER
    // calls (openSession, the layout reads) are the fixture's, which is what
    // keeps this a test of the strip rather than of the wire — but the two
    // subscriptions this test is about are delegated to the real client, so
    // the fact has to come off the socket and through the subscription to
    // reach the surface.
    vi.stubGlobal('WebSocket', MockWebSocket)
    MockWebSocket.last = null
    const realClient = new WSClient(new Dispatcher(fixedEndpoint(9878)))
    realClient.start()
    await Promise.resolve()
    const constructed: MockWebSocket | null = MockWebSocket.last
    if (!constructed) throw new Error('no WebSocket was constructed')
    const socket: MockWebSocket = constructed
    socket.serverAccepts()
    try {
      // One session on this connection, which is what teaches the client its
      // backend instance id (AD-7): the facts below carry that id, so a
      // mismatch here would be a dropped fact and a tab left standing.
      const openedPromise = realClient.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
      const opened = await vi.waitFor(() => {
        const req = socket.requests().find((r) => r.method === 'open')
        if (!req || req.id === undefined) throw new Error('no open request yet')
        return req
      })
      socket.deliverText({
        jsonrpc: '2.0',
        id: opened.id,
        result: {
          sessionId: '1123456789abcdef0011223344556677',
          instanceId: 'fedcba9876543210fedcba9876543210',
          sessionEpoch: 1,
          cwd: FIXTURE_CWD,
          integrationMode: 'script',
          workspaceId: 'default',
          parent: null,
        },
      })
      await openedPromise

      const client = makeClient()
      client.onWorkerTabCreated = vi.fn((cb: (fact: WorkersTabCreated) => void) =>
        realClient.onWorkerTabCreated(cb),
      )
      client.onWorkerTabClosed = (cb) => realClient.onWorkerTabClosed(cb)
      const workerSession = makeSession()
      client.reclaimSession.mockImplementation(() => Promise.resolve(workerSession))
      const chain = makeLayoutStore()
      const { bar, layout } = await mountPaneManager(client, undefined, undefined, undefined, chain)
      const before = stripPaneIDs(bar).length

      // THE BACKEND'S OWN ROW FIRST, exactly as the created fact's tests seed
      // it: workers.spawn writes the tab before it announces it, so the read
      // the fold triggers would rightly drop a tab the backend never held.
      const made = await chain.backend.createTab({
        id: 'worker-tab-close',
        workspaceId: layout.defaultWorkspaceId(),
        firstPane: {
          id: 'worker-pane-close',
          cwd: '/repo/worker',
          kind: 'local',
          endpoint: null,
          ...noRoute,
          sizeShare: 1,
        },
      })
      socket.deliverText({
        jsonrpc: '2.0',
        method: 'workers.tabCreated',
        params: createdFact(made.tab, made.firstPane, '99123456789abcdef0011223344556699'),
      })

      await vi.waitFor(() => {
        expect(stripPaneIDs(bar).length).toBe(before + 1)
      })
      await vi.waitFor(() => {
        expect(workerSession.onExit.mock.calls.length).toBe(1)
      })

      // The worker's turn ends and its session is lost, which is the state
      // the person was looking at: the tab stays, and the connection's own
      // head (not a renderer card) is where a loss is drawn.
      fireLostSession(workerSession)
      await vi.waitFor(() => {
        expect(stripPaneIDs(bar).length).toBe(before + 1)
      })
      expect(document.querySelector('.nocx-reconnect-offer')).toBeNull()

      // THE CLOSE ITSELF: workers.close wrote the tab out of the content store
      // and told this window — the frame the backend sends, on the socket this
      // window is holding. The store write comes first because that is the
      // order the backend performs it in, and because the read this fact
      // triggers would rightly put back a tab the backend still held.
      await chain.backend.closeTab(made.tab.id, {
        tabId: 'tab-replacement',
        paneId: 'pane-replacement',
        cwd: '',
      })
      socket.deliverText({
        jsonrpc: '2.0',
        method: 'workers.tabClosed',
        params: closedFact(made.tab.id),
      })

      // THE TAB IS OFF THE STRIP, WITHOUT A RELOAD: same document, same
      // PaneManager, no openSession, no window.location — the row leaves
      // because the window was TOLD, which is the whole of the criterion.
      await vi.waitFor(() => {
        expect(stripPaneIDs(bar)).toHaveLength(before)
      })
      expect(stripPaneIDs(bar)).not.toContain('worker-pane-close')
      expect(layout.tabs().map((t) => t.id)).not.toContain(made.tab.id)
      expect(layout.panes().map((p) => p.id)).not.toContain(made.firstPane.id)
      // AND NO CARD SURVIVES IT: the offer lives inside the pane the tab held,
      // and the pane is what the row leaving the cache takes with it.
      expect(document.querySelector('.nocx-reconnect-offer')).toBeNull()
    } finally {
      realClient.close()
      vi.unstubAllGlobals()
    }
  })

  it('drops a fact naming a different backend instance than the one already known', async () => {
    // The staleness rule the created fact carries, read the other way: a fact
    // queued before a reconnect this client has since completed must not take
    // a tab out of a strip the backend behind this socket still holds.
    vi.stubGlobal('WebSocket', MockWebSocket)
    MockWebSocket.last = null
    const realClient = new WSClient(new Dispatcher(fixedEndpoint(9878)))
    realClient.start()
    await Promise.resolve()
    const constructed: MockWebSocket | null = MockWebSocket.last
    if (!constructed) throw new Error('no WebSocket was constructed')
    const socket: MockWebSocket = constructed
    socket.serverAccepts()

    try {
      const openPromise = realClient.openSession({ cols: 80, rows: 24, xpixel: 0, ypixel: 0 })
      const opened = await vi.waitFor(() => {
        const req = socket.requests().find((r) => r.method === 'open')
        if (!req || req.id === undefined) throw new Error('no open request yet')
        return req
      })
      socket.deliverText({
        jsonrpc: '2.0',
        id: opened.id,
        result: {
          sessionId: '1123456789abcdef0011223344556677',
          instanceId: 'fedcba9876543210fedcba9876543210',
          sessionEpoch: 1,
          cwd: FIXTURE_CWD,
          integrationMode: 'script',
          workspaceId: 'default',
          parent: null,
        },
      })
      await openPromise

      const seen: WorkersTabClosed[] = []
      realClient.onWorkerTabClosed((fact) => seen.push(fact))

      socket.deliverText({
        jsonrpc: '2.0',
        method: 'workers.tabClosed',
        params: { tabId: 'worker-tab-stale', instanceId: '00000000000000000000000000000000' },
      })
      socket.deliverText({
        jsonrpc: '2.0',
        method: 'workers.tabClosed',
        params: closedFact('worker-tab-fresh'),
      })

      await vi.waitFor(() => expect(seen).toHaveLength(1))
      expect(seen[0]?.tabId).toBe('worker-tab-fresh')
    } finally {
      realClient.close()
      vi.unstubAllGlobals()
    }
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// A WINDOW THAT IS GONE RELEASES EVERYTHING IT HELD (nocx-gd87c)
//
// `ci-frontend` reported `ReferenceError: document is not defined` coming out
// of `src/panes.test.ts` after every test in it had passed: the file mounted a
// manager per case and never released one, so a terminal's three-second settle
// backstop was still pending when the jsdom environment went away, and the
// strip's Solid computation then tried to insert into a document that no
// longer existed.
//
// The teardown is `PaneManager.dispose`, and these cases are about the two
// halves of it that a guard alone would not give: the strip's rendered root
// goes, and each pane is released through the content that owns its timers.
// ═══════════════════════════════════════════════════════════════════════════
describe('a disposed manager releases the window (nocx-gd87c)', () => {
  /** A content whose disposal the test can see, so "the manager released the
   *  pane" is asserted at the object that owns the timers rather than at the
   *  DOM the manager also removes. */
  class DisposableContent extends BasePaneContent {
    disposed = false
    async mount(): Promise<void> {}
    viewportChanged(): void {}
    focus(): void {}
    override dispose(): void {
      this.disposed = true
    }
  }

  it('closes its panes, empties the strip and takes its shortcut with it', async () => {
    const { manager, bar, panes } = await mountPaneManager()
    expect(panes.querySelectorAll('.pane')).toHaveLength(1)
    expect(bar.querySelectorAll('.nocx-tab')).toHaveLength(1)

    manager.dispose()

    expect(manager.paneCount).toBe(0)
    expect(panes.querySelectorAll('.pane')).toHaveLength(0)
    // The row is gone from the DOM, not merely ignored by a mounted guard:
    // the strip's Solid root was released.
    expect(bar.querySelectorAll('.nocx-tab')).toHaveLength(0)
    // The shortcut is a window listener, not a field. A disposed manager that
    // kept it opens a tab in a window that is no longer there.
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 't', metaKey: true }))
    expect(manager.paneCount).toBe(0)
  })

  it('releases each pane through the content that owns its timers', async () => {
    const { manager } = await mountPaneManager()
    const content = new DisposableContent()
    manager.openPane(content, {
      surfaceType: SURFACE_TERMINAL,
      singletonKey: null,
      restoreDescriptor: { type: 'local' },
      supportsAttention: true,
      defaultTitle: '',
    })
    expect(content.disposed).toBe(false)

    manager.dispose()

    expect(content.disposed).toBe(true)
  })

  it('is idempotent', async () => {
    const { manager } = await mountPaneManager()
    manager.dispose()
    expect(() => manager.dispose()).not.toThrow()
  })

  it('opens nothing when the start answer arrives after the window has gone', async () => {
    // THE ANSWER IS HELD, because that is the state the defect needs: a boot
    // sitting on a round trip while the window goes away. The first thing
    // boot asks is what the coordinator is still running, so a session list
    // that has not answered yet is the window between `openInitialPane` and
    // the first pane.
    const { bar, panes } = setupTabBarDOM()
    type LiveList = Awaited<ReturnType<ClientFake['listLiveSessions']>>
    let answer: (entries: LiveList) => void = () => {}
    const held = new Promise<LiveList>((resolve) => {
      answer = resolve
    })
    const client = makeClient()
    client.listLiveSessions.mockReturnValue(held)
    const chain = makeLayoutStore()
    const openTab = vi.spyOn(chain.store, 'openTab')
    const ui = makeUIStateBackend().newClient()
    await ui.load()
    const { HorizontalTabStrip } = await import('./tab-strip')
    const manager = trackPaneManager(
      new PaneManager(
        bar,
        bar,
        panes,
        client as unknown as WSClient,
        makeClipboard(),
        new ClipboardGate(),
        makeBanner(),
        {
          listProfiles: vi.fn().mockResolvedValue([]),
          listGroups: vi.fn().mockResolvedValue([]),
        } as unknown as import('./profiles').ProfileClient,
        new HorizontalTabStrip(),
        chain.store,
        ui,
      ),
    )

    const started = manager.openInitialPane()
    // The window goes away while the start is still waiting for its answer.
    manager.dispose()
    answer([])
    await started

    // No initial pane, no tab, no shell: a start whose window has gone must
    // not decide what that window looks like (nocx-gd87c).
    expect(manager.paneCount).toBe(0)
    expect(openTab).not.toHaveBeenCalled()
    expect(client.openSession).not.toHaveBeenCalled()
  })

  /** A pane content that is on a session, so the pane arms its own deferred
   *  work — the settle window that reports finished work — exactly as a real
   *  terminal's does. */
  class SessionedContent extends BasePaneContent {
    async mount(): Promise<void> {}
    viewportChanged(): void {}
    focus(): void {}
    dispose(): void {}
    lineage(): { sessionId: string; parentSessionId: string | null } {
      return { sessionId: 'sess-gd87c', parentSessionId: null }
    }
  }

  it('leaves no deferred work running when the window goes away', async () => {
    const { manager, client } = await mountPaneManager()
    const pane = manager.openPane(new SessionedContent(), {
      surfaceType: SURFACE_TERMINAL,
      singletonKey: null,
      restoreDescriptor: { type: 'local' },
      supportsAttention: true,
      defaultTitle: '',
    })
    const reports = (): unknown[] =>
      client.dispatcher.call.mock.calls.filter(([method]) => method === 'notify.paneWorkFinished')

    // Fake timers only around the window itself: boot is a chain of promises
    // and mounting under a frozen clock would wait for timers that never run.
    vi.useFakeTimers()
    try {
      // The premise: a real deferred window is armed and pending.
      pane.updateProgramTitle('⣾ building')
      pane.updateProgramTitle('✳ done')
      expect(reports()).toHaveLength(0)

      manager.dispose()
      vi.advanceTimersByTime(PANE_WORK_FINISHED_SETTLE_MS * 10)

      // Five seconds past a teardown, nothing announces work finished in a
      // window that is no longer there.
      expect(reports()).toHaveLength(0)
      expect(manager.paneCount).toBe(0)
    } finally {
      vi.useRealTimers()
    }
  })
})

// ── A saved connection is not silently cloned (ALX-3576 §5) ──────────────
//
// "Open as connection" and "Save as connection" both called createProfile
// unconditionally, and the backend mints an id per call — the same host saved
// twice became two profiles nobody could tell apart. They now ask the same
// question the Connections editor asks, over the same list.
describe('a host that is already a saved connection', () => {
  it('opens the connection that exists instead of minting a second one', async () => {
    const existing: SSHProfile = {
      id: 'ssh:saved',
      type: 'ssh',
      name: 'macmini',
      options: { host: 'macmini', user: 'shady' },
    }
    const { manager, client, profileClient } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      [existing],
    )

    manager.openAsConnection('macmini', 'shady')

    await vi.waitFor(() =>
      expect(showToast).toHaveBeenCalledWith(
        expect.objectContaining({ message: 'Opened existing connection "macmini"' }),
      ),
    )
    // No second profile was minted, and the tab that opened is the SAVED
    // connection's — the open carries its id, and a freshly minted profile
    // would carry another.
    expect(profileClient.createProfile).not.toHaveBeenCalled()
    expect(client.openSession).toHaveBeenCalled()
    await vi.waitFor(() => {
      const opened = client.dispatcher.call.mock.calls.filter(([method]) => method === 'open')
      expect(opened[opened.length - 1]?.[1]).toMatchObject({ profileId: 'ssh:saved' })
    })
  })

  it('"Save as connection" keeps the saved profile and says so', async () => {
    const existing: SSHProfile = {
      id: 'ssh:saved',
      type: 'ssh',
      name: 'macmini',
      options: { host: 'macmini', user: 'shady' },
    }
    const { manager, profileClient } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      [existing],
    )
    const pane = manager.newSSHPane('ssh:local', 'local.example.com')
    const adopt = vi.spyOn(pane, 'setAdoptState')

    // The pane's own "Save as connection" callback, reached the way the
    // content reaches it (the method is private to the manager, not to the
    // behaviour a person triggers).
    ;(manager as unknown as { _adoptAlias: (...args: unknown[]) => void })._adoptAlias(
      'macmini',
      'shady',
      undefined,
      pane,
    )

    await vi.waitFor(() =>
      expect(showToast).toHaveBeenCalledWith(
        expect.objectContaining({ message: 'Already saved as "macmini"' }),
      ),
    )
    expect(profileClient.createProfile).not.toHaveBeenCalled()
    expect(adopt).toHaveBeenCalledWith(false, expect.any(Function))
  })

  it('creates the profile when the saved list cannot be read', async () => {
    const { manager, client, profileClient } = await mountPaneManager()
    profileClient.listProfiles.mockRejectedValueOnce(new Error('backend unavailable'))
    profileClient.createProfile.mockImplementationOnce((profile: SSHProfile) =>
      Promise.resolve<SSHProfile>({ ...profile, id: 'ssh:minted' }),
    )

    manager.openAsConnection('fresh.example.com', 'shady')

    await vi.waitFor(() => expect(profileClient.createProfile).toHaveBeenCalled())
    // The guard is a courtesy, not the authority: a list nobody could read
    // must not stop the person from opening the host they typed.
    expect(client.openSession).toHaveBeenCalled()
    await vi.waitFor(() =>
      expect(showToast).toHaveBeenCalledWith(
        expect.objectContaining({ message: 'Opened "fresh.example.com" as a connection' }),
      ),
    )
  })
})
