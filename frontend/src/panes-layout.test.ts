// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import type { NameColourDraft } from './name-colour-dialog'
import { applyRestoreOnStartup } from './restore-setting'
// Load the pane UI during collection, before measuring restore behavior.
import './panes'
import { LayoutStore } from './layout/layout-store'
import {
  resetSessionCounter,
  mountPaneManager,
  makeClient,
  makeLayoutBackend,
  makeLayoutStore,
  makeUIStateBackend,
  noRoute,
} from './test-support/panes-fixtures'
import type { SSHProfile } from './profiles'
import type { Tab as LayoutTab } from './generated/layout.read'
// The palette itself, not a stand-in for it: the regression below opens a
// connection the way a person does (nocx-xhm9e).
import { SSHQuickConnectProvider } from './quick-connect'
import { BasePaneContent, type ContentDescriptor, type ContentViewport } from './pane-content'

// The terminal renderer is mocked exactly as panes.test.ts mocks it: these
// tests are about the strip and the chain, and a real xterm in jsdom is
// neither available nor the subject.

// THE RENDERER ASKS INSTEAD OF OWNING (nocx-isoph.4, design §4.1 and §4.5).
//
// panes.test.ts covers the chrome — a pane opens, a session starts, a tab
// closes. This file covers the line the bead is about: order, membership and
// decoration come from the backend, and the renderer renders what it is told.
// Each test therefore drives the REAL PaneManager against the in-memory chain
// and asserts what the STRIP shows, not what a method returned.

const showConfirmMock = vi.fn()
const workspaceCreateMock = vi.fn()
const workspaceEditMock = vi.fn()
const tabEditMock = vi.fn()
// The toast host lives in App.tsx, which these tests do not mount, so the
// outcome is asserted where it is raised. A degrade that is only in a log is
// the defect AGENTS.md names; this is how the test says it is not.
const showToastMock = vi.fn()
vi.mock('./ui/toast', () => ({
  showToast: (...args: unknown[]) => {
    showToastMock(...args)
  },
}))

// PARTIAL: name-colour-dialog.tsx renders the kit's Dialog, so a wholesale
// mock of this module leaves it without one.
vi.mock('./ui/dialog', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./ui/dialog')>()),
  showConfirm: (...args: unknown[]) => showConfirmMock(...args) as Promise<boolean>,
}))

// Naming and colouring are one form now, for both subjects (nocx-2mipw.2).
// The tests drive it through one mock and read back what was asked for.
vi.mock('./name-colour-dialog', () => ({
  showWorkspaceCreateDialog: (...args: unknown[]) =>
    workspaceCreateMock(...args) as Promise<NameColourDraft | null>,
  showWorkspaceEditDialog: (...args: unknown[]) =>
    workspaceEditMock(...args) as Promise<NameColourDraft | null>,
  showTabEditDialog: (...args: unknown[]) =>
    tabEditMock(...args) as Promise<NameColourDraft | null>,
}))

/** The rows of a chain that already holds two decorated tabs — what a
 *  backend that has been running while a renderer was reloaded holds. */
async function seededBackend({ decorate = true } = {}): Promise<
  ReturnType<typeof makeLayoutBackend>
> {
  const backend = makeLayoutBackend()
  await backend.createTab({
    id: 'tab-a',
    workspaceId: 'workspace:default',
    firstPane: {
      id: 'pane-a',
      cwd: '/repos/nocx',
      kind: 'local',
      endpoint: null,
      ...noRoute,
      sizeShare: 1,
    },
  })
  await backend.createTab({
    id: 'tab-b',
    workspaceId: 'workspace:default',
    firstPane: {
      id: 'pane-b',
      cwd: '/srv',
      kind: 'local',
      endpoint: null,
      ...noRoute,
      sizeShare: 1,
    },
  })
  if (decorate) {
    await backend.renameTab('tab-b', 'release')
    await backend.recolourTab('tab-b', 'green')
    await backend.pinTab('tab-b', true)
  }
  return backend
}

/** The smallest PaneContent that is not a terminal: a view pane, which the
 *  chain never holds — Settings and the file viewer are surfaces the window
 *  shows, not durable panes with a cwd and a pipe. */
class ViewContent extends BasePaneContent {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  mount(_t: HTMLElement, _h: unknown, _s: AbortSignal): Promise<void> {
    return Promise.resolve()
  }
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  viewportChanged(_v: ContentViewport): void {}
  focus(): void {}
  dispose(): void {}
}

function stripTabs(bar: HTMLElement): HTMLElement[] {
  return Array.from(bar.querySelectorAll<HTMLElement>('.nocx-tab'))
}

