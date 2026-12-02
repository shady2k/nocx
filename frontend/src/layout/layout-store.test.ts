import { describe, it, expect, vi } from 'vitest'
import { LayoutStore } from './layout-store'
import { tabLabel } from './tab-label'
import { isUuidv7 } from './uuid7'
import type { LayoutClientLike, Replacement, PaneFacts } from './layout-client'
import type { LayoutReadResult, Tab, Pane } from '../generated/layout.read'
import { noRoute } from '../test-support/panes-fixtures'

// The renderer's cache of a chain it does not own (nocx-isoph.4). What these
// tests are about is the line between the two: the cache may hold what the
// backend said, and may never decide anything itself — so a refused call
// leaves it untouched, and every write lands from the ANSWER rather than from
// the request.

const DEFAULT_WS = 'workspace:default'

function tab(id: string, over: Partial<Tab> = {}): Tab {
  return {
    id,
    workspaceId: DEFAULT_WS,
    parentId: null,
    name: null,
    colour: null,
    position: 0,
    pinned: false,
    layout: 'row',
    seenAt: null,
    panelView: '',
    panelCollapsed: false,
    ...over,
  }
}

function pane(id: string, tabId: string, over: Partial<Pane> = {}): Pane {
  return { id, tabId, cwd: '', kind: 'local', endpoint: null, ...noRoute, sizeShare: 1, ...over }
}

function snapshot(over: Partial<LayoutReadResult> = {}): LayoutReadResult {
  return {
    defaultWorkspaceId: DEFAULT_WS,
    workspaces: [{ id: DEFAULT_WS, name: 'default', position: 0, colour: null }],
    tabs: [],
    panes: [],
    ...over,
  }
}

/** The fake the store is exercised against: every method records what it was
 *  asked and answers with what a backend would. */
function fakeClient(over: Partial<LayoutClientLike> = {}): LayoutClientLike & {
  calls: Array<[string, unknown]>
} {
  const calls: Array<[string, unknown]> = []
  const base: LayoutClientLike = {
    read: () => {
      calls.push(['layout.read', {}])
      return Promise.resolve(snapshot())
    },
    createTab: (t) => {
      calls.push(['tabs.create', t])
      return Promise.resolve({
        tab: tab(t.id, { position: 0, workspaceId: t.workspaceId }),
        firstPane: pane(t.firstPane.id, t.id, { cwd: t.firstPane.cwd, kind: t.firstPane.kind }),
        replayed: false,
      })
    },
    createPane: (p: PaneFacts & { tabId: string }) => {
      calls.push(['panes.create', p])
      return Promise.resolve({ pane: pane(p.id, p.tabId), replayed: false })
    },
    setPaneCwd: (id, cwd) => {
      calls.push(['panes.setCwd', { id, cwd }])
      return Promise.resolve({ pane: pane(id, 'tab-1', { cwd }) })
    },
    renameTab: (id, name) => {
      calls.push(['tabs.rename', { id, name }])
      return Promise.resolve({ tab: tab(id, { name }) })
    },
    recolourTab: (id, colour) => {
      calls.push(['tabs.recolour', { id, colour }])
      return Promise.resolve({ tab: tab(id, { colour }) })
    },
    pinTab: (id, pinned) => {
      calls.push(['tabs.pin', { id, pinned }])
      return Promise.resolve({ tab: tab(id, { pinned }) })
    },
    setTabPanel: (id, view, collapsed) => {
      calls.push(['tabs.setPanel', { id, view, collapsed }])
      return Promise.resolve({ tab: tab(id, { panelView: view, panelCollapsed: collapsed }) })
    },
    reorderTabs: (workspaceId, ids) => {
      calls.push(['tabs.reorder', { workspaceId, ids }])
      return Promise.resolve({
        tabs: ids.map((id, position) => tab(id, { position, workspaceId })),
      })
    },
    closeTab: (id, replacement: Replacement) => {
      calls.push(['tabs.close', { id, replacement }])
      return Promise.resolve({ id })
    },
    closePane: (id, replacement: Replacement) => {
      calls.push(['panes.close', { id, replacement }])
      return Promise.resolve({ id })
    },
    createWorkspace: (ws) => {
      calls.push(['workspaces.create', ws])
      return Promise.resolve({
        workspace: { id: ws.id, name: ws.name, position: ws.position, colour: null },
        firstTab: tab(ws.firstTab.id, { workspaceId: ws.id }),
        firstPane: pane(ws.firstPane.id, ws.firstTab.id, {
          cwd: ws.firstPane.cwd,
          kind: ws.firstPane.kind,
        }),
        replayed: false,
      })
    },
    closeWorkspace: (id, replacement: Replacement) => {
      calls.push(['workspaces.close', { id, replacement }])
      return Promise.resolve({ id })
    },
    recolourWorkspace: (id: string, colour: string | null) => {
      calls.push(['workspaces.recolour', { id, colour }])
      return Promise.resolve({ workspace: { id, name: id, position: 0, colour } })
    },
    renameWorkspace: (id: string, name: string) => {
      calls.push(['workspaces.rename', { id, name }])
      return Promise.resolve({ workspace: { id, name, position: 0, colour: null } })
    },
    reorderWorkspaces: (ids: readonly string[]) => {
      calls.push(['workspaces.reorder', { ids: [...ids] }])
      return Promise.resolve({
        workspaces: ids.map((id, position) => ({ id, name: id, position, colour: null })),
      })
    },
  }
  return Object.assign({ calls }, base, over)
}

