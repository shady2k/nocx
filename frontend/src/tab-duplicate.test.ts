// @vitest-environment jsdom
import { describe, expect, it, vi, beforeEach } from 'vitest'
import {
  anchoredPane,
  makeBanner,
  makeClipboard,
  makeClient,
  makeLayoutStore,
  mountPaneManager,
  resetSessionCounter,
} from './test-support/panes-fixtures'
import { ClipboardGate } from './clipboard'
import { SURFACE_SETTINGS, SINGLETON_SETTINGS } from './settings-content'
import { frameOf } from './painter/fixtures'
import type { LayoutReadResult } from './generated/layout.read'

// THE TAB MENU'S DUPLICATE (nocx-ouru5.1.4), as the renderer asks for it.
//
// What a copy IS — the seat, the directory, the connection — belongs to the
// backend and to the shell that answers where it stands, and the e2e is where
// those are watched (e2e/tab-duplicate.spec.ts). What is asserted here is the
// half only the renderer can get wrong: that the row lives in the ONE list of
// a tab's menu, that it asks for a seat beside the tab the person pointed at,
// and that it copies the chain's answer — the pane's own reported directory,
// its workspace, its kind — rather than anything the chrome guessed.
//
// The second case is the negative one: a surface the window draws without
// storing it (Settings) has nothing to copy, so its menu must not offer the
// action at all.

const TAB = '.nocx-tab'
const MENU_ITEM = '.ui-context-menu__item'

/** Open one row's context menu and answer the labels it offers. */
function menuLabels(row: Element): string[] {
  row.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }))
  return [...document.querySelectorAll<HTMLElement>(MENU_ITEM)].map((el) => el.textContent ?? '')
}

function pick(label: string): void {
  const row = [...document.querySelectorAll<HTMLElement>(MENU_ITEM)].find(
    (el) => el.textContent === label,
  )
  if (!row) throw new Error(`no menu row ${label}`)
  row.click()
}

function deferred<T>(): {
  promise: Promise<T>
  resolve: (value: T) => void
  reject: (reason: Error) => void
} {
  let resolve!: (value: T) => void
  let reject!: (reason: Error) => void
  const promise = new Promise<T>((release, refuse) => {
    resolve = release
    reject = refuse
  })
  return { promise, resolve, reject }
}