describe('the renderer draws the chain the backend holds', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
  })

  // ── THE EPIC'S HEADLINE, at the renderer's own seam ──────────────────
  it('reopens the tabs, their colours, their names and their pinning without the backend restarting', async () => {
    const backend = await seededBackend()
    const { bar } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })

    const tabs = stripTabs(bar)
    expect(tabs).toHaveLength(2)
    // Pinned first: the strip places what the backend stores, and nothing
    // here was remembered by the renderer, which has just started.
    expect(tabs[0].querySelector('.nocx-tab-title')?.textContent).toBe('release')
    expect(tabs[0].getAttribute('data-colour')).toBe('green')
    expect(tabs[0].getAttribute('data-pinned')).toBe('true')
    expect(tabs[0].querySelector('.nocx-tab-pin')).not.toBeNull()
    expect(tabs[1].getAttribute('data-colour')).toBeNull()
    expect(tabs[1].getAttribute('data-pinned')).toBeNull()
  })

  it('opens a fresh shell in each restored local pane’s saved directory', async () => {
    const backend = await seededBackend()
    const { client } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    await vi.waitFor(() => {
      expect(client.openSession.mock.calls.map((call) => call[1])).toEqual(
        expect.arrayContaining([
          { paneId: 'pane-a', cwd: '/repos/nocx', restore: true },
          { paneId: 'pane-b', cwd: '/srv', restore: true },
        ]),
      )
    })
  })

  it('opens no tab of its own when the backend already holds one', async () => {
    const backend = await seededBackend()
    const { manager, backend: b } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
    )
    // The renderer adopted what was there and minted nothing: a boot that
    // opened a pane and then read would have decided what the window looks
    // like before finding out.
    expect(manager.paneCount).toBe(2)
    expect(b.rows().tabs.map((t) => t.id)).toEqual(['tab-a', 'tab-b'])
  })

  // ── the fourth criterion: no optimistic anything ─────────────────────
  it('does NOT reorder optimistically when the backend refuses', async () => {
    const backend = await seededBackend()
    const { bar, manager } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    const before = stripTabs(bar).map((t) => t.getAttribute('data-pane-id'))
    backend.fail('reorderTabs', new Error('ids must be a permutation of the workspace tabs'))

    const [first, second] = stripTabs(bar).map((t) => Number(t.getAttribute('data-pane-id')))
    manager.reorderPane(first, second)

    // Nothing to snap back from: the strip is drawn from the cache and the
    // cache is only ever written from an answer.
    await vi.waitFor(() => {
      expect(showToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          level: 'danger',
          message: expect.stringContaining('reorder') as string,
        }),
      )
    })
    expect(stripTabs(bar).map((t) => t.getAttribute('data-pane-id'))).toEqual(before)
  })

  it('reorders when the backend accepts, in the order the backend answered', async () => {
    // Two plain tabs: a PINNED one is placed at the head whatever the
    // positions say, and the positions are what this test is about.
    const backend = await seededBackend({ decorate: false })
    const { bar, manager } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    const [first, second] = stripTabs(bar).map((t) => Number(t.getAttribute('data-pane-id')))

    // Dragging the second onto the first: it lands where the first was.
    manager.reorderPane(second, first)

    await vi.waitFor(() => {
      expect(stripTabs(bar).map((t) => Number(t.getAttribute('data-pane-id')))).toEqual([
        second,
        first,
      ])
    })
    expect(backend.rows().tabs.map((t) => t.position)).toEqual([0, 1])
  })

  // ── decoration is asked for, never applied locally ───────────────────
  it('renames a tab through the wire, and clearing the name gives the panes their say again', async () => {
    const backend = await seededBackend()
    const { bar, tabStrip } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    const paneId = Number(stripTabs(bar)[0].getAttribute('data-pane-id'))

    // Naming and colouring are one form now (nocx-2mipw.2), so the rename
    // intent opens the tab's edit dialog and what it answers is what the
    // backend is asked for.
    tabEditMock.mockResolvedValueOnce({ name: 'deploy', colour: null })
    tabStrip.onRename?.(paneId)
    await vi.waitFor(() => {
      expect(stripTabs(bar)[0].querySelector('.nocx-tab-title')?.textContent).toBe('deploy')
    })
    expect(backend.rows().tabs.find((t) => t.id === 'tab-b')?.name).toBe('deploy')

    // An empty answer CLEARS the name — a real operation, and the tab goes
    // back to the label its panes give it (§4.5). It is not a cancel, which
    // is the dialog answering null and is asserted below.
    tabEditMock.mockResolvedValueOnce({ name: '', colour: null })
    tabStrip.onRename?.(paneId)
    await vi.waitFor(() => {
      expect(backend.rows().tabs.find((t) => t.id === 'tab-b')?.name).toBeNull()
    })
    expect(stripTabs(bar)[0].querySelector('.nocx-tab-title')?.textContent).not.toBe('deploy')

    tabEditMock.mockResolvedValueOnce(null)
    tabStrip.onRename?.(paneId)
    await Promise.resolve()
    expect(backend.rows().tabs.find((t) => t.id === 'tab-b')?.name).toBeNull()
  })

  it('colours and pins through the wire, and shows what came back', async () => {
    const backend = await seededBackend()
    const { bar, tabStrip } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    // The unpinned, undecorated one.
    const paneId = Number(stripTabs(bar)[1].getAttribute('data-pane-id'))

    tabStrip.onRecolour?.(paneId, 'red')
    await vi.waitFor(() => {
      expect(
        stripTabs(bar)
          .find((t) => t.getAttribute('data-pane-id') === String(paneId))
          ?.getAttribute('data-colour'),
      ).toBe('red')
    })
    expect(backend.rows().tabs.find((t) => t.id === 'tab-a')?.colour).toBe('red')

    tabStrip.onPin?.(paneId, true)
    await vi.waitFor(() => {
      // Pinning moves it to the head, because that is what pinned means and
      // the strip is what applies it (layout/strip-order.ts).
      expect(stripTabs(bar)[0].getAttribute('data-pane-id')).toBe(String(paneId))
    })
    expect(backend.rows().tabs.find((t) => t.id === 'tab-a')?.pinned).toBe(true)

    tabStrip.onRecolour?.(paneId, null)
    await vi.waitFor(() => {
      expect(stripTabs(bar)[0].getAttribute('data-colour')).toBeNull()
    })
  })

  it('registers every new pane in the chain, with the ids it minted', async () => {
    const backend = makeLayoutBackend()
    const { manager, backend: b } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
    )
    await vi.waitFor(() => {
      expect(b.rows().tabs).toHaveLength(1)
    })
    manager.newPane()
    await vi.waitFor(() => {
      expect(b.rows().tabs).toHaveLength(2)
      expect(b.rows().panes).toHaveLength(2)
    })
    // Every pane in the chain has chrome, and every piece of chrome has a row.
    expect(manager.paneCount).toBe(2)
  })

  it('takes the pane off screen when the backend refuses to create it', async () => {
    const backend = makeLayoutBackend()
    const { manager, bar } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    await vi.waitFor(() => expect(stripTabs(bar)).toHaveLength(1))

    backend.fail('createTab', new Error('id already means something else'))
    manager.newPane()

    // The chrome appeared in the same turn the key was pressed — the id is
    // the renderer's — but a pane the backend refused must not stay: what is
    // on screen is what the chain holds.
    await vi.waitFor(() => {
      expect(stripTabs(bar)).toHaveLength(1)
    })
  })

  // ── the degrade is visible, not only logged ──────────────────────────
  it('says so on screen when the layout store cannot be read, and still opens a pane', async () => {
    const backend = makeLayoutBackend()
    backend.fail('read', new Error('layout store not available'))
    const { manager, bar } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })

    expect(stripTabs(bar)).toHaveLength(1)
    expect(manager.paneCount).toBe(1)
    expect(showToastMock).toHaveBeenCalledWith(
      expect.objectContaining({
        message: expect.stringContaining('not being remembered') as string,
      }),
    )
    // And nothing was written: a renderer that cannot read the chain does not
    // half-write it either.
    expect(backend.rows().tabs).toHaveLength(0)
  })
})

// ── the chain can hold a row this window does not draw ────────────────
//
// It used to be an ssh row: reconnecting needed the profile a pane was opened
// from and the chain stores an endpoint, so the row sat there with no chrome.
// It does not any more (nocx-9y4ku) — a stored connection is reopened. What
// still holds a row the renderer draws no tab for is a CLEAN START: the rows
// are read, so a tab opened in this session can be recorded beside them, and
// none of them appears.

describe('a row the renderer does not draw', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
    applyRestoreOnStartup(true)
  })

  afterEach(() => {
    applyRestoreOnStartup(true)
  })

  it('is still named in a reorder, so the backend does not refuse the whole thing', async () => {
    // Two stored tabs the window was told not to open, and two opened in
    // this session beside them.
    applyRestoreOnStartup(false)
    const backend = await seededBackend({ decorate: false })
    const { bar, manager } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    manager.newPane()
    await vi.waitFor(() => expect(stripTabs(bar)).toHaveLength(2))

    const [first, second] = stripTabs(bar).map((t) => Number(t.getAttribute('data-pane-id')))
    manager.reorderPane(second, first)

    // THE DEFECT THIS PINS: a request naming only the tabs on screen is not a
    // permutation of the workspace's tabs, and the backend refuses the whole
    // reorder — which is what shipped, and what the e2e gate found once a spec
    // had opened a tab the renderer does not draw earlier in the run. The
    // strip must move.
    await vi.waitFor(() => {
      expect(stripTabs(bar).map((t) => Number(t.getAttribute('data-pane-id')))).toEqual([
        second,
        first,
      ])
    })
    expect(showToastMock).not.toHaveBeenCalledWith(
      expect.objectContaining({ level: 'danger' as const }),
    )
    // The undrawn rows kept their place among the others rather than being
    // dropped from the order: they are rows the window is not showing, not
    // rows that stopped existing.
    expect(backend.rows().tabs).toHaveLength(4)
  })

  it('leaves a pane the chain does not hold where it already was', async () => {
    const backend = await seededBackend({ decorate: false })
    const { bar, manager } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    await vi.waitFor(() => expect(stripTabs(bar)).toHaveLength(2))

    // A view pane — Settings, a file viewer — is chrome the window shows and
    // is not in the chain at all.
    const view = manager.openPane(new ViewContent(), {
      surfaceType: 'nocx.settings' as ContentDescriptor['surfaceType'],
      singletonKey: null,
      restoreDescriptor: null,
      supportsAttention: false,
      defaultTitle: 'Settings',
    })
    await vi.waitFor(() => expect(stripTabs(bar)).toHaveLength(3))

    // Now open a tab the chain DOES hold. It is the newest, so it belongs at
    // the end — and the view pane must not be swept past it.
    //
    // "The last tab is the one that just opened" is a promise four specs make
    // (connections-settings, vault ×2, vault-settings ×2, each asserting the
    // last tab is not called Settings), and sweeping view panes to the end
    // broke all of them: the connection they had just opened appeared BEFORE
    // Settings.
    manager.newPane()
    await vi.waitFor(() => expect(stripTabs(bar)).toHaveLength(4))
    const order = stripTabs(bar).map((t) => Number(t.getAttribute('data-pane-id')))
    expect(order[2]).toBe(view.id)
    expect(order[3]).not.toBe(view.id)
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// The session names the pane it is the pipe of (nocx-rtg0.29)
//
// The backend derives a block's anchor and a session's workspace by walking
// pane -> tab -> workspace from the id the renderer sends. Sending nothing is
// the state this bead found the product in: every anchor NULL, every session
// in the default workspace, with the id sitting in the renderer all along.
// ═══════════════════════════════════════════════════════════════════════════
describe('the session names the pane it is the pipe of (nocx-rtg0.29)', () => {
  /** design §7: the ids are UUIDv7 — version nibble 7, RFC 4122 variant. */
  const UUIDV7 = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

  it('opens the session naming the pane the chain just stored', async () => {
    const backend = makeLayoutBackend()
    const { client } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })

    await vi.waitFor(() => expect(backend.rows().panes).toHaveLength(1))
    const row = backend.rows().panes[0]
    expect(row.id).toMatch(UUIDV7)

    // The id the OPEN carried is the id the CHAIN holds — one identity, not
    // two that happen to agree.
    await vi.waitFor(() => expect(client.openSession).toHaveBeenCalledTimes(1))
    expect(client.openSession.mock.calls[0][1]).toEqual({ paneId: row.id })
  })

  it('names the pane on a second tab too, not just the first', async () => {
    const backend = makeLayoutBackend()
    const { manager, client } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    await vi.waitFor(() => expect(backend.rows().panes).toHaveLength(1))

    manager.newPane()
    await vi.waitFor(() => expect(backend.rows().panes).toHaveLength(2))
    await vi.waitFor(() => expect(client.openSession).toHaveBeenCalledTimes(2))

    const opened = client.openSession.mock.calls.map((c: unknown[]) => c[1])
    expect(opened).toEqual(backend.rows().panes.map((r) => ({ paneId: r.id })))
  })

  it('names the pane on an ssh tab — an ssh tab is a pane too', async () => {
    const backend = makeLayoutBackend()
    const { manager, client } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    await vi.waitFor(() => expect(backend.rows().panes).toHaveLength(1))

    manager.newSSHPane('ssh:test:1', 'example.test')
    await vi.waitFor(() => expect(backend.rows().panes).toHaveLength(2))
    await vi.waitFor(() => expect(client.openSSHSession).toHaveBeenCalledTimes(1))

    const sshRow = backend.rows().panes.find((r) => r.kind === 'ssh')
    expect(sshRow).toBeDefined()
    expect(client.openSSHSession.mock.calls[0][2]).toEqual({ paneId: sshRow!.id })
  })

  // Criterion 4. No layout store is a DEGRADE, never a refusal: the id is
  // still minted and still one identity for history.record and
  // secrets.paneClosed — it simply names no row, so the open must not claim
  // it does. Before this bead the path opened unanchored; it still must.
  it('still opens — without a paneId — when there is no layout store', async () => {
    const backend = makeLayoutBackend()
    backend.fail('read', new Error('layout store not available'))
    const { manager, client } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })

    expect(manager.paneCount).toBe(1)
    expect(client.openSession).toHaveBeenCalledTimes(1)
    // Not `{ paneId: '' }`: an empty id is MALFORMED to validateOpenRaw and
    // refused, while an absent one is legitimate. The two must not collapse.
    expect(client.openSession.mock.calls[0][1]).toEqual({})
    expect(backend.rows().panes).toHaveLength(0)
  })

  // Criterion 5. A create the backend REFUSED leaves an id naming no row.
  // `open` refuses such an id (-32602, nocx-isoph.2) and that refusal stays,
  // so the renderer must not send it — the session opens unanchored instead.
  it('does not name a pane the backend refused to create', async () => {
    const backend = makeLayoutBackend()
    const { manager, client, bar } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
    )
    await vi.waitFor(() => expect(backend.rows().panes).toHaveLength(1))
    const admitted = backend.rows().panes[0].id

    backend.fail('createTab', new Error('id already means something else'))
    manager.newPane()

    // The chrome went up and came back down — that is the existing contract,
    // and reaching it is what says the refusal has been fully processed.
    await vi.waitFor(() => expect(stripTabs(bar)).toHaveLength(1))

    // THE INVARIANT, stated over every open rather than over a count: no
    // session names a pane the chain does not hold. In practice the refused
    // pane's chrome is disposed before its session is ever requested, so it
    // opens nothing at all — but asserting the count would be asserting that
    // race rather than the rule, and the rule is what must hold.
    const held = backend.rows().panes.map((r) => r.id)
    expect(held).toEqual([admitted])
    for (const call of client.openSession.mock.calls as unknown[][]) {
      const anchor = (call[1] ?? {}) as { paneId?: string }
      if (anchor.paneId !== undefined) expect(held).toContain(anchor.paneId)
    }
    // And the pane that WAS admitted is still named — the refusal of one
    // create does not unanchor the sessions around it.
    expect(client.openSession.mock.calls[0][1]).toEqual({ paneId: admitted })
  })
})