describe('LayoutStore', () => {
  // ── nocx-isoph.7: a workspace can be renamed and the set reordered ──

  it("writes a renamed workspace from the backend's answer, not from the request", async () => {
    // The answer and the request differ on purpose here. A store that cached
    // what it SENT would look identical in the happy case and be wrong in
    // every case where the backend normalised, trimmed or refused — and the
    // symptom would be a name that survives until the next read and then
    // changes under the user.
    const client = fakeClient({
      read: () =>
        Promise.resolve(
          snapshot({ workspaces: [{ id: 'ws-1', name: 'old', position: 0, colour: null }] }),
        ),
      renameWorkspace: (id: string) =>
        Promise.resolve({
          workspace: { id, name: 'what the backend stored', position: 0, colour: null },
        }),
    })
    const store = new LayoutStore(client)
    await store.load()

    await store.renameWorkspace('ws-1', 'what the user typed')

    expect(store.workspaces().map((w) => w.name)).toEqual(['what the backend stored'])
  })

  it('replaces the whole set on a reorder, in the order the backend answered', async () => {
    const client = fakeClient({
      read: () =>
        Promise.resolve(
          snapshot({
            workspaces: [
              { id: 'ws-1', name: 'one', position: 0, colour: null },
              { id: 'ws-2', name: 'two', position: 1, colour: null },
            ],
          }),
        ),
    })
    const store = new LayoutStore(client)
    await store.load()

    await store.reorderWorkspaces(['ws-2', 'ws-1'])

    expect(store.workspaces().map((w) => w.id)).toEqual(['ws-2', 'ws-1'])
    // The WHOLE order crosses the wire, because that is what the backend
    // takes — it refuses anything that is not a permutation of what it holds.
    expect(client.calls).toContainEqual(['workspaces.reorder', { ids: ['ws-2', 'ws-1'] }])
  })

  it('leaves the set exactly as it was when a reorder is refused', async () => {
    const client = fakeClient({
      read: () =>
        Promise.resolve(
          snapshot({
            workspaces: [
              { id: 'ws-1', name: 'one', position: 0, colour: null },
              { id: 'ws-2', name: 'two', position: 1, colour: null },
            ],
          }),
        ),
      reorderWorkspaces: () => Promise.reject(new Error('not a permutation')),
    })
    const store = new LayoutStore(client)
    await store.load()

    await expect(store.reorderWorkspaces(['ws-2', 'ws-1'])).rejects.toThrow('not a permutation')

    // No optimistic move to snap back from: the strip never moved.
    expect(store.workspaces().map((w) => w.id)).toEqual(['ws-1', 'ws-2'])
  })

  it('draws itself from the read and holds nothing before it', async () => {
    const client = fakeClient({
      read: () =>
        Promise.resolve(
          snapshot({
            tabs: [tab('t1', { colour: '#ff8800', pinned: true, name: 'release' })],
            panes: [pane('p1', 't1', { cwd: '/repos/nocx' })],
          }),
        ),
    })
    const store = new LayoutStore(client)
    expect(store.tabs()).toEqual([])

    await store.load()
    expect(store.tabs().map((t) => t.id)).toEqual(['t1'])
    // The decoration is the backend's and arrives whole: this is the epic's
    // headline, at the store's own seam.
    expect(store.tab('t1')?.colour).toBe('#ff8800')
    expect(store.tab('t1')?.pinned).toBe(true)
    expect(store.tab('t1')?.name).toBe('release')
    expect(store.panesOf('t1').map((p) => p.cwd)).toEqual(['/repos/nocx'])
    expect(store.defaultWorkspaceId()).toBe(DEFAULT_WS)
  })

  it('mints UUIDv7 ids for the tab and its pane, and puts them in the default workspace', async () => {
    const client = fakeClient()
    const store = new LayoutStore(client)
    await store.load()

    const opened = store.openTab({ kind: 'local', endpoint: null, cwd: '' })
    await opened.created

    expect(isUuidv7(opened.tabId)).toBe(true)
    expect(isUuidv7(opened.paneId)).toBe(true)
    const [, params] = client.calls.find(([m]) => m === 'tabs.create')!
    expect(params).toMatchObject({
      id: opened.tabId,
      workspaceId: DEFAULT_WS,
      // A LOCAL PANE CARRIES FOUR NULLS (nocx-oalo1.9.2): the saved connection
      // and the route are ssh facts, and null rather than an omission is what
      // the wire declares — the backend refuses a route on kind = local.
      firstPane: {
        id: opened.paneId,
        kind: 'local',
        endpoint: null,
        profileId: null,
        sshHost: null,
        sshPort: null,
        sshUser: null,
        sizeShare: 1,
      },
    })
    expect(store.tabs().map((t) => t.id)).toEqual([opened.tabId])
    expect(store.tabOf(opened.paneId)?.id).toBe(opened.tabId)
  })

  it('carries the saved connection and the route an ssh pane was opened at (nocx-oalo1.9.2)', async () => {
    const client = fakeClient()
    const store = new LayoutStore(client)
    await store.load()

    const opened = store.openTab({
      kind: 'ssh',
      endpoint: 'deploy@[::1]:2222',
      cwd: '',
      route: { profileId: 'profile-srv-01', host: '::1', port: 2222, user: 'deploy' },
    })
    await opened.created

    const [, params] = client.calls.find(([m]) => m === 'tabs.create')!
    expect(params).toMatchObject({
      firstPane: {
        id: opened.paneId,
        kind: 'ssh',
        endpoint: 'deploy@[::1]:2222',
        // The route's own spelling of a bare IPv6 host, not the bracketed one
        // the endpoint forces on it: that difference is the whole reason the
        // route is a column rather than a parse (nocx-yrgxc).
        profileId: 'profile-srv-01',
        sshHost: '::1',
        sshPort: 2222,
        sshUser: 'deploy',
      },
    })
  })

  it('asks the store to seat a new tab after the active tab without computing a position', async () => {
    const client = fakeClient()
    const store = new LayoutStore(client)
    await store.load()

    const activeTabId = 'active-tab'
    await store.openTab({ kind: 'local', endpoint: null, cwd: '' }, DEFAULT_WS, activeTabId).created

    const [, params] = client.calls.find(([method]) => method === 'tabs.create')!
    expect(params).toMatchObject({ workspaceId: DEFAULT_WS, afterTabId: activeTabId })
    expect(params).not.toHaveProperty('position')
  })

  it('opens a tab in the workspace the caller names, and in the default when it names none', async () => {
    // The window shows ONE workspace (§4.3), so a new tab belongs to the one
    // in front of the person who asked for it. The store does not know which
    // that is and must not guess: the caller says, and says the default when
    // that is the answer.
    const client = fakeClient()
    const store = new LayoutStore(client)
    await store.load()

    await store.openTab({ kind: 'local', endpoint: null, cwd: '' }, 'ws-1').created
    await store.openTab({ kind: 'local', endpoint: null, cwd: '' }).created

    const creates = client.calls.filter(([m]) => m === 'tabs.create').map(([, p]) => p)
    expect(creates[0]).toMatchObject({ workspaceId: 'ws-1' })
    expect(creates[1]).toMatchObject({ workspaceId: DEFAULT_WS })
  })

  // ── nocx-ui8q6.3: a worker's tab, told rather than asked for ──

  it('folds a remotely-minted tab into the cache with no network call', async () => {
    const client = fakeClient()
    const store = new LayoutStore(client)
    await store.load()
    const before = client.calls.length

    const remoteTab = tab('worker-tab-1', { name: 'codex-1' })
    const remotePane = pane('worker-pane-1', 'worker-tab-1')
    store.applyRemoteTab(remoteTab, remotePane)

    expect(store.tabs().map((t) => t.id)).toContain('worker-tab-1')
    expect(store.panesOf('worker-tab-1').map((p) => p.id)).toEqual(['worker-pane-1'])
    // A pure merge: nothing here asks the backend anything.
    expect(client.calls.length).toBe(before)
  })

  // THE READ THE NOTIFICATION TRIGGERS IS NOT ALONE ON THE WIRE (nocx-tdiqs).
  // A worker's tab appearing asks for the strip, and that read can be in
  // flight while an earlier one — a boot, a close, a second participant a
  // moment later — is still outstanding. Answers arrive in the socket's
  // order, so the STALE one can land last; folding it in would put a tab that
  // has since appeared back out of the cache.
  it('drops a read whose answer arrives after a later read was started', async () => {
    const answers: Array<(result: LayoutReadResult) => void> = []
    const client = fakeClient({ read: () => new Promise((resolve) => answers.push(resolve)) })
    const store = new LayoutStore(client)

    const first = store.load()
    const second = store.load()
    expect(answers).toHaveLength(2)

    // The LATER read answers first with the newer chain...
    answers[1](snapshot({ tabs: [tab('newer')], panes: [pane('pane-newer', 'newer')] }))
    await second
    // ...and the older one lands afterwards, describing a chain that no
    // longer exists.
    answers[0](snapshot({ tabs: [tab('older')], panes: [pane('pane-older', 'older')] }))
    await first

    expect(store.tabs().map((t) => t.id)).toEqual(['newer'])
  })

  // The ordering half the sequence above cannot see (nocx-1ebrs.56): the
  // read is requested FIRST and answered LAST, so no later request exists to
  // disqualify it — but a create answered in between has already folded the
  // tab in, and the read's snapshot was taken before that tab existed.
  // Folding it would unmake a pane the backend confirmed, and the pane layer
  // would close the pane with no gesture anywhere. The store asks again.
  it('re-reads rather than folds an answer that predates a confirmed create (nocx-1ebrs.56)', async () => {
    const answers: Array<(result: LayoutReadResult) => void> = []
    let tabsHeld: Tab[] = []
    let panesHeld: Pane[] = []
    const client = fakeClient({
      // The snapshot is taken the moment the request is made — exactly the
      // moment the backend's read handler builds its answer — and held.
      read: () => {
        const snap = snapshot({ tabs: [...tabsHeld], panes: [...panesHeld] })
        return new Promise<LayoutReadResult>((resolve) => answers.push(resolve)).then(() => snap)
      },
      createTab: (t) => {
        const made = {
          tab: tab(t.id, { workspaceId: t.workspaceId }),
          firstPane: pane(t.firstPane.id, t.id, { kind: t.firstPane.kind }),
          replayed: false,
        }
        tabsHeld = [...tabsHeld, made.tab]
        panesHeld = [...panesHeld, made.firstPane]
        return Promise.resolve(made)
      },
    })
    const store = new LayoutStore(client)

    const first = store.load()
    expect(answers).toHaveLength(1)
    answers[0](snapshot())
    await first

    // The read whose answer will be stale: requested while the chain holds
    // nothing, still in flight when the tab is created and confirmed.
    const stale = store.load()
    expect(answers).toHaveLength(2)
    const opened = store.openTab({ kind: 'local', endpoint: null, cwd: '' })
    await opened.created

    answers[1](snapshot())
    // The store re-asks rather than fold: a third read is REQUESTED once the
    // stale answer lands, and only that one may describe the chain.
    await vi.waitFor(() => expect(answers).toHaveLength(3))
    answers[2](snapshot({ tabs: [tab(opened.tabId)], panes: [pane(opened.paneId, opened.tabId)] }))
    await stale

    expect(store.panes().map((p) => p.id)).toEqual([opened.paneId])
  })

  // The same race read the other way (nocx-1ebrs.56): a remote close folded
  // while the read was in flight, and the read's snapshot still holds the
  // tab. Folding it would put a tab the backend took out back on the strip.
  it('re-reads rather than folds an answer that still holds a remotely closed tab (nocx-1ebrs.56)', async () => {
    const answers: Array<(result: LayoutReadResult) => void> = []
    let tabsHeld: Tab[] = []
    let panesHeld: Pane[] = []
    const client = fakeClient({
      read: () => {
        const snap = snapshot({ tabs: [...tabsHeld], panes: [...panesHeld] })
        return new Promise<LayoutReadResult>((resolve) => answers.push(resolve)).then(() => snap)
      },
    })
    const store = new LayoutStore(client)

    const first = store.load()
    expect(answers).toHaveLength(1)
    answers[0](snapshot())
    await first

    // The participant's tab appears (the notification is the backend's word
    // that the row exists), then leaves again while a read is in flight.
    const participantTab = tab('worker-tab')
    const participantPane = pane('worker-pane', 'worker-tab')
    tabsHeld = [participantTab]
    panesHeld = [participantPane]
    store.applyRemoteTab(participantTab, participantPane)
    const stale = store.load()
    expect(answers).toHaveLength(2)
    tabsHeld = []
    panesHeld = []
    store.applyRemoteTabClosed('worker-tab')

    answers[1](snapshot({ tabs: [participantTab], panes: [participantPane] }))
    await vi.waitFor(() => expect(answers).toHaveLength(3))
    answers[2](snapshot())
    await stale

    expect(store.tabs()).toEqual([])
    expect(store.panes()).toEqual([])
  })

  it('notifies its listeners when a remote tab is folded in, like every other mutation', async () => {
    const store = new LayoutStore(fakeClient())
    await store.load()
    const listener = vi.fn()
    store.onChange(listener)

    store.applyRemoteTab(tab('worker-tab-2'), pane('worker-pane-2', 'worker-tab-2'))

    expect(listener).toHaveBeenCalledTimes(1)
  })

  it('replaces an existing row rather than duplicating it, for a replayed fact', async () => {
    const store = new LayoutStore(fakeClient())
    await store.load()

    store.applyRemoteTab(tab('worker-tab-3'), pane('worker-pane-3', 'worker-tab-3'))
    store.applyRemoteTab(
      tab('worker-tab-3', { name: 'renamed' }),
      pane('worker-pane-3', 'worker-tab-3'),
    )

    expect(store.tabs().filter((t) => t.id === 'worker-tab-3')).toHaveLength(1)
    expect(store.tab('worker-tab-3')?.name).toBe('renamed')
  })

  it('refuses to open a tab before it has been told where tabs go', () => {
    const store = new LayoutStore(fakeClient())
    expect(() => store.openTab({ kind: 'local', endpoint: null, cwd: '' })).toThrow(
      /before the first read/,
    )
  })

  it('carries an ssh pane to the wire with its endpoint, and a local one without', async () => {
    const client = fakeClient()
    const store = new LayoutStore(client)
    await store.load()

    await store.openTab({ kind: 'ssh', endpoint: 'deploy@srv-01:22', cwd: '' }).created
    await store.openTab({ kind: 'local', endpoint: 'deploy@srv-01:22', cwd: '' }).created

    const creates = client.calls.filter(([m]) => m === 'tabs.create').map(([, p]) => p) as Array<{
      firstPane: PaneFacts
    }>
    expect(creates[0].firstPane).toMatchObject({ kind: 'ssh', endpoint: 'deploy@srv-01:22' })
    // An endpoint on a local pane would be refused on the way in — the empty
    // string is a real value meaning the local machine — so it never leaves.
    expect(creates[1].firstPane).toMatchObject({ kind: 'local', endpoint: null })
  })

  it('takes the decoration from the answer, not from what it asked for', async () => {
    const client = fakeClient({
      // A backend that answers with something else entirely: what the store
      // shows must be what the store HOLDS, never an echo of the request.
      recolourTab: (id) => Promise.resolve({ tab: tab(id, { colour: '#000000' }) }),
    })
    const store = new LayoutStore(client)
    await store.load()
    const opened = store.openTab({ kind: 'local', endpoint: null, cwd: '' })
    await opened.created

    await store.recolour(opened.tabId, '#ff8800')
    expect(store.tab(opened.tabId)?.colour).toBe('#000000')
  })

  it("records a tab's panel from the answer, and a refusal leaves the row as it was", async () => {
    const sent: Array<[string, unknown]> = []
    const client = fakeClient({
      // A backend that answers with something else: the cache holds the
      // ANSWER, never an echo of the request.
      setTabPanel: (id, view, collapsed) => {
        sent.push(['tabs.setPanel', { id, view, collapsed }])
        return Promise.resolve({ tab: tab(id, { panelView: 'git', panelCollapsed: false }) })
      },
    })
    const store = new LayoutStore(client)
    await store.load()
    const opened = store.openTab({ kind: 'local', endpoint: null, cwd: '' })
    await opened.created

    await store.setTabPanel(opened.tabId, 'ports', true)
    expect(sent).toEqual([['tabs.setPanel', { id: opened.tabId, view: 'ports', collapsed: true }]])
    expect(store.tab(opened.tabId)).toMatchObject({ panelView: 'git', panelCollapsed: false })

    const refusing = new LayoutStore(
      fakeClient({
        read: () => Promise.resolve(snapshot({ tabs: [tab('t1')] })),
        setTabPanel: () => Promise.reject(new Error('no such tab')),
      }),
    )
    await refusing.load()
    const changes = vi.fn()
    refusing.onChange(changes)
    await expect(refusing.setTabPanel('t1', 'ports', true)).rejects.toThrow('no such tab')
    expect(refusing.tab('t1')).toMatchObject({ panelView: '', panelCollapsed: false })
    expect(changes).not.toHaveBeenCalled()
  })

  it('keeps the LAST panel written when the answers arrive out of order', async () => {
    // The panel writes of one tab can be issued back to back — a view click
    // changes the view and then expands the rail — and the two answers can
    // come back in either order (measured: the later one first). The cache
    // must keep what the LAST REQUEST said, or the row goes backwards and the
    // tab re-opens collapsed (nocx-ouru5.1.18, the repeat-changed failure).
    const pending: Array<() => void> = []
    const client = fakeClient({
      setTabPanel: (id, view, collapsed) =>
        new Promise((resolve) => {
          pending.push(() =>
            resolve({ tab: tab(id, { panelView: view, panelCollapsed: collapsed }) }),
          )
        }),
    })
    const store = new LayoutStore(client)
    await store.load()
    const opened = store.openTab({ kind: 'local', endpoint: null, cwd: '' })
    await opened.created

    const first = store.setTabPanel(opened.tabId, 'files', true)
    const second = store.setTabPanel(opened.tabId, 'ports', false)
    // The SECOND request is answered first; the first one lands afterwards.
    pending[1]()
    await second
    pending[0]()
    await first

    expect(store.tab(opened.tabId)).toMatchObject({ panelView: 'ports', panelCollapsed: false })
  })

  it('reorders from the answer, and a refusal leaves the strip exactly where it was', async () => {
    const client = fakeClient()
    const store = new LayoutStore(client)
    await store.load()
    const a = store.openTab({ kind: 'local', endpoint: null, cwd: '' })
    await a.created
    const b = store.openTab({ kind: 'local', endpoint: null, cwd: '' })
    await b.created
    expect(store.tabs().map((t) => t.id)).toEqual([a.tabId, b.tabId])

    await store.reorder(DEFAULT_WS, [b.tabId, a.tabId])
    expect(store.tabs().map((t) => t.id)).toEqual([b.tabId, a.tabId])

    // THE ASSERTION THIS WHOLE DESIGN IS FOR: the backend refuses, and the
    // strip does not move. There is no optimistic reorder to snap back from,
    // because the cache is only ever written from an answer.
    const refusing = new LayoutStore(
      fakeClient({
        read: () =>
          Promise.resolve(
            snapshot({ tabs: [tab('t1', { position: 0 }), tab('t2', { position: 1 })] }),
          ),
        reorderTabs: () => Promise.reject(new Error('not a permutation')),
      }),
    )
    await refusing.load()
    const changes = vi.fn()
    refusing.onChange(changes)
    await expect(refusing.reorder(DEFAULT_WS, ['t2', 't1'])).rejects.toThrow('not a permutation')
    expect(refusing.tabs().map((t) => t.id)).toEqual(['t1', 't2'])
    expect(changes).not.toHaveBeenCalled()
  })

  it('closes a pane with a minted replacement and re-reads what is left', async () => {
    let read = snapshot({ tabs: [tab('t1')], panes: [pane('p1', 't1')] })
    const calls: string[] = []
    const client = fakeClient({
      read: () => {
        calls.push('layout.read')
        return Promise.resolve(read)
      },
      closePane: (id, replacement) => {
        calls.push('panes.close')
        // The backend's close is a transaction: the tab went with its last
        // pane and the replacement was minted. The renderer learns that by
        // ASKING, which is what the re-read is for.
        read = snapshot({
          tabs: [tab(replacement.tabId)],
          panes: [pane(replacement.paneId, replacement.tabId)],
        })
        return Promise.resolve({ id })
      },
    })
    const store = new LayoutStore(client)
    await store.load()

    const replacement = await store.closePane('p1')

    expect(isUuidv7(replacement.tabId)).toBe(true)
    expect(isUuidv7(replacement.paneId)).toBe(true)
    expect(store.tabs().map((t) => t.id)).toEqual([replacement.tabId])
    expect(store.panes().map((p) => p.id)).toEqual([replacement.paneId])
    // The read after the close is not an optimisation to remove: without it
    // the renderer would have to reconstruct a transaction it did not run.
    expect(calls).toEqual(['layout.read', 'panes.close', 'layout.read'])
  })

  it('creates a workspace together with its first tab and that tab s first pane', async () => {
    // §4.1: creation is always creation-with-content. There is no moment at
    // which an empty workspace exists, so the store cannot offer one either.
    const client = fakeClient()
    const store = new LayoutStore(client)
    await store.load()

    const made = store.createWorkspace('refactor-auth', 'blue', {
      kind: 'local',
      endpoint: null,
      cwd: '',
    })
    await made.created

    expect(isUuidv7(made.workspaceId)).toBe(true)
    expect(isUuidv7(made.tabId)).toBe(true)
    expect(isUuidv7(made.paneId)).toBe(true)
    const [, params] = client.calls.find(([m]) => m === 'workspaces.create')!
    expect(params).toMatchObject({
      id: made.workspaceId,
      name: 'refactor-auth',
      firstTab: { id: made.tabId },
      firstPane: { id: made.paneId, kind: 'local', endpoint: null, sizeShare: 1 },
    })
    expect(store.workspaces().map((w) => w.id)).toContain(made.workspaceId)
    expect(store.tab(made.tabId)?.workspaceId).toBe(made.workspaceId)
    expect(store.panesOf(made.tabId).map((p) => p.id)).toEqual([made.paneId])
  })

  it('leaves the cache untouched when a workspace create is refused', async () => {
    const store = new LayoutStore(
      fakeClient({ createWorkspace: () => Promise.reject(new Error('name is required')) }),
    )
    await store.load()
    const changes = vi.fn()
    store.onChange(changes)

    const made = store.createWorkspace('', 'blue', { kind: 'local', endpoint: null, cwd: '' })

    await expect(made.created).rejects.toThrow('name is required')
    expect(store.workspaces().map((w) => w.id)).toEqual([DEFAULT_WS])
    expect(changes).not.toHaveBeenCalled()
  })

  it('closes a workspace with a minted replacement and re-reads what is left', async () => {
    let read = snapshot({
      workspaces: [
        { id: DEFAULT_WS, name: 'default', position: 0, colour: null },
        { id: 'ws-1', name: 'refactor-auth', position: 1, colour: null },
      ],
      tabs: [tab('t1', { workspaceId: 'ws-1' })],
      panes: [pane('p1', 't1')],
    })
    const calls: string[] = []
    const client = fakeClient({
      read: () => {
        calls.push('layout.read')
        return Promise.resolve(read)
      },
      closeWorkspace: (id, replacement) => {
        calls.push('workspaces.close')
        // One transaction on the other side: the workspace, its tabs and
        // their panes go together, and the replacement is minted because the
        // close emptied the application.
        read = snapshot({
          tabs: [tab(replacement.tabId)],
          panes: [pane(replacement.paneId, replacement.tabId)],
        })
        return Promise.resolve({ id })
      },
    })
    const store = new LayoutStore(client)
    await store.load()

    const replacement = await store.closeWorkspace('ws-1')

    expect(isUuidv7(replacement.tabId)).toBe(true)
    expect(isUuidv7(replacement.paneId)).toBe(true)
    expect(store.workspaces().map((w) => w.id)).toEqual([DEFAULT_WS])
    expect(store.tabs().map((t) => t.id)).toEqual([replacement.tabId])
    expect(calls).toEqual(['layout.read', 'workspaces.close', 'layout.read'])
  })

  it('resolves which panes a workspace holds, including the rows nobody drew', async () => {
    // MEMBERSHIP IS RESOLVED HERE, and this test is the reason: the chain is
    // the only thing that knows an ssh row the renderer never drew is still a
    // member. A caller resolving membership from what is on screen would
    // close a workspace and leave part of it behind.
    const store = new LayoutStore(
      fakeClient({
        read: () =>
          Promise.resolve(
            snapshot({
              workspaces: [
                { id: DEFAULT_WS, name: 'default', position: 0, colour: null },
                { id: 'ws-1', name: 'refactor-auth', position: 1, colour: null },
              ],
              tabs: [
                tab('t1', { workspaceId: 'ws-1' }),
                tab('t2', { workspaceId: 'ws-1' }),
                tab('t3'),
              ],
              panes: [
                pane('p1', 't1'),
                pane('p2', 't2', { kind: 'ssh', endpoint: 'deploy@srv-01:22' }),
                pane('p3', 't3'),
              ],
            }),
          ),
      }),
    )
    await store.load()

    expect(store.panesOfWorkspace('ws-1').map((p) => p.id)).toEqual(['p1', 'p2'])
    expect(store.tabsOfWorkspace('ws-1').map((t) => t.id)).toEqual(['t1', 't2'])
    expect(store.panesOfWorkspace('nothing-here')).toEqual([])
  })

  it('notifies its listeners once per accepted change', async () => {
    const client = fakeClient()
    const store = new LayoutStore(client)
    const changes = vi.fn()
    store.onChange(changes)

    await store.load()
    expect(changes).toHaveBeenCalledTimes(1)
    const opened = store.openTab({ kind: 'local', endpoint: null, cwd: '' })
    await opened.created
    expect(changes).toHaveBeenCalledTimes(2)
    await store.pin(opened.tabId, true)
    expect(changes).toHaveBeenCalledTimes(3)
  })
})

describe('tabLabel', () => {
  it('names an unnamed tab from its panes, and a named one from the name', () => {
    // §4.5, and the two halves of the bead's second criterion: a tab holding
    // two panes is labelled from BOTH their titles; a tab the user names
    // shows that name instead.
    expect(tabLabel(null, ['nocx', 'srv-01'])).toBe('nocx · srv-01')
    expect(tabLabel('release', ['nocx', 'srv-01'])).toBe('release')
  })

  it('says nothing rather than something wrong while a pane has no title yet', () => {
    expect(tabLabel(null, [])).toBe('')
    expect(tabLabel(null, ['', '  '])).toBe('')
    expect(tabLabel('  ', ['nocx'])).toBe('nocx')
    // A pane with no title yet does not leave a dangling separator.
    expect(tabLabel(null, ['nocx', ''])).toBe('nocx')
  })
})