describe("the tab's menu offers Duplicate (nocx-ouru5.1.4)", () => {
  beforeEach(() => {
    resetSessionCounter()
    vi.clearAllMocks()
    document.body.innerHTML = ''
  })

  it('seats the copy beside its source, in the source pane’s own directory and workspace', async () => {
    const layout = makeLayoutStore()
    const ask = vi.spyOn(layout.backend, 'createTab')
    const { manager, bar, backend } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      layout,
    )
    await vi.waitFor(() => expect(bar.querySelectorAll(TAB)).toHaveLength(1))

    const first = backend.rows()
    const tab = first.tabs[0]
    const pane = first.panes[0]
    // The directory the pane's own shell reported (OSC 7, AD-5). It is the
    // chain's answer, so it is what a copy starts in.
    await layout.store.setPaneCwd(pane.id, '/tmp/duplicated')

    const row = bar.querySelectorAll(TAB)[0]
    expect(menuLabels(row)).toContain('Duplicate')
    pick('Duplicate')

    await vi.waitFor(() => expect(ask).toHaveBeenCalledTimes(2))
    const asked = ask.mock.calls[1][0]
    expect(asked.afterTabId, 'seated immediately after the row that was asked about').toBe(tab.id)
    expect(asked.workspaceId, "in the source's workspace").toBe(tab.workspaceId)
    expect(asked.firstPane).toMatchObject({
      cwd: '/tmp/duplicated',
      kind: 'local',
      endpoint: null,
    })
    // And the strip draws it: a create the store folded in.
    await vi.waitFor(() => expect(bar.querySelectorAll(TAB)).toHaveLength(2))
    expect(manager.paneCount).toBe(2)
  })

  it('first draws the copy in the backend order, even when the layout read is superseded', async () => {
    const layout = makeLayoutStore()
    const create = layout.backend.createTab.bind(layout.backend)
    const read = layout.backend.read.bind(layout.backend)
    const { manager, bar, client, panes } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      layout,
    )
    manager.newPane()
    const stripIds = () =>
      [...bar.querySelectorAll(TAB)].map((row) => row.getAttribute('data-pane-id'))
    await vi.waitFor(() => expect(stripIds()).toHaveLength(2))
    const [source, neighbour] = stripIds()
    const selected = bar.querySelector<HTMLElement>('[role="tab"][tabindex="0"]')
    expect(selected).not.toBeNull()
    const activePanel = () => panes.querySelector('[role="tabpanel"].active')
    // Seed the strip positions the backend would have returned for two tabs.
    // The duplicate's create answer carries just its own row, now at the
    // position the neighbour held in the old snapshot.
    layout.backend.read = async () => {
      const snapshot = await read()
      return { ...snapshot, tabs: snapshot.tabs.map((tab, position) => ({ ...tab, position })) }
    }
    await layout.store.load()
    layout.backend.createTab = async (params) => {
      const made = await create(params)
      return { ...made, tab: { ...made.tab, position: 1 } }
    }
    const setPanel = layout.backend.setTabPanel.bind(layout.backend)
    layout.backend.setTabPanel = async (...args) => {
      const { tab } = await setPanel(...args)
      return { tab: { ...tab, position: 1 } }
    }
    const firstRead = deferred<LayoutReadResult>()
    const latestRead = deferred<LayoutReadResult>()
    const refreshed = vi
      .spyOn(layout.backend, 'read')
      .mockReturnValue(latestRead.promise)
      .mockReturnValueOnce(firstRead.promise)

    menuLabels(bar.querySelectorAll(TAB)[0])
    pick('Duplicate')
    await vi.waitFor(() => expect(refreshed).toHaveBeenCalledTimes(1))
    const latest = layout.store.load()
    const snapshot = await read()
    firstRead.resolve(snapshot)
    await vi.waitFor(() => expect(client._sessions).toHaveLength(3))
    expect(stripIds()).toEqual([source, neighbour])
    expect(bar.querySelector('[role="tab"][tabindex="0"]')).toBe(selected)
    expect(activePanel()?.getAttribute('aria-labelledby')).toBe(selected?.id)

    const [first, second, copy] = snapshot.tabs
    latestRead.resolve({
      ...snapshot,
      tabs: [
        { ...first, position: 0 },
        { ...copy, position: 1 },
        { ...second, position: 2 },
      ],
    })
    await latest
    await vi.waitFor(() => {
      const ids = stripIds()
      expect(ids).toHaveLength(3)
      expect([ids[0], ids[2]]).toEqual([source, neighbour])
      const copyButton = bar.querySelectorAll(TAB)[1]
      expect(copyButton.getAttribute('tabindex')).toBe('0')
      expect(activePanel()?.getAttribute('aria-labelledby')).toBe(copyButton.id)
    })
  })

  it('makes the copy reachable when the layout read is cancelled', async () => {
    const { bar, backend, panes, client } = await mountPaneManager()
    const original = bar.querySelectorAll(TAB)[0]
    const pending = deferred<LayoutReadResult>()
    const reading = vi.spyOn(backend, 'read').mockReturnValueOnce(pending.promise)

    menuLabels(original)
    pick('Duplicate')
    await vi.waitFor(() => expect(reading).toHaveBeenCalled())
    await vi.waitFor(() => expect(client._sessions).toHaveLength(2))
    expect(bar.querySelector('[role="tab"][tabindex="0"]')).toBe(original)

    pending.reject(new DOMException('Read cancelled', 'AbortError'))
    await vi.waitFor(() => {
      const tabs = bar.querySelectorAll(TAB)
      expect(tabs).toHaveLength(2)
      const selected = bar.querySelector('[role="tab"][tabindex="0"]')
      expect(selected).toBe(tabs[1])
      expect(panes.querySelector('[role="tabpanel"].active')?.getAttribute('aria-labelledby')).toBe(
        selected?.id,
      )
    })
  })

  it('uses the clicked pane’s verified directory while its layout write is pending', async () => {
    const layout = makeLayoutStore()
    const create = vi.spyOn(layout.backend, 'createTab')
    const { manager, bar, client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      layout,
    )
    const [source] = layout.backend.rows().panes
    await layout.store.setPaneCwd(source.id, '/tmp/home')
    manager.newPane()
    await vi.waitFor(() => expect(client._sessions).toHaveLength(2))
    const write = layout.backend.setPaneCwd.bind(layout.backend)
    const pending = deferred<void>()
    const persist = vi.spyOn(layout.backend, 'setPaneCwd').mockImplementation(async (id, cwd) => {
      await pending.promise
      return write(id, cwd)
    })
    try {
      const rows = Array.from({ length: 24 }, () => [])
      client._sessions[0].fireScreenFrame(
        frameOf(
          1,
          rows,
          undefined,
          { cols: 80, rows: 24 },
          {
            bufferKind: 'normal',
            bufferInstance: '1',
            baseRow: 0,
            bracketedPaste: false,
            mouseTracking: false,
            pointerShape: null,
            title: null,
            cwd: { host: '', path: '/tmp/duplicate-me' },
          },
        ),
      )
      const row = bar.querySelectorAll(TAB)[0]
      await vi.waitFor(() =>
        expect(row.querySelector('.nocx-tab-title')?.textContent).toBe('tmp/duplicate-me'),
      )
      expect(persist).toHaveBeenCalledWith(source.id, '/tmp/duplicate-me')
      expect(layout.store.panes().find((pane) => pane.id === source.id)?.cwd).toBe('/tmp/home')
      expect(row.getAttribute('aria-selected')).toBe('false')

      menuLabels(row)
      pick('Duplicate')
      await vi.waitFor(() => expect(create).toHaveBeenCalledTimes(3))
      expect(create.mock.calls[2][0]).toMatchObject({
        afterTabId: source.tabId,
        firstPane: { cwd: '/tmp/duplicate-me' },
      })
    } finally {
      pending.resolve()
    }
  })

  // A DIRECT-HOST COPY IS THE SAME DESTINATION (nocx-u0yy1). The copy's
  // endpoint is rebuilt from the pane's own record, so an explicit 22 stays an
  // explicit 22 — the destination the pane applies at, not the default a
  // restore would otherwise invent for it.
  it('copies a direct-host connection as the destination it is, port and all', async () => {
    const layout = makeLayoutStore()
    const ask = vi.spyOn(layout.backend, 'createTab')
    const { manager, bar, client } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      layout,
    )
    await vi.waitFor(() => expect(bar.querySelectorAll(TAB)).toHaveLength(1))

    manager.newSSHPane('', 'workbox', 'deploy', 22)
    await vi.waitFor(() => expect(bar.querySelectorAll(TAB)).toHaveLength(2))
    await vi.waitFor(() => expect(client.openSSHSessionByHost).toHaveBeenCalledTimes(1))

    const sshRow = [...bar.querySelectorAll(TAB)][1]
    expect(menuLabels(sshRow)).toContain('Duplicate')
    pick('Duplicate')
    await vi.waitFor(() => expect(ask).toHaveBeenCalledTimes(3))
    const asked = ask.mock.calls[2][0]
    expect(asked.firstPane).toMatchObject({
      kind: 'ssh',
      endpoint: 'ssh://deploy@workbox:22',
      cwd: '',
    })

    await vi.waitFor(() => expect(client.openSSHSessionByHost).toHaveBeenCalledTimes(2))
    const [params, host, user] = client.openSSHSessionByHost.mock.calls[1] as unknown[]
    expect(host).toBe('workbox')
    expect(user).toBe('deploy')
    expect(params).toMatchObject({ kind: 'ssh', port: 22 })
  })

  it('copies the saved connection and the route the source pane was opened at (nocx-oalo1.9.2)', async () => {
    // A DUPLICATE IS THE SAME CONNECTION, and the copy is a pane row like any
    // other: it must carry the saved connection's id and the route, or the
    // copy comes back after a restart by string-matching an endpoint — which
    // is the defect the columns exist to end (nocx-yrgxc).
    const layout = makeLayoutStore()
    const ask = vi.spyOn(layout.backend, 'createTab')
    const { manager, bar, backend } = await mountPaneManager(
      undefined,
      undefined,
      undefined,
      undefined,
      layout,
    )
    await vi.waitFor(() => expect(bar.querySelectorAll(TAB)).toHaveLength(1))

    // A saved connection on a port that is NOT ssh's default, so a copy that
    // re-derived the route from the endpoint would be visibly wrong.
    manager.newSSHPane('profile-srv-01', 'srv-01', 'deploy', 2222, 'srv-01')
    await vi.waitFor(() => expect(bar.querySelectorAll(TAB)).toHaveLength(2))
    await vi.waitFor(() => expect(ask).toHaveBeenCalledTimes(2))
    expect(ask.mock.calls[1][0].firstPane).toMatchObject({
      kind: 'ssh',
      endpoint: 'deploy@srv-01:2222',
      profileId: 'profile-srv-01',
      sshHost: 'srv-01',
      sshPort: 2222,
      sshUser: 'deploy',
    })

    const row = bar.querySelectorAll(TAB)[1]
    expect(menuLabels(row)).toContain('Duplicate')
    pick('Duplicate')

    await vi.waitFor(() => expect(ask).toHaveBeenCalledTimes(3))
    const copied = ask.mock.calls[2][0]
    expect(copied.afterTabId).toBe(backend.rows().tabs[1].id)
    expect(copied.firstPane).toMatchObject({
      kind: 'ssh',
      endpoint: 'deploy@srv-01:2222',
      profileId: 'profile-srv-01',
      sshHost: 'srv-01',
      sshPort: 2222,
      sshUser: 'deploy',
    })
    // NO cwd: a far login shell starts where that host says. A copy that
    // carried the source's directory would be asking a remote shell to start
    // somewhere this machine decided.
    expect(copied.firstPane.cwd).toBe('')
  })

  it('offers no Duplicate on a surface the chain does not hold', async () => {
    const { manager, bar } = await mountPaneManager()
    await vi.waitFor(() => expect(bar.querySelectorAll(TAB)).toHaveLength(1))

    // The surface is a pane with no chain row, which is what a view surface is
    // (Settings, a file viewer). Its own client never answers, so the pane
    // stays before its session and the descriptor's title is what the row
    // shows — which is how the row is found below.
    const client = makeClient()
    client.openSession = vi.fn(() => new Promise(() => {}))

    const { TerminalContent } = await import('./terminal-content')
    const content = new TerminalContent(
      client as unknown as import('./ipc').WSClient,
      anchoredPane(),
      makeClipboard(),
      new ClipboardGate(),
      makeBanner(),
      null,
      () => {},
    )
    manager.openPane(content, {
      surfaceType: SURFACE_SETTINGS,
      singletonKey: SINGLETON_SETTINGS,
      restoreDescriptor: { type: 'local' },
      supportsAttention: false,
      defaultTitle: 'Settings',
    })
    await vi.waitFor(() => expect(bar.querySelectorAll(TAB)).toHaveLength(2))

    const rows = [...bar.querySelectorAll(TAB)]
    const view = rows.find((el) => el.querySelector('.nocx-tab-title')?.textContent === 'Settings')
    expect(view, 'the view pane is on the strip').toBeTruthy()
    expect(menuLabels(view!)).not.toContain('Duplicate')

    // …while the terminal row beside it still has it, so the assertion above
    // is about the row and not about a menu that failed to open.
    const terminal = rows.find((el) => el !== view)
    expect(menuLabels(terminal!)).toContain('Duplicate')
  })
})