// ── WHICH TAB IS IN FRONT (nocx-mqie.4, ADR-0048) ──────────────────────────
//
// The chain says which tabs exist; it does not say which one a person was
// looking at, and it must not — a window is a viewport and two windows on one
// profile have two answers. That fact lives in the UI-state document, which
// the app writes without being asked. These tests drive the real client over
// a stored document and a REAL restart: a fresh mirror that knows nothing
// until it reads.
describe('the window reopens on the tab that was in front', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
  })

  /** Which row the strip is showing as selected — the only place a person
   *  can see the answer, so the only place worth asserting it. */
  function activeTabIndex(bar: HTMLElement): number {
    return stripTabs(bar).findIndex((t) => t.getAttribute('aria-selected') === 'true')
  }

  it('records the tab moved to, and opens on it next launch', async () => {
    const backend = await seededBackend({ decorate: false })
    const ui = makeUIStateBackend()

    const first = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      ui.newClient(),
    )
    // Cmd+2 — a seam a person actually reaches, rather than the private
    // activate() the implementation happens to expose.
    first.manager.activateByIndex(1)
    await vi.waitFor(() => {
      expect(activeTabIndex(first.bar)).toBe(1)
    })
    // A PANE ID and never an index: an index means nothing against a
    // different tab set, and the set is not what this document restores.
    await vi.waitFor(() => {
      expect(ui.stored().activeTab).toBe('pane-b')
    })

    const second = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      ui.newClient(),
    )

    expect(activeTabIndex(second.bar)).toBe(1)
  })

  it('does not let a transient view pane replace the durable tab that was in front', async () => {
    const backend = await seededBackend({ decorate: false })
    const ui = makeUIStateBackend()

    const { manager } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      ui.newClient(),
    )
    manager.activateByIndex(1)
    await vi.waitFor(() => {
      expect(ui.stored().activeTab).toBe('pane-b')
    })

    // Settings (or the file viewer) is a view pane: it has no row in the
    // durable chain and no boot restores it (ADR-0048: activeTab is one
    // durable pane id). Opening it must not lose the tab the person left.
    manager.openPane(new ViewContent(), {
      surfaceType: 'nocx.settings' as ContentDescriptor['surfaceType'],
      singletonKey: null,
      restoreDescriptor: null,
      supportsAttention: false,
      defaultTitle: 'Settings',
    })
    await vi.waitFor(() => {
      expect(manager.activeSurfaceType()).toBe('nocx.settings')
    })
    expect(ui.stored().activeTab).toBe('pane-b')

    // And the next launch opens on that durable tab, not on the view pane's
    // un-restorable id (which would fall back to the first tab).
    const { bar } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      ui.newClient(),
    )
    expect(activeTabIndex(bar)).toBe(1)
  })

  it('opens the first tab when the remembered pane is gone, and does not throw', async () => {
    // The tab SET is not restored yet (nocx-l21ib), so a remembered pane can
    // legitimately have gone. The window still has to open on something.
    const backend = await seededBackend({ decorate: false })
    const ui = makeUIStateBackend({ activeTab: 'pane-that-was-closed' })

    const { bar } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      ui.newClient(),
    )

    expect(stripTabs(bar)).toHaveLength(2)
    expect(activeTabIndex(bar)).toBe(0)
  })

  it('focuses the restored active pane input after its async mount finishes (nocx-8hpdi)', async () => {
    const backend = await seededBackend({ decorate: false })
    const ui = makeUIStateBackend({ activeTab: 'pane-b' })

    const restored = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      ui.newClient(),
    )

    expect(activeTabIndex(restored.bar)).toBe(1)
    const input = restored.panes.querySelector<HTMLTextAreaElement>(
      '.pane.active .ui-terminal-input',
    )
    expect(input).not.toBeNull()
    expect(document.activeElement).toBe(input)
  })

  it('does not block initialPaneReady on a slow restored SSH pane, and focuses it once mounted (nocx-8hpdi)', async () => {
    const backend = await backendWithAnSSHRow()
    const ui = makeUIStateBackend({ activeTab: 'pane-ssh' })

    const client = makeClient()
    const defaultOpen = client.openSSHSession.getMockImplementation()
    let releaseOpen!: () => void
    const gate = new Promise<void>((resolve) => {
      releaseOpen = resolve
    })
    client.openSSHSession.mockImplementation(async (...args) => {
      await gate
      return defaultOpen!(...args)
    })

    const restored = await mountPaneManager(
      client,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      ui.newClient(),
      [savedProfile()],
    )

    // initialPaneReady already resolved inside mountPaneManager without
    // waiting on the remote SSH open.
    expect(activeTabIndex(restored.bar)).toBe(0)
    await vi.waitFor(() => {
      expect(client.openSSHSession).toHaveBeenCalledTimes(1)
    })

    // Once the SSH open settles while the pane is still active, focus lands on
    // its terminal input.
    releaseOpen()
    await vi.waitFor(() => {
      const input = restored.panes.querySelector<HTMLTextAreaElement>(
        '.pane.active .ui-terminal-input',
      )
      expect(input).not.toBeNull()
      expect(document.activeElement).toBe(input)
    })
  })

  it('does not steal focus from an external input when a slow restored SSH pane finishes mounting (nocx-8hpdi)', async () => {
    const backend = await backendWithAnSSHRow()
    const ui = makeUIStateBackend({ activeTab: 'pane-ssh' })

    const client = makeClient()
    const defaultOpen = client.openSSHSession.getMockImplementation()
    let releaseOpen!: () => void
    const gate = new Promise<void>((resolve) => {
      releaseOpen = resolve
    })
    client.openSSHSession.mockImplementation(async (...args) => {
      await gate
      return defaultOpen!(...args)
    })

    const restored = await mountPaneManager(
      client,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      ui.newClient(),
      [savedProfile()],
    )

    expect(activeTabIndex(restored.bar)).toBe(0)
    await vi.waitFor(() => {
      expect(client.openSSHSession).toHaveBeenCalledTimes(1)
    })

    const onActivePaneChange = vi.fn()
    restored.manager.onActivePaneChange = onActivePaneChange

    // After initialPaneReady, the user focuses a field outside the terminal
    // (such as the tab filter) while the SSH session is still opening.
    const externalInput = document.createElement('input')
    externalInput.type = 'text'
    document.body.appendChild(externalInput)
    try {
      externalInput.focus()
      expect(document.activeElement).toBe(externalInput)

      releaseOpen()
      await vi.waitFor(() => {
        expect(
          restored.panes.querySelector<HTMLTextAreaElement>('.pane.active .ui-terminal-input'),
        ).not.toBeNull()
        expect(onActivePaneChange).toHaveBeenCalled()
      })
      await drainsMicrotasks()
      expect(activeTabIndex(restored.bar)).toBe(0)
      expect(document.activeElement).toBe(externalInput)
    } finally {
      externalInput.remove()
    }
  })

  it('keeps focus on a local tab switched to while a restored SSH pane is still opening (nocx-8hpdi)', async () => {
    const backend = await backendWithAnSSHRow()
    await backend.createTab({
      id: 'tab-local',
      workspaceId: 'workspace:default',
      firstPane: {
        id: 'pane-local',
        cwd: '/tmp',
        kind: 'local',
        endpoint: null,
        ...noRoute,
        sizeShare: 1,
      },
    })
    const ui = makeUIStateBackend({ activeTab: 'pane-ssh' })

    const client = makeClient()
    const defaultOpen = client.openSSHSession.getMockImplementation()
    let releaseOpen!: () => void
    const gate = new Promise<void>((resolve) => {
      releaseOpen = resolve
    })
    client.openSSHSession.mockImplementation(async (...args) => {
      await gate
      return defaultOpen!(...args)
    })

    const restored = await mountPaneManager(
      client,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      ui.newClient(),
      [savedProfile()],
    )

    expect(activeTabIndex(restored.bar)).toBe(0)
    await vi.waitFor(() => {
      expect(client.openSSHSession).toHaveBeenCalledTimes(1)
    })

    // Switch to the local tab before the slow SSH open resolves.
    restored.manager.activateByIndex(1)
    let localInput: HTMLTextAreaElement | null = null
    await vi.waitFor(() => {
      expect(activeTabIndex(restored.bar)).toBe(1)
      localInput = restored.panes.querySelector<HTMLTextAreaElement>(
        '.pane.active .ui-terminal-input',
      )
      expect(localInput).not.toBeNull()
      expect(document.activeElement).toBe(localInput)
    })

    releaseOpen()
    await vi.waitFor(() => {
      expect(restored.panes.querySelectorAll('.ui-terminal-input')).toHaveLength(2)
    })
    await drainsMicrotasks()
    expect(activeTabIndex(restored.bar)).toBe(1)
    expect(document.activeElement).toBe(localInput)
  })
})

// ── the panel is the tab's (nocx-ouru5.1.18) ─────────────────────────────

/** The store folds a panel answer in the continuation of the promise the fake
 *  backend handed it, so the whole wait this file needs is for that continuation
 *  to run: a bounded drain of the microtask queue, never a clock. A fold that
 *  never happens fails the assertion after it with the value actually held. */
async function drainsMicrotasks(turns = 128): Promise<void> {
  for (let turn = 0; turn < turns; turn += 1) await Promise.resolve()
}

describe('each tab remembers its own right-hand panel', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
  })

  it('reads the panel from the tab in front and writes it to that tab, not the window', async () => {
    const backend = await seededBackend({ decorate: false })
    const { manager, backend: chain } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
    )

    // A tab that has never opened a panel says so; nothing is inferred.
    expect(manager.activeTabPanel()).toEqual({ view: '', collapsed: false })

    manager.setActiveTabPanel({ view: 'ports', collapsed: false })
    await vi.waitFor(() => {
      expect(chain.rows().tabs.find((t) => t.id === 'tab-a')?.panelView).toBe('ports')
    })
    expect(manager.activeTabPanel()).toEqual({ view: 'ports', collapsed: false })

    // The OTHER tab keeps its own (empty) answer.
    manager.activateByIndex(1)
    await vi.waitFor(() => {
      expect(manager.activeTabPanel()).toEqual({ view: '', collapsed: false })
    })

    // And what tab B chose does not move tab A's row.
    manager.setActiveTabPanel({ view: 'git', collapsed: true })
    await vi.waitFor(() => {
      expect(chain.rows().tabs.find((t) => t.id === 'tab-b')?.panelView).toBe('git')
    })
    expect(chain.rows().tabs.find((t) => t.id === 'tab-a')?.panelView).toBe('ports')
    expect(chain.rows().tabs.find((t) => t.id === 'tab-b')?.panelCollapsed).toBe(true)
  })

  it('a panel chosen but not yet confirmed is what the tab shows', async () => {
    // The write is a round trip and a person can switch tabs inside it. The
    // row still says "no panel" here; the tab must show the one just chosen.
    const backend = await seededBackend({ decorate: false })
    const slow = { ...backend, setTabPanel: () => new Promise<never>(() => {}) }
    const { manager } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: new LayoutStore(slow),
      backend,
    })
    manager.setActiveTabPanel({ view: 'ports', collapsed: false })
    expect(backend.rows().tabs.find((t) => t.id === 'tab-a')?.panelView).toBe('')

    manager.activateByIndex(1)
    await vi.waitFor(() => {
      expect(manager.activeTabPanel()).toEqual({ view: '', collapsed: false })
    })
    manager.activateByIndex(0)
    await vi.waitFor(() => {
      expect(manager.activeTabPanel()).toEqual({ view: 'ports', collapsed: false })
    })
  })

  it('a write that completes clears only its own pending entry', async () => {
    // Two choices on one tab, the first answer landing after the second was
    // made (codex P2 on ADR-x7cvh8e1): Ports' completion must not delete the
    // pending Git entry, or a switch away and back would show Ports again.
    const backend = await seededBackend({ decorate: false })
    const answers: Array<{ view: string; resolve: () => void }> = []
    const controlled = {
      ...backend,
      setTabPanel: (id: string, view: string, collapsed: boolean) =>
        new Promise<{ tab: LayoutTab }>((resolve) => {
          answers.push({
            view,
            resolve: () => {
              // The fake's own row first, so a later read agrees with it.
              void backend.setTabPanel(id, view, collapsed)
              resolve({ tab: backend.rows().tabs.find((t) => t.id === id)! })
            },
          })
        }),
    }
    const store = new LayoutStore(controlled)
    const { manager } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store,
      backend,
    })

    manager.setActiveTabPanel({ view: 'ports', collapsed: false })
    manager.setActiveTabPanel({ view: 'git', collapsed: false })
    expect(answers.map((a) => a.view)).toEqual(['ports', 'git'])

    answers[0].resolve() // Ports answers first; Git has not.
    // THE ANSWER THAT LANDED IS THE ROW, even with a newer write outstanding:
    // the chain holds what Ports asked for, and a cache that skipped it would
    // disagree with the backend until some later write happened to land.
    await drainsMicrotasks()
    expect(
      store.tab('tab-a')?.panelView,
      'an answer that lands before the newer one is the row the chain holds',
    ).toBe('ports')

    manager.activateByIndex(1)
    expect(manager.activeTabPanel()).toEqual({ view: '', collapsed: false })
    manager.activateByIndex(0)
    expect(manager.activeTabPanel()).toEqual({ view: 'git', collapsed: false })

    answers[1].resolve()
    await drainsMicrotasks()
    expect(store.tab('tab-a')?.panelView).toBe('git')
    manager.activateByIndex(1)
    manager.activateByIndex(0)
    expect(manager.activeTabPanel()).toEqual({ view: 'git', collapsed: false })
  })

  it('applies the tab that comes to the front before its content starts', async () => {
    // Activation sets the tab in front and then awaits pane.start(), which
    // for a chain tab waits for its row. The chrome must follow the TAB, not
    // the content: while the create is unanswered the person is already in
    // the new tab, and a Ctrl/Cmd+B must reach THAT tab (codex P2 round 2).
    const layout = makeLayoutStore()
    const { manager, backend, bar } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      layout,
    )
    await vi.waitFor(() => expect(bar.querySelectorAll('.nocx-tab')).toHaveLength(1))

    const seen: Array<{ view: string; collapsed: boolean } | null> = []
    manager.onActiveTabChange = () => seen.push(manager.activeTabPanel())

    const holding = backend.holdCreates()
    manager.newPane()
    await vi.waitFor(() => expect(seen).toHaveLength(1))
    expect(seen[0]).toEqual({ view: '', collapsed: true })
    // The row really is absent: the tab is in front with nothing stored yet.
    expect(backend.rows().tabs).toHaveLength(1)
    holding.release()
  })

  it('keeps a panel chosen before the tab row arrives, and sends it when it does', async () => {
    // A choice made while the create is in flight must not be dropped: the
    // tab is showing it, and the write goes out once the chain carries the
    // row (codex P2 round 2).
    const layout = makeLayoutStore()
    const { manager, backend, bar } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      layout,
    )
    await vi.waitFor(() => expect(bar.querySelectorAll('.nocx-tab')).toHaveLength(1))

    const holding = backend.holdCreates()
    manager.newPane()
    // The strip carries the new row at once; the CHAIN does not (held).
    await vi.waitFor(() => expect(bar.querySelectorAll('.nocx-tab')).toHaveLength(2))
    expect(backend.rows().tabs).toHaveLength(1)

    expect(manager.activeTabPanel()).toEqual({ view: '', collapsed: true })
    manager.setActiveTabPanel({ view: 'ports', collapsed: false })
    expect(manager.activeTabPanel()).toEqual({ view: 'ports', collapsed: false })

    holding.release()
    await vi.waitFor(() => {
      expect(backend.rows().tabs.some((t) => t.panelView === 'ports')).toBe(true)
    })
  })

  it('a pane in no chain has no panel to read or write', async () => {
    const backend = await seededBackend({ decorate: false })
    const { manager } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    // Settings is a view pane: it is in no workspace and has no tab row, so
    // there is nothing to remember and nothing to write (it must not throw).
    manager.openPane(new ViewContent(), {
      surfaceType: 'nocx.settings' as ContentDescriptor['surfaceType'],
      singletonKey: null,
      restoreDescriptor: null,
      supportsAttention: false,
      defaultTitle: 'Settings',
    })
    await vi.waitFor(() => {
      expect(manager.activeSurfaceType()).toBe('nocx.settings')
    })
    expect(manager.activeTabPanel()).toBeNull()
    expect(() => manager.setActiveTabPanel({ view: 'ports', collapsed: false })).not.toThrow()
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// The setting, and the clean start it promises (nocx-yejir)
// ═══════════════════════════════════════════════════════════════════════════
describe('restore.onStartup decides what the window opens with', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
    applyRestoreOnStartup(true)
  })

  afterEach(() => {
    applyRestoreOnStartup(true)
  })

  it('ON: the stored chain is what opens', async () => {
    const backend = await seededBackend({ decorate: false })
    const { bar } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })
    await vi.waitFor(() => {
      expect(stripTabs(bar).length).toBeGreaterThan(1)
    })
  })

  it('OFF: one fresh tab, and the stored rows are left alone', async () => {
    const backend = await seededBackend({ decorate: false })
    const before = backend.rows().tabs.length
    expect(before).toBeGreaterThan(1)

    applyRestoreOnStartup(false)
    const { bar } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })

    // One tab on screen: the fresh one, and none of the stored ones.
    expect(stripTabs(bar).length).toBe(1)
    // And the chain still holds what it held, PLUS the tab just opened. Off
    // is a decision about startup, not an instruction to forget: turning it
    // back on restores what was there.
    expect(backend.rows().tabs.length).toBe(before + 1)
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// An ssh pane reconnects, or says why it did not (nocx-9y4ku)
//
// RESTORING A PANE IS NOT RESURRECTING A PROCESS (D5, ADR-0019 §3). The
// session died with the backend; what a stored connection gets is a NEW one
// to the endpoint it applies at, and nothing on screen may suggest otherwise.
//
// Three cases and only the first needed code: a pane opened AS ssh reconnects,
// an INLINE ssh (one typed inside a local pane) comes back as the local shell
// it always was, and a reconnect that fails keeps its pane and says why.
// ═══════════════════════════════════════════════════════════════════════════

/** A chain holding one stored connection: `endpoint`, plus the saved
 *  connection and route the row now carries (nocx-oalo1.9.2). The default row
 *  is a pane opened from `savedProfile()` below; pass `noRoute` alone for a
 *  hand-typed destination, and a different `profileId` for the deleted-profile
 *  case. */
async function backendWithAnSSHRow(
  endpoint = 'deploy@srv-01:22',
  id = 'pane-ssh',
  route: {
    profileId?: string | null
    sshHost?: string | null
    sshPort?: number | null
    sshUser?: string | null
  } = {},
): Promise<ReturnType<typeof makeLayoutBackend>> {
  const backend = makeLayoutBackend()
  await backend.createTab({
    id: `tab-${id}`,
    workspaceId: 'workspace:default',
    firstPane: {
      id,
      cwd: '/srv',
      kind: 'ssh',
      endpoint,
      profileId: 'profile-srv-01',
      sshHost: 'srv-01',
      sshPort: 22,
      sshUser: 'deploy',
      ...route,
      sizeShare: 1,
    },
  })
  return backend
}

/** The saved connection the endpoint above names. */
function savedProfile(over: Partial<SSHProfile['options']> = {}): SSHProfile {
  return {
    id: 'profile-srv-01',
    type: 'ssh',
    name: 'srv-01',
    options: { host: 'srv-01', user: 'deploy', port: 22, ...over },
  }
}

describe('a stored connection is reopened (nocx-9y4ku)', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
    applyRestoreOnStartup(true)
  })

  afterEach(() => {
    applyRestoreOnStartup(true)
  })

  it('reconnects through the saved connection the row names', async () => {
    const backend = await backendWithAnSSHRow()
    const { bar, client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile()],
    )

    // The tab is on screen — the row used to be adopted by nothing at all.
    await vi.waitFor(() => expect(stripTabs(bar)).toHaveLength(1))
    // THROUGH THE PROFILE THE ROW NAMED — not one this code found by matching
    // the endpoint string (nocx-yrgxc). The row is the record; the id is the
    // only part of it a second profile on the same host cannot imitate.
    await vi.waitFor(() => expect(client.openSSHSession).toHaveBeenCalledTimes(1))
    const [, profileId, anchor] = client.openSSHSession.mock.calls[0] as unknown[]
    expect(profileId).toBe('profile-srv-01')
    // THE SAME PANE, not a new one: its blocks are found by this id, so a
    // reconnect that minted a fresh identity would restore into nothing.
    expect(anchor).toEqual({ paneId: 'pane-ssh' })
    expect(backend.rows().panes.map((p) => p.id)).toEqual(['pane-ssh'])
    // And never a local shell wearing a remote tab's name.
    expect(client.openSession).not.toHaveBeenCalled()
  })

  it.each(['ended', 'pending'] as const)(
    'restores a stored pane with helper update recovery %s',
    async (status) => {
      const backend = await backendWithAnSSHRow()
      const client = makeClient()
      client.listLiveSessions.mockImplementation((observe) => {
        observe?.({ 'pane-ssh': { status, sessionId: 'b'.repeat(32) } })
        return Promise.resolve([])
      })
      const { bar, panes } = await mountPaneManager(
        client,
        undefined,
        undefined,
        undefined,
        { store: makeLayoutStore(backend).store, backend },
        undefined,
        [savedProfile()],
      )

      await vi.waitFor(() => expect(stripTabs(bar)).toHaveLength(1))
      if (status === 'ended') {
        await vi.waitFor(() =>
          expect(showToastMock).toHaveBeenCalledWith({
            level: 'warning',
            message: 'Session ended due to application update',
            // ONE SESSION, ONE LIFECYCLE NOTICE (nocx-aua3h): the key is the
            // event, so a second report about the same session replaces this
            // line instead of stacking beside it.
            key: `session-lifecycle:${'b'.repeat(32)}`,
          }),
        )
        await vi.waitFor(() => expect(client.openSSHSession).toHaveBeenCalledTimes(1))
      } else {
        await vi.waitFor(() =>
          expect(panes.textContent).toContain(
            'Could not confirm that the terminal session ended during the application update.',
          ),
        )
        expect(client.openSSHSession).not.toHaveBeenCalled()
      }
    },
  )

  it('asks the coordinator again when the user retries an unconfirmed helper close', async () => {
    const backend = await backendWithAnSSHRow()
    const sessionId = 'b'.repeat(32)
    const client = makeClient()
    let confirmClose: (() => void) | undefined
    client.listLiveSessions.mockImplementation((observe, retryPane) => {
      if (retryPane === undefined) {
        observe?.({ 'pane-ssh': { status: 'pending', sessionId } })
        return Promise.resolve([])
      }
      return new Promise((resolve) => {
        confirmClose = () => {
          observe?.({ 'pane-ssh': { status: 'ended', sessionId } })
          resolve([])
        }
      })
    })
    const { panes } = await mountPaneManager(
      client,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile()],
    )

    await vi.waitFor(() => expect(panes.textContent).toContain('Could not confirm'))
    expect(client.listLiveSessions).toHaveBeenCalledTimes(1)
    const retry = Array.from(panes.querySelectorAll('button')).find(
      (button) => button.textContent === 'Retry attachment',
    )
    expect(retry).toBeDefined()
    retry?.click()
    await vi.waitFor(() =>
      expect(client.listLiveSessions).toHaveBeenLastCalledWith(expect.any(Function), 'pane-ssh'),
    )
    expect(client.openSSHSession).not.toHaveBeenCalled()
    confirmClose?.()
    await vi.waitFor(() =>
      expect(showToastMock).toHaveBeenCalledWith({
        level: 'warning',
        message: 'Session ended due to application update',
        key: `session-lifecycle:${sessionId}`,
      }),
    )
    await vi.waitFor(() => expect(client.openSSHSession).toHaveBeenCalledTimes(1))
    expect(client.acknowledgeHelperUpdate).toHaveBeenCalledWith(sessionId)
  })

  it('reopens a bare IPv6 host the way it was opened, and binds the profile by id', async () => {
    // `::1` and `[::1]` are one host spelled twice: the endpoint carries the
    // bracketed form and the profile was saved against the bare one, so the
    // string match never found it and the pane came back without its key.
    const backend = await backendWithAnSSHRow('deploy@[::1]:2222', 'pane-v6', {
      profileId: 'profile-srv-01',
      sshHost: '::1',
      sshPort: 2222,
      sshUser: 'deploy',
    })
    const { client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile({ host: '::1', port: 2222 })],
    )

    await vi.waitFor(() => expect(client.openSSHSession).toHaveBeenCalledTimes(1))
    expect(client.openSSHSession.mock.calls[0][1]).toBe('profile-srv-01')
    expect(client.openSSHSessionByHost).not.toHaveBeenCalled()
  })

  it('reconnects through the host when the row names no connection', async () => {
    // A hand-typed destination, and a row recorded before the column existed:
    // `profileId` is null and the route is what was typed, or — when even that
    // is absent — what the endpoint still says.
    const backend = await backendWithAnSSHRow('ops@srv-02:22', 'pane-ssh', {
      ...noRoute,
      sshHost: 'srv-02',
    })
    const { client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile()],
    )

    await vi.waitFor(() => expect(client.openSSHSessionByHost).toHaveBeenCalledTimes(1))
    const [, host, user, anchor] = client.openSSHSessionByHost.mock.calls[0] as unknown[]
    expect(host).toBe('srv-02')
    expect(user).toBe('ops')
    expect(anchor).toEqual({ paneId: 'pane-ssh' })
    expect(client.openSSHSession).not.toHaveBeenCalled()
    expect(client.openSession).not.toHaveBeenCalled()
  })

  // THE PORT THE PANE APPLIES AT SURVIVES THE REOPEN (nocx-u0yy1). The chain
  // stores the endpoint — `ops@srv-02:2222` — and the reopen reads the port
  // out of it, but the open used to carry the host and the account only, so
  // the pane came back on 22 (ALX-999/ALX-1005).
  it('reopens on the port the stored endpoint names', async () => {
    const backend = await backendWithAnSSHRow('ops@srv-02:2222', 'pane-ssh', { ...noRoute })
    const { client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile()],
    )

    await vi.waitFor(() => expect(client.openSSHSessionByHost).toHaveBeenCalledTimes(1))
    const [params, host, user] = client.openSSHSessionByHost.mock.calls[0] as unknown[]
    expect(host).toBe('srv-02')
    expect(user).toBe('ops')
    expect(params).toMatchObject({ port: 2222 })
  })

  // THE ROW'S FORMAT DECIDES WHAT IT MEANS (nocx-u0yy1). A direct-host row
  // carries the `ssh://` prefix; without it, `workbox:22` is byte-identical to
  // the synthetic endpoint older rows carry for every destination, so nobody
  // could tell the person's 22 from the default.
  it('reopens a prefixed destination with no port key when it names none', async () => {
    const backend = await backendWithAnSSHRow('ssh://workbox', 'pane-ssh', { ...noRoute })
    const { client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile({ host: 'workbox' })],
    )

    await vi.waitFor(() => expect(client.openSSHSessionByHost).toHaveBeenCalledTimes(1))
    const [params, host] = client.openSSHSessionByHost.mock.calls[0] as unknown[]
    expect(host).toBe('workbox')
    expect('port' in (params as Record<string, unknown>)).toBe(false)
    expect(client.openSSHSession).not.toHaveBeenCalled()
  })

  it('reopens a prefixed :22 as the chosen port, never as a saved profile', async () => {
    const backend = await backendWithAnSSHRow('ssh://deploy@workbox:22', 'pane-ssh', { ...noRoute })
    const { client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile({ host: 'workbox', user: 'deploy' })],
    )

    await vi.waitFor(() => expect(client.openSSHSessionByHost).toHaveBeenCalledTimes(1))
    const [params, host, user] = client.openSSHSessionByHost.mock.calls[0] as unknown[]
    expect(host).toBe('workbox')
    expect(user).toBe('deploy')
    expect(params).toMatchObject({ port: 22 })
    // The person opened a HOST. A saved connection that now happens to match
    // is not the connection this pane was opened from, and reopening through
    // it would silently change where the credentials came from.
    expect(client.openSSHSession).not.toHaveBeenCalled()
  })

  it('does not invent a port for an older row that spells none', async () => {
    const backend = await backendWithAnSSHRow('workbox', 'pane-ssh', { ...noRoute })
    const { client } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })

    await vi.waitFor(() => expect(client.openSSHSessionByHost).toHaveBeenCalledTimes(1))
    const [params, host] = client.openSSHSessionByHost.mock.calls[0] as unknown[]
    expect(host).toBe('workbox')
    expect('port' in (params as Record<string, unknown>)).toBe(false)
  })

  it('does not take a connection that merely shares the address', async () => {
    // A row with no `profileId` was not opened from a connection, whatever
    // sits in the store at that address — `srv-01:22` and `deploy@srv-01:22`
    // are two destinations, and borrowing either one's credentials would log
    // in as somebody the pane never logged in as.
    const backend = await backendWithAnSSHRow('srv-01:22', 'pane-ssh', {
      profileId: null,
      sshHost: 'srv-01',
      sshPort: 22,
      sshUser: null,
    })
    const { client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile()],
    )

    await vi.waitFor(() => expect(client.openSSHSessionByHost).toHaveBeenCalledTimes(1))
    expect(client.openSSHSessionByHost.mock.calls[0][0]).toMatchObject({ restore: true })
    expect(client.openSSHSessionByHost.mock.calls[0][1]).toBe('srv-01')
    expect(client.openSSHSessionByHost.mock.calls[0][2]).toBeUndefined()
    expect(client.openSSHSession).not.toHaveBeenCalled()
  })

  // THE STORED SPELLING NEVER REACHES THE PERSON (nocx-u0yy1). The `ssh://`
  // prefix exists so a restore can tell a chosen 22 from the default; a toast
  // that repeated it would be showing our storage format where a host belongs.
  it('does not show the storage prefix when a direct-host reopen fails', async () => {
    const backend = await backendWithAnSSHRow('ssh://deploy@srv-01:22', 'pane-ssh', { ...noRoute })
    const client = makeClient()
    const down = new Error('ssh: connect to host srv-01 port 22: no route to host')
    client.openSSHSessionByHost.mockRejectedValue(down)
    await mountPaneManager(
      client,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile()],
    )

    await vi.waitFor(() =>
      expect(showToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          level: 'warning',
          message: expect.stringContaining('deploy@srv-01:22') as string,
        }),
      ),
    )
    const messages = showToastMock.mock.calls.map(
      (call) => (call[0] as { message?: string }).message ?? '',
    )
    expect(messages.join('\n')).not.toContain('ssh://')
  })

  it('falls back to the stored route when the connection it names was deleted, never to a lookalike', async () => {
    // The third regression the column exists for: `prod` was deleted and
    // `staging` was made on the same host. A string match would hand the pane
    // `staging`'s credentials and say nothing about it.
    const backend = await backendWithAnSSHRow('deploy@srv-01:22', 'pane-ssh', {
      profileId: 'profile-deleted',
      sshHost: 'srv-01',
      sshPort: 22,
      sshUser: 'deploy',
    })
    const { client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      // The lookalike: same host, same user, same port — a different id.
      [{ ...savedProfile(), id: 'profile-staging', name: 'staging' }],
    )

    await vi.waitFor(() => expect(client.openSSHSessionByHost).toHaveBeenCalledTimes(1))
    const [, host, user, anchor] = client.openSSHSessionByHost.mock.calls[0] as unknown[]
    expect(host).toBe('srv-01')
    expect(user).toBe('deploy')
    expect(anchor).toEqual({ paneId: 'pane-ssh' })
    expect(client.openSSHSession).not.toHaveBeenCalled()
    // And the row is untouched: the deleted id stays on it, so the fact is
    // still there for whoever restores it next.
    expect(backend.rows().panes.map((p) => p.profileId)).toEqual(['profile-deleted'])
  })
  it('gives two connections on one host with different ports their own panes back', async () => {
    // One address, two services: the endpoint string told them apart only by
    // the port it happened to carry, and a restore that matched on host and
    // user alone was right about the host and wrong about which connection.
    const backend = makeLayoutBackend()
    for (const [id, port, profileId] of [
      ['pane-a', 2201, 'profile-a'],
      ['pane-b', 2202, 'profile-b'],
    ] as const) {
      await backend.createTab({
        id: `tab-${id}`,
        workspaceId: 'workspace:default',
        firstPane: {
          id,
          cwd: '/srv',
          kind: 'ssh',
          endpoint: `deploy@127.0.0.1:${port}`,
          profileId,
          sshHost: '127.0.0.1',
          sshPort: port,
          sshUser: 'deploy',
          sizeShare: 1,
        },
      })
    }
    const { client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [
        { ...savedProfile({ host: '127.0.0.1', port: 2201 }), id: 'profile-a', name: 'a' },
        { ...savedProfile({ host: '127.0.0.1', port: 2202 }), id: 'profile-b', name: 'b' },
      ],
    )

    await vi.waitFor(() => expect(client.openSSHSession).toHaveBeenCalledTimes(2))
    const calls = client.openSSHSession.mock.calls.map(
      ([, profileId, anchor]) => [profileId, (anchor as { paneId: string }).paneId] as const,
    )
    expect(calls).toEqual([
      ['profile-a', 'pane-a'],
      ['profile-b', 'pane-b'],
    ])
    expect(client.openSSHSessionByHost).not.toHaveBeenCalled()
  })

  it('reads the saved connections BEFORE the chain, or the tab in front is missed', async () => {
    // Adoption is synchronous so that boot can choose the tab the person left
    // in front from panes that already exist. A lookup awaited inside
    // adoption would put the ssh pane on screen after that choice.
    const backend = await backendWithAnSSHRow()
    const { manager, profileClient } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile()],
    )
    expect(profileClient.listProfiles).toHaveBeenCalled()
    expect(manager.paneCount).toBe(1)
  })

  it('a reconnect that fails keeps its tab and says why, and never opens a local shell', async () => {
    const backend = await backendWithAnSSHRow()
    const client = makeClient()
    const down = new Error('ssh: connect to host srv-01 port 22: no route to host')
    client.openSSHSession.mockRejectedValue(down)
    client.openSSHSessionByHost.mockRejectedValue(down)
    const { bar, manager, panes } = await mountPaneManager(
      client,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [savedProfile()],
    )

    // THE PANE IS STILL THERE. A tab that quietly became a local shell would
    // be the worst answer available: the strip would say a host and the keys
    // would go to this machine.
    await vi.waitFor(() =>
      expect(showToastMock).toHaveBeenCalledWith(
        expect.objectContaining({
          level: 'warning',
          message: expect.stringContaining('deploy@srv-01:22') as string,
        }),
      ),
    )
    expect(stripTabs(bar)).toHaveLength(1)
    expect(manager.paneCount).toBe(1)
    expect(client.openSession).not.toHaveBeenCalled()
    // And the reason is where the person is looking, not only in the toast
    // that summarises the count: the pane itself says the session did not
    // start. A degrade that lives only in a log is the anti-pattern; this is
    // the product saying it.
    await vi.waitFor(() => {
      expect(panes.querySelector('[data-testid="pane-start-error"]')?.textContent ?? '').toContain(
        'no route to host',
      )
    })
    // And the row is untouched — nothing tidied the chain on the pane's way
    // down, so the next start tries again.
    expect(backend.rows().panes.map((p) => p.id)).toEqual(['pane-ssh'])
  })

  it('says it once, however many did not come back', async () => {
    const backend = await backendWithAnSSHRow('deploy@srv-01:22', 'pane-ssh')
    await backend.createTab({
      id: 'tab-ssh-2',
      workspaceId: 'workspace:default',
      firstPane: {
        id: 'pane-ssh-2',
        cwd: '/srv',
        kind: 'ssh',
        endpoint: 'deploy@srv-02:22',
        ...noRoute,
        sshHost: 'srv-02',
        sizeShare: 1,
      },
    })
    const client = makeClient()
    client.openSSHSessionByHost.mockRejectedValue(new Error('host is down'))
    await mountPaneManager(client, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })

    // One warning naming the count, not one per pane: four connections behind
    // a host that is not answering used to mean four toasts on every load,
    // and in the e2e gate a leftover one sat beside the toast another spec
    // was asserting on.
    await vi.waitFor(() => {
      const warnings = showToastMock.mock.calls.filter(
        ([t]) => (t as { level?: string }).level === 'warning',
      )
      expect(warnings).toHaveLength(1)
      expect(String((warnings[0][0] as { message: string }).message)).toContain(
        '2 connections could not be reopened',
      )
    })
  })

  it('opens no connection at all on a clean start', async () => {
    // The setting is a decision about startup, and a startup that was asked
    // to open nothing must not reach out to a host — nor raise the vault
    // unlock that reaching out would raise.
    applyRestoreOnStartup(false)
    const backend = await backendWithAnSSHRow()
    const { bar, client } = await mountPaneManager(undefined, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })

    expect(stripTabs(bar)).toHaveLength(1)
    expect(client.openSSHSession).not.toHaveBeenCalled()
    expect(client.openSSHSessionByHost).not.toHaveBeenCalled()
    expect(client.openSession).toHaveBeenCalledTimes(1)
    // The row is left exactly where it was: turning the setting back on
    // restores what was there.
    expect(backend.rows().panes.map((p) => p.id)).toContain('pane-ssh')
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// A palette connection on a non-22 port survives a restart (nocx-xhm9e)
//
// The whole round trip, through the seams a person reaches: the quick-connect
// palette lists the saved connections, activating one opens a pane, and after
// a restart that pane comes back ON ITS PROFILE — the branch that carries the
// profile's port and its key — rather than as an unauthenticated direct-host
// dial.
//
// ONE TEST RATHER THAN TWO, because either half alone passes with the product
// broken. `endpointOf` returning the right string says nothing about the
// restore, and a restore driven from a hand-written row says nothing about
// what the palette stored. The defect lived exactly between them, and that is
// how it shipped past both.
// ═══════════════════════════════════════════════════════════════════════════
describe('a connection opened from the palette comes back on its profile (nocx-xhm9e)', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
    applyRestoreOnStartup(true)
  })

  afterEach(() => {
    applyRestoreOnStartup(true)
  })

  // Neither 22 nor a default anywhere in this chain, so a port that was
  // defaulted rather than carried cannot look like a pass.
  const FIXTURE_PORT = 47311

  /** A saved connection on its own port, with a key — the shape the palette
   *  lists, and the shape only the profile branch can dial. */
  const fixtureProfile: SSHProfile = {
    id: 'profile-fixture-sshd',
    type: 'ssh',
    name: 'fixture sshd',
    options: { host: '127.0.0.1', user: 'e2e', port: FIXTURE_PORT, keyPath: '~/.ssh/id_fixture' },
  }

  it('stores the port the profile names, and reconnects through the profile after a restart', async () => {
    const backend = makeLayoutBackend()
    const first = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [fixtureProfile],
    )
    await vi.waitFor(() => expect(backend.rows().panes).toHaveLength(1))

    // THE PALETTE, wired as the composition root wires it (main.tsx): the
    // provider reads the saved connections, and activating a row reaches the
    // manager's own opener — not a lambda this test wrote, which is exactly
    // where the port used to be dropped.
    const provider = new SSHQuickConnectProvider(
      {
        listProfiles: () => Promise.resolve([fixtureProfile]),
        // The provider reads the groups with the profiles: a row's second line
        // names the group path (ALX-3577 §2). A client that answers one and not
        // the other is not a client.
        listGroups: () => Promise.resolve([]),
      } as never,
      first.manager.newSSHPane.bind(first.manager),
    )
    const rows = await provider.getItems()
    const row = rows.find((r) => r.id === fixtureProfile.id)
    expect(row).toBeDefined()
    row!.run()

    // What the chain holds is WHERE THE PANE APPLIES, and that is the
    // profile's port — not the default that used to land here.
    await vi.waitFor(() => expect(backend.rows().panes).toHaveLength(2))
    const stored = backend.rows().panes.find((p) => p.kind === 'ssh')
    expect(stored?.endpoint).toBe(`e2e@127.0.0.1:${FIXTURE_PORT}`)

    // THE RESTART: a second renderer over the same rows, knowing nothing but
    // what the chain and the profile store tell it.
    const second = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      [fixtureProfile],
    )

    // THROUGH THE PROFILE, which is the branch that carries the key. The
    // direct-host branch takes a key only from ssh -G and ~/.ssh/config, and
    // this connection has none there — so the tab used to come back on
    // "nothing to authenticate" instead of on its host.
    await vi.waitFor(() => expect(second.client.openSSHSession).toHaveBeenCalledTimes(1))
    const [, profileId, anchor] = second.client.openSSHSession.mock.calls[0] as unknown[]
    expect(profileId).toBe(fixtureProfile.id)
    // THE SAME PANE, so its blocks are still found by this id.
    expect(anchor).toEqual({ paneId: stored!.id })
    expect(second.client.openSSHSessionByHost).not.toHaveBeenCalled()
  })
})

// ═══════════════════════════════════════════════════════════════════════════
// An inline ssh comes back as the local pane it always was (nocx-9y4ku)
//
// A pane somebody typed `ssh host` inside is a LOCAL pane and its row says
// local, so the restore has nothing to decide: it starts a fresh local shell,
// exactly as D5 requires. What must survive is the provenance of the commands
// that ran on the far host — and it does, without a line of code for it,
// because the host is a column on the ENTRY and not a property of the pane
// (design §7). This is the test the design asked for in place of the code.
// ═══════════════════════════════════════════════════════════════════════════
describe('an inline ssh comes back local, and its blocks still say where they ran', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
    applyRestoreOnStartup(true)
  })

  /** The ledger's answer for one pane: one command that ran on `host`. */
  function clientWithABlockFrom(host: string, paneId: string) {
    const client = makeClient()
    client.call.mockImplementation((method: string, params?: unknown) => {
      if (method === 'ledger.query') {
        const asked = (params as { paneId?: string }).paneId
        return Promise.resolve({
          entries:
            asked === paneId
              ? [
                  {
                    id: 'entry-1',
                    seq: 1,
                    environmentId: 'env-remote',
                    host,
                    cwd: '/srv/api',
                    kind: 'shell',
                    intent: 'systemctl status api',
                    phase: 'closed',
                    status: 'success',
                    submittedAt: 1,
                    startedAt: 1,
                    endedAt: 2,
                    durationMs: 1200,
                    exitCode: 0,
                    maskedCount: 0,
                    maskedKinds: [],
                    redactions: [],
                  },
                ]
              : [],
          scope: 'everywhere',
          exhausted: true,
          hasRows: true,
          coverage: null,
        })
      }
      if (method === 'ledger.get') {
        return Promise.resolve({ entry: {}, edges: [], artifacts: [] })
      }
      return Promise.reject(new Error('no store wired (fake)'))
    })
    return client
  }

  it('starts a local shell, and the block keeps the host it ran on', async () => {
    const backend = await seededBackend({ decorate: false })
    const client = clientWithABlockFrom('srv-01', 'pane-b')
    const { manager, panes } = await mountPaneManager(client, undefined, undefined, undefined, {
      store: makeLayoutStore(backend).store,
      backend,
    })

    // Both rows say local, so both start a fresh local shell. Nothing
    // reconnects: the ssh was inside the pane, and the pane is not it.
    await vi.waitFor(() => expect(client.openSession).toHaveBeenCalledTimes(2))
    expect(client.openSSHSession).not.toHaveBeenCalled()
    expect(client.openSSHSessionByHost).not.toHaveBeenCalled()

    // The second tab's past, drawn when the person switches to it.
    manager.activateByIndex(1)
    const location = await vi.waitFor(() => {
      const el = panes.querySelector(
        '[data-restored="true"] .cmd-header-meta .ui-prompt-context [data-part="host"]',
      )
      expect(el).not.toBeNull()
      return el!
    })

    // THE BLOCK SAYS WHERE IT RAN, not where the pane is now. The pane is
    // this machine again; the command was not run on it.
    expect(location.textContent).toBe('srv-01')
  })
})

describe('only an unchosen startup panel receives the default (nocx-peg8e.1.2)', () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
    applyRestoreOnStartup(true)
  })

  it('opens Files on a fresh startup, but leaves a later tab with no panel', async () => {
    const { manager, backend } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      { view: 'files', collapsed: false },
    )
    expect(manager.activeTabPanel()).toEqual({ view: 'files', collapsed: false })
    await vi.waitFor(() => expect(backend.rows().tabs[0].panelView).toBe('files'))
    manager.newPane()
    expect(manager.activeTabPanel()).toEqual({ view: '', collapsed: true })
    await vi.waitFor(() =>
      expect(backend.rows().tabs.some((tab) => tab.panelView === '' && tab.panelCollapsed)).toBe(
        true,
      ),
    )
  })

  it('opens Files on an adopted startup tab that never chose a panel', async () => {
    const backend = await seededBackend({ decorate: false })
    const { manager } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      undefined,
      { view: 'files', collapsed: false },
    )
    expect(manager.activeTabPanel()).toEqual({ view: 'files', collapsed: false })
    await vi.waitFor(() =>
      expect(backend.rows().tabs.find((tab) => tab.panelView === 'files')).toBeDefined(),
    )
  })

  it('keeps an explicitly empty startup panel closed', async () => {
    const backend = await seededBackend({ decorate: false })
    for (const tab of backend.rows().tabs) await backend.setTabPanel(tab.id, '', true)
    const { manager } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      undefined,
      undefined,
      { view: 'files', collapsed: false },
    )
    expect(manager.activeTabPanel()).toEqual({ view: '', collapsed: true })
  })

  it('keeps a later workspace tab closed when it is restored at startup', async () => {
    workspaceCreateMock.mockResolvedValue({ name: 'work', colour: null })
    const { manager, backend } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      { view: 'files', collapsed: false },
    )
    await manager.newWorkspace()
    const member = backend
      .rows()
      .tabs.find((tab) => tab.workspaceId === manager.currentWorkspaceId())!
    await vi.waitFor(() =>
      expect(backend.rows().tabs.find((tab) => tab.id === member.id)).toMatchObject({
        panelView: '',
        panelCollapsed: true,
      }),
    )
    const pane = backend.rows().panes.find((row) => row.tabId === member.id)!
    const state = makeUIStateBackend({ activeTab: pane.id })
    const restored = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      { store: makeLayoutStore(backend).store, backend },
      state.newClient(),
      undefined,
      { view: 'files', collapsed: false },
    )
    expect(restored.manager.activeTabPanel()).toEqual({ view: '', collapsed: true })
  })

  it('opens the default on a clean start without adopting stored tabs', async () => {
    applyRestoreOnStartup(false)
    try {
      const backend = await seededBackend({ decorate: false })
      const { manager } = await mountPaneManager(
        undefined,
        undefined,
        undefined,
        undefined,
        { store: makeLayoutStore(backend).store, backend },
        undefined,
        undefined,
        { view: 'files', collapsed: false },
      )
      expect(manager.paneCount).toBe(1)
      expect(manager.activeTabPanel()).toEqual({ view: 'files', collapsed: false })
    } finally {
      applyRestoreOnStartup(true)
    }
  })
})
