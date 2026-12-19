// @vitest-environment jsdom
import { describe, expect, it, vi, afterEach, beforeEach, type Mock } from 'vitest'
import { cleanup } from '@solidjs/testing-library'
import { createSignal } from 'solid-js'
import {
  ActionsQuickConnectProvider,
  createRemoteReconnectCommand,
  SSHQuickConnectProvider,
  SSHAliasQuickConnectProvider,
  AdHocQuickConnectProvider,
  SecretsQuickConnectProvider,
  QuickConnectController,
  type QuickConnectItem,
  type DrillSelection,
  type QuickConnectProvider,
  type SecretsProviderDeps,
} from './quick-connect'
import type { Pane } from './panes'

afterEach(() => {
  cleanup()
})

/* ── Actions provider ───────────────────────────────────────────────── */

describe('ActionsQuickConnectProvider', () => {
  it('offers the local shell and new connection, in that order', async () => {
    const provider = new ActionsQuickConnectProvider(vi.fn(), vi.fn())
    const items = await Promise.resolve(provider.getItems())

    // The order is the contract, not an accident: these are the palette's
    // first group and the separator below them is drawn from the group
    // boundary.
    expect(items.map((i) => i.id)).toEqual(['__local__', '__new_connection__'])
    expect(items[0].label).toBe('Local shell')
    expect(items[0].detail).toContain('local terminal')
    expect(items[1].label).toBe('New connection')
  })

  it('every item is typed Command — the palette badge vocabulary (nocx-4t37)', async () => {
    const provider = new ActionsQuickConnectProvider(vi.fn(), vi.fn())
    const items = await Promise.resolve(provider.getItems())

    expect(items.every((i) => i.kind === 'command')).toBe(true)
  })

  it('adds a target-needing command ("Forward a port") when one is provided', async () => {
    const run = vi.fn()
    const drillCommand = {
      id: '__forward_port__',
      label: 'Forward a port',
      detail: 'Expose a port on this machine',
      steps: [
        { name: 'server', fetch: () => Promise.resolve([]) },
        { name: 'port', fetch: () => Promise.resolve([]) },
      ],
      run,
    }
    const provider = new ActionsQuickConnectProvider(vi.fn(), vi.fn(), drillCommand)

    const items = await Promise.resolve(provider.getItems())
    // Last, not first: the first row is what Enter activates on open, and
    // that stays the muscle-memory "Local shell".
    expect(items.map((i) => i.id)).toEqual(['__local__', '__new_connection__', '__forward_port__'])
    expect(items[2].label).toBe('Forward a port')
    expect(items[2].kind).toBe('command')
    expect(items[2].drill).toBe(drillCommand)
    // Activating the drill item never runs it directly — the surface walks
    // the steps instead.
    items[2].run()
    expect(run).not.toHaveBeenCalled()
  })

  it('does not offer Ports in the palette — it is a sidebar view now (nocx-wzc4.7)', async () => {
    const provider = new ActionsQuickConnectProvider(vi.fn(), vi.fn())
    const items = await Promise.resolve(provider.getItems())

    // Ports is a surface you keep open beside the terminal, not a one-shot
    // verb; the palette is for verbs.
    expect(items.some((i) => i.label === 'Ports')).toBe(false)
  })

  it('calls newPane when the local-shell item runs', () => {
    const newPane = vi.fn()
    const newConnection = vi.fn()
    const provider = new ActionsQuickConnectProvider(newPane, newConnection)

    provider.getItems()[0].run()

    expect(newPane).toHaveBeenCalledOnce()
    expect(newConnection).not.toHaveBeenCalled()
  })

  it('opens the connection editor when the new-connection item runs', () => {
    const newPane = vi.fn()
    const newConnection = vi.fn()
    const provider = new ActionsQuickConnectProvider(newPane, newConnection)

    provider.getItems()[1].run()

    // Not a tab: this entry used to be an unconfigured profile, and running it
    // opened a terminal on an empty host that failed to start.
    expect(newConnection).toHaveBeenCalledOnce()
    expect(newPane).not.toHaveBeenCalled()
  })
})

/* ── SSH provider ───────────────────────────────────────────────────── */

// The compiler is the guard on the opener's arity, and this is the check that
// the guard is still ON. The defect it stands for (nocx-xhm9e) lived in the
// COMPOSITION ROOT — a lambda spelling three of the four destination
// arguments — where no test that supplies its own opener can reach it, and
// which TypeScript otherwise accepts by design. So there is nothing to run:
// the assertion is that these lines do not compile. If a future TypeScript
// infers `F` from the constraint rather than from the argument, `CallableWith`
// becomes vacuous, these directives go unused and `tsc` fails — which is the
// one failure mode a purely type-level guard has.
declare const openerProbe: {
  newSSHPane(profileId: string, host: string, user?: string, port?: number): Pane
}
// @ts-expect-error an opener that cannot take the port is not an SSH opener
void new SSHQuickConnectProvider({} as never, (id, host, user) =>
  openerProbe.newSSHPane(id, host, user),
)
// @ts-expect-error an alias opener that cannot take the snapshot is not one
void new SSHAliasQuickConnectProvider({} as never, (host) => openerProbe.newSSHPane('', host))
// @ts-expect-error an opener that cannot take the port is not a host opener
void new AdHocQuickConnectProvider((host, user) => openerProbe.newSSHPane('', host, user))
// …while the whole destination is accepted, which is what makes the three
// above evidence of the guard rather than of a broken signature.
void new AdHocQuickConnectProvider((host, user, port) =>
  openerProbe.newSSHPane('', host, user, port),
)
void new SSHAliasQuickConnectProvider({} as never, (alias, snapshot) =>
  openerProbe.newSSHPane('', alias, snapshot?.user, snapshot?.port),
)

describe('SSHQuickConnectProvider', () => {
  it('returns items from listProfiles', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([
        {
          id: 'ssh:custom:server1:uuid',
          type: 'ssh' as const,
          name: 'Production DB',
          options: { host: 'db.example.com', port: 22, user: 'admin' },
        },
        {
          id: 'ssh:custom:server2:uuid',
          type: 'ssh' as const,
          name: 'Dev box',
          options: { host: 'dev.local', port: 22 },
        },
      ]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
    }
    const newSSHPane = vi.fn()
    const provider = new SSHQuickConnectProvider(profileClient as never, newSSHPane)

    const items = await Promise.resolve(provider.getItems())

    expect(items).toHaveLength(2)
    expect(items[0].label).toBe('admin@db.example.com')
    expect(items[0].detail).toBe('Production DB')
    expect(items[1].label).toBe('dev.local')
    expect(items[1].detail).toBe('Dev box')
  })

  // The PORT is part of "correct args" (nocx-xhm9e). The pane stores the
  // endpoint it applies at, so a run that dropped the port stored `:22` for
  // every profile and the restore could never match the pane back to the
  // profile it was opened from. 47311 is neither 22 nor any default in the
  // chain, so a defaulted port cannot look like a pass.
  it('calls newSSHPane with the whole destination, port included, on run()', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([
        {
          id: 'ssh:custom:x:uuid',
          type: 'ssh' as const,
          name: 'X',
          options: { host: 'x.example.com', port: 47311, user: 'me' },
        },
      ]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
    }
    const newSSHPane = vi.fn()
    const provider = new SSHQuickConnectProvider(profileClient as never, newSSHPane)

    const items = await Promise.resolve(provider.getItems())
    items[0].run()

    // …and the connection's own NAME, which is what the tab and the
    // composer call it by (nocx-ouru5.1.2). Losing it here is exactly how the
    // owner's tabs came to be named by their IP.
    expect(newSSHPane).toHaveBeenCalledWith('ssh:custom:x:uuid', 'x.example.com', 'me', 47311, 'X')
  })

  // A profile that names no port contributes none: the default belongs to
  // whoever writes the endpoint, not to the row, and passing 0 through would
  // store `:0`.
  it('passes no port for a profile that names none', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([
        {
          id: 'ssh:custom:y:uuid',
          type: 'ssh' as const,
          name: 'Y',
          options: { host: 'y.example.com', user: 'me' },
        },
      ]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
    }
    const newSSHPane = vi.fn()
    const provider = new SSHQuickConnectProvider(profileClient as never, newSSHPane)

    const items = await Promise.resolve(provider.getItems())
    items[0].run()

    expect(newSSHPane).toHaveBeenCalledWith(
      'ssh:custom:y:uuid',
      'y.example.com',
      'me',
      undefined,
      'Y',
    )
  })

  it('handles empty profile list', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
    }
    const newSSHPane = vi.fn()
    const provider = new SSHQuickConnectProvider(profileClient as never, newSSHPane)

    const items = await Promise.resolve(provider.getItems())
    expect(items).toHaveLength(0)
  })

  it('filters profiles with empty or whitespace-only host', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([
        {
          id: 'ssh:c:good:uuid',
          type: 'ssh' as const,
          name: 'Good',
          options: { host: 'server.example.com', port: 22 },
        },
        {
          id: 'ssh:c:empty:uuid',
          type: 'ssh' as const,
          name: 'Empty host',
          options: { host: '', port: 22 },
        },
        {
          id: 'ssh:c:spaces:uuid',
          type: 'ssh' as const,
          name: 'Whitespace host',
          options: { host: '  ', port: 22 },
        },
      ]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
    }
    const newSSHPane = vi.fn()
    const provider = new SSHQuickConnectProvider(profileClient as never, newSSHPane)

    const items = await Promise.resolve(provider.getItems())

    expect(items).toHaveLength(1)
    expect(items[0].id).toBe('ssh:c:good:uuid')
    expect(newSSHPane).not.toHaveBeenCalled()
  })
})

/* ── Controller rendering and interaction ───────────────────────────── */

describe('QuickConnectController', () => {
  let container: HTMLDivElement

  beforeEach(() => {
    container = document.createElement('div')
    document.body.append(container)
  })

  afterEach(() => {
    container.remove()
  })

  /** Wait for microtasks (createEffect's async body) to settle. */
  async function waitForItems(): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, 0))
  }

  function makeController(): QuickConnectController {
    const c = new QuickConnectController()
    afterEach(() => c.destroy())
    return c
  }

  it('mounts without error', () => {
    const ctrl = makeController()
    const providers: QuickConnectProvider[] = [new ActionsQuickConnectProvider(vi.fn(), vi.fn())]
    ctrl.mount(container, providers)
    const dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog).toBeTruthy()
    expect(dialog?.open).toBe(false)
  })

  it('show() opens the dialog', () => {
    const ctrl = makeController()
    const providers: QuickConnectProvider[] = [new ActionsQuickConnectProvider(vi.fn(), vi.fn())]
    ctrl.mount(container, providers)
    ctrl.show()

    const dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog).toBeTruthy()
  })

  it('show() is no-op before mount', () => {
    const ctrl = makeController()
    expect(() => ctrl.show()).not.toThrow()
  })

  it('destroy() cleans up the DOM', () => {
    const ctrl = makeController()
    ctrl.mount(container, [new ActionsQuickConnectProvider(vi.fn(), vi.fn())])
    ctrl.show()
    ctrl.destroy()

    expect(container.children.length).toBe(0)
  })

  it('Escape closes the dialog via native cancel event', () => {
    const ctrl = makeController()
    ctrl.mount(container, [new ActionsQuickConnectProvider(vi.fn(), vi.fn())])
    ctrl.show()

    const dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog).toBeTruthy()
    expect(dialog?.open).toBe(true)

    dialog!.dispatchEvent(new Event('cancel', { bubbles: true }))
    expect(dialog?.open).toBe(false)
  })

  it('ArrowDown/ArrowUp navigates the list and Enter activates', async () => {
    const ctrl = makeController()
    const providers: QuickConnectProvider[] = [
      new (class implements QuickConnectProvider {
        readonly id = 'test'
        readonly label = 'Test'
        readonly kinds = ['host', 'command', 'secret'] as const
        getItems(): QuickConnectItem[] {
          return [
            { id: 'a', kind: 'host', label: 'First', run: vi.fn() },
            { id: 'b', kind: 'host', label: 'Second', run: vi.fn() },
          ]
        }
      })(),
    ]
    ctrl.mount(container, providers)
    ctrl.show()
    await waitForItems()

    const itemsEl = container.querySelectorAll('.quick-connect__item')
    expect(itemsEl.length).toBe(2)
    expect(itemsEl[0].classList.contains('quick-connect__item--selected')).toBe(true)

    const input = container.querySelector<HTMLElement>('.quick-connect__search input')
    expect(input).toBeTruthy()

    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    expect(itemsEl[1].classList.contains('quick-connect__item--selected')).toBe(true)
    expect(itemsEl[0].classList.contains('quick-connect__item--selected')).toBe(false)

    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp', bubbles: true }))
    expect(itemsEl[0].classList.contains('quick-connect__item--selected')).toBe(true)
  })

  it('Enter on a selected item closes the dialog', async () => {
    const ctrl = makeController()
    const newPane = vi.fn()
    ctrl.mount(container, [new ActionsQuickConnectProvider(newPane, vi.fn())])
    // The only provider here is a command provider, and commands live in the
    // palette — open it (nocx-4t37).
    ctrl.showPalette()
    await waitForItems()

    const dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog?.open).toBe(true)

    const input = container.querySelector<HTMLElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))

    expect(newPane).toHaveBeenCalledOnce()
    expect(dialog?.open).toBe(false)
  })

  it('typing in the search input filters the list', async () => {
    const ctrl = makeController()
    const providers: QuickConnectProvider[] = [
      new (class implements QuickConnectProvider {
        readonly id = 'test'
        readonly label = 'Test'
        readonly kinds = ['host', 'command', 'secret'] as const
        getItems(): QuickConnectItem[] {
          return [
            { id: 'a', kind: 'host', label: 'admin@server1', detail: 'Production', run: vi.fn() },
            { id: 'b', kind: 'host', label: 'root@server2', detail: 'Staging', run: vi.fn() },
            { id: 'c', kind: 'host', label: 'Local shell', run: vi.fn() },
          ]
        }
      })(),
    ]
    ctrl.mount(container, providers)
    ctrl.show()
    await waitForItems()

    expect(container.querySelectorAll('.quick-connect__item').length).toBe(3)

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    input!.value = 'production'
    input!.dispatchEvent(new Event('input', { bubbles: true }))

    expect(container.querySelectorAll('.quick-connect__item').length).toBe(1)
    expect(container.querySelector('.quick-connect__item')?.textContent).toContain('admin@server1')
  })

  it('search input is focused after opening via rAF', async () => {
    const ctrl = makeController()
    ctrl.mount(container, [new ActionsQuickConnectProvider(vi.fn(), vi.fn())])
    ctrl.show()
    await waitForItems()

    // Flush requestAnimationFrame queue (the component focuses inside rAF).
    await new Promise((resolve) => requestAnimationFrame(resolve))

    const input = container.querySelector('.quick-connect__search input')
    expect(input).toBeTruthy()

    // In jsdom, rAF fires synchronously via the polyfill. The component's
    // panelRef.querySelector focus should have run.
    expect(document.activeElement).toBe(input)
  })

  it('focus restoration verified in e2e (jsdom cannot model dialog focus return)', () => {
    const ctrl = makeController()
    const button = document.createElement('button')
    button.textContent = 'Trigger'
    container.append(button)
    button.focus()
    expect(document.activeElement).toBe(button)

    ctrl.mount(container, [new ActionsQuickConnectProvider(vi.fn(), vi.fn())])
    ctrl.show()

    const dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog).toBeTruthy()

    dialog!.dispatchEvent(new Event('cancel', { bubbles: true }))
    expect(dialog?.open).toBe(false)

    // jsdom's patched showModal/close do not model the browser's native
    // dialog focus-return mechanism. The Dialog component's restoreFocus
    // uses rAF and relies on the browser's native prevFocus tracking,
    // which jsdom cannot replicate.
    //
    // Focus-return is verified in e2e/quick-connect.spec.ts (the Escape
    // test asserts .tab-caret is focused after close).
  })

  it('stale async provider result is discarded on reopen', async () => {
    // Each call to getItems returns a new deferred promise, so we can
    // control the resolution order independently per open.
    type ResolveFn = (items: QuickConnectItem[]) => void
    const resolvers: ResolveFn[] = []
    const slowProvider: QuickConnectProvider = {
      id: 'slow',
      label: 'Slow',
      kinds: ['host', 'command', 'secret'] as const,
      getItems: () =>
        new Promise<QuickConnectItem[]>((resolve) => {
          resolvers.push(resolve)
        }),
    }

    const ctrl = makeController()
    ctrl.mount(container, [slowProvider])

    // First open — provider doesn't resolve yet.
    ctrl.show()
    await waitForItems()
    expect(resolvers.length).toBe(1)

    // Close before the first provider resolves.
    const d1 = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')!
    d1.dispatchEvent(new Event('cancel', { bubbles: true }))
    await waitForItems()
    await new Promise((resolve) => setTimeout(resolve, 0))

    // Reopen — second call to getItems creates a new resolver.
    ctrl.show()
    await waitForItems()
    expect(resolvers.length).toBe(2)

    // Resolve the SECOND (current) load first.
    resolvers[1]([{ id: 'fresh', kind: 'host', label: 'Fresh Item', run: vi.fn() }])
    await waitForItems()

    // The list shows the fresh item.
    const items1 = container.querySelectorAll('.quick-connect__item')
    expect(items1.length).toBe(1)
    expect(items1[0].textContent).toContain('Fresh Item')

    // Now resolve the FIRST (stale) load.
    resolvers[0]([{ id: 'stale', kind: 'host', label: 'Stale Item', run: vi.fn() }])
    await waitForItems()

    // List must NOT have changed — stale result discarded by generation guard.
    const items2 = container.querySelectorAll('.quick-connect__item')
    expect(items2.length).toBe(1)
    expect(items2[0].textContent).toContain('Fresh Item')
    expect(items2[0].textContent).not.toContain('Stale')
  })
})

/* ── Filtering logic ────────────────────────────────────────────────── */

describe('filtering behavior', () => {
  it('filter text narrows list items (case-insensitive)', () => {
    const items: QuickConnectItem[] = [
      { id: 'a', kind: 'host', label: 'admin@server1', detail: 'Production', run: vi.fn() },
      { id: 'b', kind: 'host', label: 'root@server2', detail: 'Staging', run: vi.fn() },
      { id: 'c', kind: 'host', label: 'Local shell', run: vi.fn() },
    ]

    const q = 'prod'
    const filtered = items.filter(
      (it) =>
        it.label.toLowerCase().includes(q) ||
        (it.detail !== undefined && it.detail.toLowerCase().includes(q)),
    )

    expect(filtered).toHaveLength(1)
    expect(filtered[0].id).toBe('a')
  })

  it('empty query returns all items', () => {
    const items: QuickConnectItem[] = [
      { id: 'a', kind: 'host', label: 'admin@server1', run: vi.fn() },
      { id: 'b', kind: 'host', label: 'root@server2', run: vi.fn() },
    ]

    const filtered = items.filter((it) => it.label.toLowerCase().includes(''))
    expect(filtered).toHaveLength(2)
  })

  it('matches on detail field', () => {
    const items: QuickConnectItem[] = [
      { id: 'a', kind: 'host', label: '192.168.1.1', detail: 'Production DB', run: vi.fn() },
    ]

    const filtered = items.filter(
      (it) =>
        it.label.toLowerCase().includes('production') ||
        (it.detail !== undefined && it.detail.toLowerCase().includes('production')),
    )

    expect(filtered).toHaveLength(1)
  })

  it('no match returns empty list', () => {
    const items: QuickConnectItem[] = [
      { id: 'a', kind: 'host', label: 'admin@server1', run: vi.fn() },
    ]

    const q = 'zzzzz'
    const filtered = items.filter(
      (it) =>
        it.label.toLowerCase().includes(q) ||
        (it.detail !== undefined && it.detail.toLowerCase().includes(q)),
    )

    expect(filtered).toHaveLength(0)
  })
})

/* ── SSH Alias provider ─────────────────────────────────────────────── */

describe('SSHAliasQuickConnectProvider', () => {
  it('returns items from listSSHAliases', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [
          { alias: 'prod-db', hostName: '10.0.0.1', user: 'deploy', port: 2222 },
          { alias: 'dev-box', hostName: 'dev.local' },
        ],
        unavailable: null,
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()

    expect(items).toHaveLength(2)
    // The picker shows the port the config names — the address alone left two
    // aliases on one host indistinguishable (ALX-3577 §2). What `ssh` takes is
    // still `deploy@prod-db`, which is what the assembly keeps for completion.
    expect(items[0].label).toBe('deploy@prod-db:2222')
    expect(items[0].detail).toBe('10.0.0.1')
    expect(items[0].system).toBe(true)
    expect(items[1].label).toBe('dev-box')
    expect(items[1].detail).toBe('dev.local')
  })

  it('suppresses aliases covered by saved profiles (same host)', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([
        {
          id: 'ssh:custom:prod:uuid',
          type: 'ssh' as const,
          name: 'Production DB',
          options: { host: 'prod-db', port: 22, user: 'deploy' },
        },
      ]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [
          { alias: 'prod-db', hostName: '10.0.0.1' },
          { alias: 'dev-box', hostName: 'dev.local' },
        ],
        unavailable: null,
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()

    // prod-db is suppressed because a saved profile targets it
    expect(items).toHaveLength(1)
    expect(items[0].label).toBe('dev-box')
  })

  it('suppresses aliases covered by differently-named profiles', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([
        {
          id: 'ssh:custom:my-db:uuid',
          type: 'ssh' as const,
          name: 'My Database',
          options: { host: 'prod-db', port: 22, user: 'admin' },
        },
      ]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [{ alias: 'prod-db', hostName: '10.0.0.1' }],
        unavailable: null,
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()

    // Profile named "My Database" targeting "prod-db" suppresses the alias
    expect(items).toHaveLength(0)
  })

  it('opens the alias alone, with the listed user and port only as a snapshot', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [{ alias: 'myserver', hostName: '10.0.0.1', user: 'admin', port: 2222 }],
        unavailable: null,
      }),
    }
    const newPaneByAlias = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByAlias)

    const items = await provider.getItems()
    items[0].run()

    // A SNAPSHOT, NOT AN OVERRIDE (nocx-u0yy1): the backend resolves the alias
    // when it dials, and a user or port sent as an override would be the
    // config as it stood when the list was read, outranking the config as it
    // stands at the dial.
    expect(newPaneByAlias).toHaveBeenCalledWith('myserver', { user: 'admin', port: 2222 })
  })

  it('handles degraded resolver with unavailable', async () => {
    const profileClient = {
      listProfiles: vi.fn(),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [],
        unavailable: { reason: 'no-ssh-binary', detail: 'ssh binary not found on PATH' },
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()

    expect(items).toHaveLength(1)
    expect(items[0].label).toContain('no-ssh-binary')
    expect(items[0].system).toBe(true)
    expect(newPaneByHost).not.toHaveBeenCalled()
  })

  it('handles empty aliases list', async () => {
    const profileClient = {
      listProfiles: vi.fn(),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [],
        unavailable: null,
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()

    expect(items).toHaveLength(0)
  })

  it('marks items with system flag', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [{ alias: 'myserver', hostName: '10.0.0.1' }],
        unavailable: null,
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()

    expect(items).toHaveLength(1)
    expect(items[0].system).toBe(true)
    expect(items[0].id).toBe('__ssh_alias:myserver')
  })

  it('carries no snapshot values into the open when the alias lists none', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [{ alias: 'db-prod', hostName: '10.0.0.5' }],
        unavailable: null,
      }),
    }
    const newPaneByAlias = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByAlias)

    const items = await provider.getItems()
    items[0].run()

    expect(newPaneByAlias).toHaveBeenCalledWith('db-prod', { user: undefined, port: undefined })
  })

  it('surfaces alias without user or port when config sets none', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [{ alias: 'bare-host', hostName: '10.0.0.1' }],
        unavailable: null,
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()
    expect(items[0].label).toBe('bare-host')
    expect(items[0].detail).toBe('10.0.0.1')
    items[0].run()
    expect(newPaneByHost).toHaveBeenCalledWith('bare-host', { user: undefined, port: undefined })
  })

  it('suppresses alias when a saved profile matches by alias (not hostName)', async () => {
    const profileClient = {
      // Profile saved with host='myserver' (the alias, NOT the resolved hostName)
      listProfiles: vi
        .fn()
        .mockResolvedValue([
          { id: 'ssh:myserver:1', type: 'ssh', name: 'My Server', options: { host: 'myserver' } },
        ]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [
          { alias: 'myserver', hostName: '10.0.0.1', user: 'admin' },
          { alias: 'other', hostName: '10.0.0.2' },
        ],
        unavailable: null,
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()
    // 'myserver' should be suppressed because its alias matches a saved profile's host
    expect(items).toHaveLength(1)
    expect(items[0].id).toBe('__ssh_alias:other')
  })

  it('preserves alias when saved profile host differs from alias', async () => {
    const profileClient = {
      // Profile saved with host='10.0.0.1' (resolved hostName, NOT the alias)
      listProfiles: vi
        .fn()
        .mockResolvedValue([
          { id: 'ssh:server:1', type: 'ssh', name: 'Server', options: { host: '10.0.0.1' } },
        ]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [{ alias: 'myserver', hostName: '10.0.0.1', user: 'admin' }],
        unavailable: null,
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()
    // 'myserver' should NOT be suppressed — saved profile stores hostName, not alias
    expect(items).toHaveLength(1)
    expect(items[0].id).toBe('__ssh_alias:myserver')
  })

  it('shows alias without user/port when config provided none', async () => {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([]),
      // The provider reads the groups with the profiles: the row's
      // second line names the group path (ALX-3577 §2).
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [{ alias: 'minimal', hostName: '10.0.0.1' }],
        unavailable: null,
      }),
    }
    const newPaneByHost = vi.fn()
    const provider = new SSHAliasQuickConnectProvider(profileClient as never, newPaneByHost)

    const items = await provider.getItems()
    expect(items).toHaveLength(1)
    // Label uses alias directly, no user or port decoration
    expect(items[0].label).toBe('minimal')
    expect(items[0].detail).toBe('10.0.0.1')
  })
})
/* ── Free-form (ad-hoc) connect provider ────────────────────────────── */

describe('AdHocQuickConnectProvider', () => {
  it('offers a Connect item for a bare host', () => {
    const newPaneByHost = vi.fn()
    const provider = new AdHocQuickConnectProvider(newPaneByHost)

    const items = provider.getQueryItems('example.com')

    expect(items).toHaveLength(1)
    expect(items[0].id).toBe('__ad_hoc_connect__')
    expect(items[0].label).toBe('Connect to example.com')
    expect(items[0].system).toBe(true)
    expect(items[0].badge).toBe('ad-hoc')

    items[0].run()
    // No port was named, so none travels: the destination's own config answers
    // (nocx-u0yy1).
    expect(newPaneByHost).toHaveBeenCalledWith('example.com', undefined, undefined)
  })

  it('parses user@host:port into host, user and port', () => {
    const newPaneByHost = vi.fn()
    const provider = new AdHocQuickConnectProvider(newPaneByHost)

    const items = provider.getQueryItems('deploy@example.com:2222')

    expect(items).toHaveLength(1)
    expect(items[0].label).toBe('Connect to deploy@example.com')
    expect(items[0].detail).toBe('port 2222')

    items[0].run()
    expect(newPaneByHost).toHaveBeenCalledWith('example.com', 'deploy', 2222)
  })

  it('accepts the ssh:// scheme', () => {
    const newPaneByHost = vi.fn()
    const provider = new AdHocQuickConnectProvider(newPaneByHost)

    const items = provider.getQueryItems('ssh://deploy@10.0.0.1:2222')
    items[0].run()
    expect(newPaneByHost).toHaveBeenCalledWith('10.0.0.1', 'deploy', 2222)
  })

  it('accepts a bracketed IPv6 literal', () => {
    const newPaneByHost = vi.fn()
    const provider = new AdHocQuickConnectProvider(newPaneByHost)

    const items = provider.getQueryItems('[::1]:2222')
    items[0].run()
    expect(newPaneByHost).toHaveBeenCalledWith('::1', undefined, 2222)
  })

  it('trims surrounding whitespace', () => {
    const provider = new AdHocQuickConnectProvider(vi.fn())
    expect(provider.getQueryItems('  example.com  ')).toHaveLength(1)
  })

  it('offers nothing for an empty query', () => {
    const provider = new AdHocQuickConnectProvider(vi.fn())
    expect(provider.getQueryItems('')).toHaveLength(0)
    expect(provider.getQueryItems('   ')).toHaveLength(0)
  })

  it('offers nothing for a malformed string with no host', () => {
    const provider = new AdHocQuickConnectProvider(vi.fn())
    expect(provider.getQueryItems('user@')).toHaveLength(0)
    expect(provider.getQueryItems(':2222')).toHaveLength(0)
    expect(provider.getQueryItems('ssh://')).toHaveLength(0)
  })

  it('shows an explicit :22, which is a port the person named', () => {
    const newPaneByHost = vi.fn()
    const provider = new AdHocQuickConnectProvider(newPaneByHost)
    const items = provider.getQueryItems('example.com:22')
    expect(items[0].detail).toBe('port 22')
    items[0].run()
    expect(newPaneByHost).toHaveBeenCalledWith('example.com', undefined, 22)
  })

  it('offers nothing for a malformed port', () => {
    const provider = new AdHocQuickConnectProvider(vi.fn())
    expect(provider.getQueryItems('example.com:abc')).toHaveLength(0)
    expect(provider.getQueryItems('example.com:0')).toHaveLength(0)
    expect(provider.getQueryItems('example.com:65536')).toHaveLength(0)
  })

  it('contributes no static items', () => {
    const provider = new AdHocQuickConnectProvider(vi.fn())
    expect(provider.getItems()).toHaveLength(0)
  })
})

/* ── Free-form connect entry in the picker ──────────────────────────── */

describe('free-form connect entry', () => {
  let container: HTMLDivElement

  beforeEach(() => {
    container = document.createElement('div')
    document.body.append(container)
  })

  afterEach(() => {
    container.remove()
  })

  /** Wait for microtasks (createEffect's async body) to settle. */
  async function waitForItems(): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, 0))
  }

  function typeQuery(input: HTMLInputElement, value: string): void {
    input.value = value
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }

  function makePicker(newPaneByHost: Mock): QuickConnectController {
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    const providers: QuickConnectProvider[] = [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn()),
      new SSHQuickConnectProvider(
        {
          listProfiles: vi.fn().mockResolvedValue([]),
          listGroups: vi.fn().mockResolvedValue([]),
        } as never,
        vi.fn(),
      ),
      new AdHocQuickConnectProvider(newPaneByHost),
    ]
    ctrl.mount(container, providers)
    ctrl.show()
    return ctrl
  }

  it('offers Connect for a query matching nothing and connects via newPaneByHost', async () => {
    const newPaneByHost = vi.fn()
    makePicker(newPaneByHost)
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    typeQuery(input!, 'unknown-host')

    const items = container.querySelectorAll('.quick-connect__item')
    expect(items).toHaveLength(1)
    expect(items[0].textContent).toContain('Connect to unknown-host')

    // Reachable by keyboard alone: the row is selected and Enter activates it.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))

    expect(newPaneByHost).toHaveBeenCalledWith('unknown-host', undefined, undefined)
    const dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog?.open).toBe(false)

    // Nothing was persisted: the ad-hoc path only ever called newPaneByHost —
    // the picker's profile client has no write method on this path at all.
    expect(newPaneByHost).toHaveBeenCalledOnce()
  })

  it('ranks a matching saved profile above the ad-hoc entry — suppresses it', async () => {
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    const providers: QuickConnectProvider[] = [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn()),
      new SSHQuickConnectProvider(
        {
          listProfiles: vi.fn().mockResolvedValue([
            {
              id: 'ssh:custom:prod:uuid',
              type: 'ssh' as const,
              name: 'Production DB',
              options: { host: 'example.com', port: 22, user: 'deploy' },
            },
          ]),
          // The provider reads the groups with the profiles: the row's
          // second line names the group path (ALX-3577 §2).
          listGroups: vi.fn().mockResolvedValue([]),
        } as never,
        vi.fn(),
      ),
      new AdHocQuickConnectProvider(vi.fn()),
    ]
    ctrl.mount(container, providers)
    ctrl.show()
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    typeQuery(input!, 'example.com')

    const items = container.querySelectorAll('.quick-connect__item')
    expect(items).toHaveLength(1)
    expect(items[0].textContent).toContain('deploy@example.com')
    expect(items[0].textContent).not.toContain('Connect to')
  })

  /**
   * The same promise as the two tests above, held across the window where the
   * saved list is not yet known.
   *
   * "Nothing matched" is only knowable once the providers have answered. While
   * they have not, the list is EMPTY rather than exhausted, and offering the
   * ad-hoc row there means Enter dials a host that merely shares the name of a
   * profile the person actually saved — with none of its credentials. CI caught
   * exactly that: a fresh profile, typed at once, opened as `root@<the profile
   * name>` and the pane read "nothing to authenticate" (nocx-k1691).
   */
  it('offers nothing — not the ad-hoc row — until the saved list has answered', async () => {
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    let release!: (profiles: unknown[]) => void
    const pending = new Promise<unknown[]>((resolve) => {
      release = resolve
    })
    const newPaneByHost = vi.fn()
    const providers: QuickConnectProvider[] = [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn()),
      new SSHQuickConnectProvider(
        {
          listProfiles: vi.fn().mockReturnValue(pending),
          listGroups: vi.fn().mockResolvedValue([]),
        } as never,
        vi.fn(),
      ),
      new AdHocQuickConnectProvider(newPaneByHost),
    ]
    ctrl.mount(container, providers)
    ctrl.show()
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    // A query the ad-hoc provider WOULD parse into a host, so the row is
    // suppressed by the load state rather than by failing to parse.
    typeQuery(input!, 'prod-db.internal')

    expect(container.querySelectorAll('.quick-connect__item')).toHaveLength(0)
    expect(container.querySelector('.quick-connect__empty')?.textContent).toContain('Loading')

    // And Enter here is a no-op, not a connection to somewhere else.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    expect(newPaneByHost).not.toHaveBeenCalled()

    release([
      {
        id: 'ssh:custom:prod:uuid',
        type: 'ssh' as const,
        name: 'prod-db.internal',
        options: { host: '10.0.0.4', port: 22, user: 'deploy' },
      },
    ])
    await waitForItems()

    const items = container.querySelectorAll('.quick-connect__item')
    expect(items).toHaveLength(1)
    expect(items[0].textContent).toContain('prod-db.internal')
    expect(items[0].textContent).not.toContain('Connect to')

    // Enter now reaches the SAVED profile, which is the whole point of waiting.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    expect(newPaneByHost).not.toHaveBeenCalled()
  })

  /**
   * A provider that THREW is not an empty list. `loadItems` skips a failed
   * provider silently, and the ad-hoc fallback then read that silence as "you
   * know this host and we do not": a saved profile whose NAME the person typed
   * became `Connect to e2e-reconnect-<n>`, dialled `root@<the profile name>`
   * and died in DNS — with the profile's real host, port and key sitting in the
   * list that never answered (nocx-atpw5.1.31).
   */
  it('offers nothing — not the ad-hoc row — when the saved list failed to answer', async () => {
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    const newPaneByHost = vi.fn()
    const providers: QuickConnectProvider[] = [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn()),
      new SSHQuickConnectProvider(
        { listProfiles: vi.fn().mockRejectedValue(new Error('the wire went away')) } as never,
        vi.fn(),
      ),
      new AdHocQuickConnectProvider(newPaneByHost),
    ]
    ctrl.mount(container, providers)
    ctrl.show()
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    // The name of the profile the person saved, which the failed list owed.
    typeQuery(input!, 'e2e-reconnect-1750000000000')

    expect(container.querySelectorAll('.quick-connect__item')).toHaveLength(0)

    // Enter on an unknown list is a no-op, never a dial of the typed name.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    expect(newPaneByHost).not.toHaveBeenCalled()
  })

  it('ranks a matching alias above the ad-hoc entry — suppresses it', async () => {
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    const providers: QuickConnectProvider[] = [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn()),
      new SSHQuickConnectProvider(
        { listProfiles: vi.fn().mockResolvedValue([]) } as never,
        vi.fn(),
      ),
      new SSHAliasQuickConnectProvider(
        {
          listProfiles: vi.fn().mockResolvedValue([]),
          // The provider reads the groups with the profiles: the row's
          // second line names the group path (ALX-3577 §2).
          listGroups: vi.fn().mockResolvedValue([]),
          listSSHAliases: vi.fn().mockResolvedValue({
            aliases: [{ alias: 'example.com', hostName: '10.0.0.1' }],
            unavailable: null,
          }),
        } as never,
        vi.fn(),
      ),
      new AdHocQuickConnectProvider(vi.fn()),
    ]
    ctrl.mount(container, providers)
    ctrl.show()
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    typeQuery(input!, 'example.com')

    const items = container.querySelectorAll('.quick-connect__item')
    expect(items).toHaveLength(1)
    expect(items[0].textContent).toContain('example.com')
    // A calm source chip at the row's edge, not the shouting `ALIAS` that sat
    // in the middle of the row (ALX-3577 §2).
    expect(items[0].textContent).toContain('ssh config')
    expect(items[0].textContent).not.toContain('Connect to')
  })

  it('reports a malformed string instead of connecting', async () => {
    const newPaneByHost = vi.fn()
    makePicker(newPaneByHost)
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    typeQuery(input!, 'user@')

    expect(container.querySelectorAll('.quick-connect__item')).toHaveLength(0)
    const empty = container.querySelector('.quick-connect__empty')
    expect(empty?.textContent).toContain('Could not parse')
    expect(empty?.textContent).toContain('user@host:port')

    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    expect(newPaneByHost).not.toHaveBeenCalled()
  })
})

/* ── Palette and drill-in (nocx-4t37) ───────────────────────────────── */

describe('palette and drill-in', () => {
  let container: HTMLDivElement

  beforeEach(() => {
    container = document.createElement('div')
    document.body.append(container)
  })

  afterEach(() => {
    container.remove()
  })

  async function waitForItems(): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, 0))
  }

  function typeQuery(input: HTMLInputElement, value: string): void {
    input.value = value
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }

  /** The full picker: commands (with a drill), one saved profile, ad-hoc. */
  function makePicker(run = vi.fn()): {
    ctrl: QuickConnectController
    run: Mock
    newPaneByHost: Mock
  } {
    const newPaneByHost = vi.fn()
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    const drillCommand = {
      id: '__forward_port__',
      label: 'Forward a port',
      detail: 'Expose a port on this machine',
      steps: [
        {
          name: 'server',
          fetch: () =>
            Promise.resolve([{ id: 'srv-1', label: 'deploy@example.com', detail: 'Prod' }]),
        },
        {
          name: 'port',
          fetch: () =>
            Promise.resolve([
              { id: 'port-8080', label: ':8080', detail: '10.0.0.1:8080', value: '10.0.0.1:8080' },
            ]),
        },
      ],
      run,
    }
    const providers: QuickConnectProvider[] = [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn(), drillCommand),
      new SSHQuickConnectProvider(
        {
          listProfiles: vi.fn().mockResolvedValue([
            {
              id: 'ssh:custom:prod:uuid',
              type: 'ssh' as const,
              name: 'Production DB',
              options: { host: 'example.com', port: 22, user: 'deploy' },
            },
          ]),
          // The provider reads the groups with the profiles: the row's
          // second line names the group path (ALX-3577 §2).
          listGroups: vi.fn().mockResolvedValue([]),
        } as never,
        vi.fn(),
      ),
      new AdHocQuickConnectProvider(newPaneByHost),
    ]
    ctrl.mount(container, providers)
    return { ctrl, run, newPaneByHost }
  }

  function labels(): string[] {
    return Array.from(container.querySelectorAll('.quick-connect__item')).map((el) =>
      (el.textContent ?? '').trim(),
    )
  }

  it('the palette (showPalette) mixes commands and hosts, each row typed on the right', async () => {
    const { ctrl } = makePicker()
    ctrl.showPalette()
    await waitForItems()

    const shown = labels()
    expect(shown.some((l) => l.includes('Local shell'))).toBe(true)
    expect(shown.some((l) => l.includes('Forward a port'))).toBe(true)
    expect(shown.some((l) => l.includes('deploy@example.com'))).toBe(true)

    // The type badges: Command on commands, Host on hosts.
    const kinds = Array.from(container.querySelectorAll('.quick-connect__item-kind')).map((el) =>
      (el.textContent ?? '').trim(),
    )
    expect(kinds.some((k) => k === 'Command')).toBe(true)
    expect(kinds.some((k) => k === 'Host')).toBe(true)
  })

  it('the caret (show) opens the plain server list: no commands, no type badges', async () => {
    const { ctrl } = makePicker()
    ctrl.show()
    await waitForItems()

    const shown = labels()
    expect(shown.some((l) => l.includes('deploy@example.com'))).toBe(true)
    expect(shown.some((l) => l.includes('Local shell'))).toBe(false)
    expect(shown.some((l) => l.includes('Forward a port'))).toBe(false)
    expect(container.querySelectorAll('.quick-connect__item-kind')).toHaveLength(0)
  })

  it('ad-hoc connect still works inside the palette', async () => {
    const { ctrl, newPaneByHost } = makePicker()
    ctrl.showPalette()
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    typeQuery(input!, 'unknown-host')

    const items = container.querySelectorAll('.quick-connect__item')
    expect(items).toHaveLength(1)
    expect(items[0].textContent).toContain('Connect to unknown-host')
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    expect(newPaneByHost).toHaveBeenCalledWith('unknown-host', undefined, undefined)
  })

  it('a command that needs a target drills in: server, then port, then runs', async () => {
    const { ctrl, run } = makePicker()
    ctrl.showPalette()
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    typeQuery(input!, 'forward')
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await waitForItems()

    // Drill mode: the breadcrumb names the command, the list is the servers.
    const drill = container.querySelector('.quick-connect__drill')
    expect(drill?.textContent).toContain('Forward a port')
    expect(drill?.textContent).toContain('server')
    const serverRows = container.querySelectorAll('.quick-connect__item')
    expect(serverRows).toHaveLength(1)
    expect(serverRows[0].textContent).toContain('deploy@example.com')

    // Choose the server: the list becomes the ports, the trail gains it.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await waitForItems()

    const drill2 = container.querySelector('.quick-connect__drill')
    expect(drill2?.textContent).toContain('deploy@example.com')
    expect(drill2?.textContent).toContain('port')
    const portRows = container.querySelectorAll('.quick-connect__item')
    expect(portRows).toHaveLength(1)
    expect(portRows[0].textContent).toContain(':8080')

    // Choose the port: the command runs with the completed selection.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await waitForItems()

    expect(run).toHaveBeenCalledOnce()
    const selections = run.mock.calls[0][0] as readonly DrillSelection[]
    expect(selections.map((s) => s.stepName)).toEqual(['server', 'port'])
    expect(selections[0].item.id).toBe('srv-1')
    expect(selections[1].item.value).toBe('10.0.0.1:8080')

    const dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog?.open).toBe(false)
  })

  it('Backspace on an empty filter walks the drill back one step at a time', async () => {
    const { ctrl, run } = makePicker()
    ctrl.showPalette()
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    typeQuery(input!, 'forward')
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await waitForItems()
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await waitForItems()

    // Two steps in: the trail shows the chosen server.
    expect(container.querySelector('.quick-connect__drill')?.textContent).toContain(
      'deploy@example.com',
    )

    // Backspace walks back to the server step; the trail loses the choice.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Backspace', bubbles: true }))
    await waitForItems()
    expect(container.querySelector('.quick-connect__drill')?.textContent).not.toContain(
      'deploy@example.com',
    )

    // One more Backspace exits the drill back to the palette; the dialog
    // stays open.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Backspace', bubbles: true }))
    await waitForItems()
    expect(container.querySelector('.quick-connect__drill')).toBeNull()
    const dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog?.open).toBe(true)
    expect(labels().some((l) => l.includes('Local shell'))).toBe(true)

    expect(run).not.toHaveBeenCalled()
  })

  it('Escape walks the drill back and only closes at the palette root', async () => {
    const { ctrl } = makePicker()
    ctrl.showPalette()
    await waitForItems()

    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    typeQuery(input!, 'forward')
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await waitForItems()
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    await waitForItems()

    // Escape at a drill step walks back — it does not close the dialog.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await waitForItems()
    expect(container.querySelector('.quick-connect__drill')).toBeTruthy()
    let dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog?.open).toBe(true)

    // Escape at the drill root exits the drill; the dialog stays open.
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    await waitForItems()
    expect(container.querySelector('.quick-connect__drill')).toBeNull()
    dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog?.open).toBe(true)
  })

  it('a degraded ssh -G resolver renders as a row in both presentations — never as no results', async () => {
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    const providers: QuickConnectProvider[] = [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn()),
      new SSHAliasQuickConnectProvider(
        {
          listProfiles: vi.fn().mockResolvedValue([]),
          // The provider reads the groups with the profiles: the row's
          // second line names the group path (ALX-3577 §2).
          listGroups: vi.fn().mockResolvedValue([]),
          listSSHAliases: vi.fn().mockResolvedValue({
            aliases: [],
            unavailable: { reason: 'no-ssh-binary', detail: 'ssh binary not found on PATH' },
          }),
        } as never,
        vi.fn(),
      ),
    ]
    ctrl.mount(container, providers)

    ctrl.show()
    await waitForItems()
    expect(labels().some((l) => l.includes('SSH config: no-ssh-binary'))).toBe(true)

    ctrl.showPalette()
    await waitForItems()
    expect(labels().some((l) => l.includes('SSH config: no-ssh-binary'))).toBe(true)
    expect(labels().some((l) => l.includes('Local shell'))).toBe(true)
  })
})

/* ── The caret admits a way to create a connection (nocx-d4us) ──────── */

describe('the caret offers "New connection" (nocx-d4us)', () => {
  let container: HTMLDivElement

  beforeEach(() => {
    container = document.createElement('div')
    document.body.append(container)
  })

  afterEach(() => {
    container.remove()
  })

  async function waitForItems(): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, 0))
  }

  /** The full picker, as the app wires it (main.tsx): the actions provider
   *  FIRST (its "New connection" row would otherwise jump ahead of every
   *  saved host), one saved profile, the drill command, ad-hoc. */
  function makeCaret(run = vi.fn()) {
    const newConnection = vi.fn()
    const newSSHPane = vi.fn()
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    const drillCommand = {
      id: '__forward_port__',
      label: 'Forward a port',
      detail: 'Expose a port on this machine',
      steps: [
        {
          name: 'server',
          fetch: () =>
            Promise.resolve([{ id: 'srv-1', label: 'deploy@example.com', detail: 'Prod' }]),
        },
        {
          name: 'port',
          fetch: () =>
            Promise.resolve([
              { id: 'port-8080', label: ':8080', detail: '10.0.0.1:8080', value: '10.0.0.1:8080' },
            ]),
        },
      ],
      run,
    }
    const providers: QuickConnectProvider[] = [
      new ActionsQuickConnectProvider(vi.fn(), newConnection, drillCommand),
      new SSHQuickConnectProvider(
        {
          listProfiles: vi.fn().mockResolvedValue([
            {
              id: 'ssh:custom:prod:uuid',
              type: 'ssh' as const,
              name: 'Production DB',
              // NOT 22: the palette's Enter must carry the profile's real
              // port to the pane, or the pane it opens cannot be matched
              // back to this profile after a restart (nocx-xhm9e).
              options: { host: 'example.com', port: 2202, user: 'deploy' },
            },
          ]),
          // The provider reads the groups with the profiles: the row's
          // second line names the group path (ALX-3577 §2).
          listGroups: vi.fn().mockResolvedValue([]),
        } as never,
        newSSHPane,
      ),
      new AdHocQuickConnectProvider(vi.fn()),
    ]
    ctrl.mount(container, providers)
    return { ctrl, newConnection, newSSHPane }
  }

  function labels(): string[] {
    return Array.from(container.querySelectorAll('.quick-connect__item')).map((el) =>
      (el.textContent ?? '').trim(),
    )
  }

  it('lists a row for creating a connection, after the saved hosts, and activating it reaches startNewConnection()', async () => {
    const { ctrl, newConnection } = makeCaret()
    ctrl.show()
    await waitForItems()

    const shown = labels()
    expect(shown.some((l) => l.includes('New connection'))).toBe(true)
    expect(shown.some((l) => l.includes('Define an SSH connection'))).toBe(true)

    // The saved host is still the first row: the create affordance is added
    // after the hosts, not in front of them.
    expect(shown[0]).toContain('deploy@example.com')

    const row = [...container.querySelectorAll<HTMLElement>('.quick-connect__item')].find((el) =>
      (el.textContent ?? '').includes('New connection'),
    )
    expect(row).toBeTruthy()
    row?.click()

    expect(newConnection).toHaveBeenCalledOnce()
    const dialog = container.querySelector<HTMLDialogElement>('dialog.nocx-dialog')
    expect(dialog?.open).toBe(false)
  })

  it('keeps "Forward a port" out of the caret — admitted by flag, not by kind', async () => {
    const { ctrl } = makeCaret()
    ctrl.show()
    await waitForItems()

    const shown = labels()
    expect(shown.some((l) => l.includes('Forward a port'))).toBe(false)
    expect(shown.some((l) => l.includes('Local shell'))).toBe(false)
  })

  it('Enter on an empty query in the caret still activates the first saved host', async () => {
    const { ctrl, newSSHPane, newConnection } = makeCaret()
    ctrl.show()
    await waitForItems()

    const input = container.querySelector<HTMLElement>('.quick-connect__search input')
    expect(input).toBeTruthy()
    input!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))

    expect(newSSHPane).toHaveBeenCalledWith(
      'ssh:custom:prod:uuid',
      'example.com',
      'deploy',
      2202,
      'Production DB',
    )
    expect(newConnection).not.toHaveBeenCalled()
  })

  it('the palette still shows both command rows — New connection and Forward a port', async () => {
    const { ctrl } = makeCaret()
    ctrl.showPalette()
    await waitForItems()

    const shown = labels()
    expect(shown.some((l) => l.includes('New connection'))).toBe(true)
    expect(shown.some((l) => l.includes('Forward a port'))).toBe(true)
  })

  it('the secrets variant still admits no command row — the flagged one included', async () => {
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    ctrl.mount(container, [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn()),
      new SecretsQuickConnectProvider({
        status: () => Promise.resolve({ state: 'unsealed' as const }),
        inventory: () => Promise.resolve({ entries: [] }),
        insert: vi.fn(),
        create: vi.fn(),
        requestUnseal: vi.fn(),
        requestSetup: vi.fn(),
      }),
    ])
    ctrl.showSecrets()
    await waitForItems()

    const rows = [...container.querySelectorAll('[role="option"]')].map((el) =>
      (el.textContent ?? '').trim(),
    )
    expect(rows.some((r) => r.includes('New connection'))).toBe(false)
    expect(rows.some((r) => r.includes('Forward a port'))).toBe(false)
  })
})

describe('the secret picker (nocx-fk32)', () => {
  let container: HTMLDivElement

  beforeEach(() => {
    container = document.createElement('div')
    document.body.append(container)
  })
  afterEach(() => {
    container.remove()
  })

  const inventory = () =>
    Promise.resolve({
      entries: [
        { id: 'secrow:1', name: 'pi@192.0.2.93', kind: 'password' },
        { id: 'secrow:2', name: 'deploy key', kind: 'private-key' },
      ],
    })

  function mountSecrets(deps: Partial<SecretsProviderDeps> = {}) {
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    ctrl.mount(container, [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn()),
      new SecretsQuickConnectProvider({
        status: () => Promise.resolve({ state: 'unsealed' as const }),
        inventory,
        insert: vi.fn(),
        create: vi.fn(),
        requestUnseal: vi.fn(),
        requestSetup: vi.fn(),
        ...deps,
      }),
    ])
    return ctrl
  }

  const settle = () => new Promise((r) => setTimeout(r, 0))

  const rowTexts = () =>
    [...container.querySelectorAll('[role="option"]')].map((el) => (el.textContent ?? '').trim())

  const typeFilter = async (text: string) => {
    const input = container.querySelector<HTMLInputElement>('.quick-connect__search input')
    if (!input) throw new Error('no filter field')
    input.value = text
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await settle()
  }

  it('lists the vault names and hands the chosen NAME to the insert seam', async () => {
    const insert = vi.fn()
    const ctrl = mountSecrets({ insert })
    ctrl.showSecrets()
    await settle()

    const rows = [...container.querySelectorAll('[role="option"]')].map((el) =>
      (el.textContent ?? '').trim(),
    )
    expect(rows.some((r) => r.includes('pi@192.0.2.93'))).toBe(true)
    expect(rows.some((r) => r.includes('deploy key'))).toBe(true)
    // Commands are not secrets: the variant admits one kind set.
    expect(rows.some((r) => r.includes('Local shell'))).toBe(false)

    const target = [...container.querySelectorAll<HTMLElement>('[role="option"]')].find((el) =>
      (el.textContent ?? '').includes('pi@192.0.2.93'),
    )
    target?.click()
    // The picker never sees material — only the name the reference carries.
    expect(insert).toHaveBeenCalledWith('pi@192.0.2.93')
  })

  it('keeps secrets out of the palette — one Enter must not mean two things', async () => {
    const insert = vi.fn()
    const ctrl = mountSecrets({ insert })
    ctrl.showPalette()
    await settle()

    const rows = [...container.querySelectorAll('[role="option"]')].map((el) =>
      (el.textContent ?? '').trim(),
    )
    expect(rows.some((r) => r.includes('Local shell'))).toBe(true)
    expect(rows.some((r) => r.includes('pi@192.0.2.93'))).toBe(false)
  })

  it('keeps secrets out of the plain server list too', async () => {
    const ctrl = mountSecrets()
    ctrl.show()
    await settle()
    const rows = [...container.querySelectorAll('[role="option"]')].map((el) =>
      (el.textContent ?? '').trim(),
    )
    expect(rows.some((r) => r.includes('pi@192.0.2.93'))).toBe(false)
  })

  // The secret the vault does not hold yet is the one the user came to type
  // (nocx-fk32.1). Without this row the picker's answer to "it is not here"
  // is silence plus a Settings page they have to know about.
  it('offers to create the secret, as the last row, with what was typed', async () => {
    const create = vi.fn()
    const ctrl = mountSecrets({ create })
    ctrl.showSecrets()
    await settle()

    const initial = rowTexts()
    expect(initial[initial.length - 1]).toContain('Add a secret')

    await typeFilter('gitlab token')
    // Nothing matched, and the offer is still there — closing it at exactly
    // the keystroke that names a new secret takes the offer away as the user
    // reaches for it.
    const rows = rowTexts()
    expect(rows).toHaveLength(1)
    expect(rows[0]).toContain('gitlab token')

    const row = container.querySelector<HTMLElement>('[role="option"]')
    row?.click()
    expect(create).toHaveBeenCalledWith('gitlab token')
  })

  it('offers it on an empty vault, where the list has nothing else to say', async () => {
    const ctrl = mountSecrets({ inventory: () => Promise.resolve({ entries: [] }) })
    ctrl.showSecrets()
    await settle()

    expect(rowTexts()).toEqual([expect.stringContaining('Add a secret')])
  })

  it('never offers to create from the palette or the server list', async () => {
    const ctrl = mountSecrets()
    ctrl.showPalette()
    await settle()
    expect(rowTexts().some((r) => r.includes('Add a secret'))).toBe(false)

    ctrl.show()
    await settle()
    expect(rowTexts().some((r) => r.includes('Add a secret'))).toBe(false)
  })

  // "No secrets" and "there is no vault" are different facts, and an empty
  // list tells the user the first one (nocx-fk32.3).
  it('offers to set protection up when there is no vault yet', async () => {
    const requestSetup = vi.fn()
    const create = vi.fn()
    const ctrl = mountSecrets({
      status: () => Promise.resolve({ state: 'uninitialized' as const }),
      inventory: () => Promise.reject(new Error('vault-uninitialized')),
      requestSetup,
      create,
    })
    ctrl.showSecrets()
    await settle()

    expect(rowTexts()).toEqual([expect.stringContaining('Set up the vault')])
    // Nothing to add a secret TO yet: the offer to create would be a second
    // answer to the same question, and the wrong one.
    expect(rowTexts().some((r) => r.includes('Add a secret'))).toBe(false)

    container.querySelector<HTMLElement>('[role="option"]')?.click()
    expect(requestSetup).toHaveBeenCalledTimes(1)
    expect(create).not.toHaveBeenCalled()
  })

  // The dispatcher raises the unlock dialog for a sealed vault and retries,
  // so a successful unlock fills the list. This is the path where it did
  // not: the prompt was dismissed, and the vault is locked, not empty.
  it('names the condition when the inventory could not be read', async () => {
    const requestUnseal = vi.fn()
    const ctrl = mountSecrets({
      status: () => Promise.resolve({ state: 'sealed' as const }),
      inventory: () => Promise.reject(new Error('cancelled')),
      requestUnseal,
    })
    ctrl.showSecrets()
    await settle()

    expect(rowTexts()).toEqual([expect.stringContaining('Unlock the vault')])
    expect(rowTexts().some((r) => r.includes('Add a secret'))).toBe(false)

    container.querySelector<HTMLElement>('[role="option"]')?.click()
    expect(requestUnseal).toHaveBeenCalledTimes(1)
  })

  it('lists the secrets after an unlock the dispatcher retried for it', async () => {
    // A sealed vault whose inventory call resolves is exactly what the
    // dispatcher's unlock-and-retry seam produces; no offer row belongs in
    // front of a list that arrived.
    const ctrl = mountSecrets({ status: () => Promise.resolve({ state: 'sealed' as const }) })
    ctrl.showSecrets()
    await settle()

    expect(rowTexts().some((r) => r.includes('pi@192.0.2.93'))).toBe(true)
    expect(rowTexts().some((r) => r.includes('Unlock the vault'))).toBe(false)
  })
})

/* ── Sections and the row's trailing column (ALX-3577) ──────────────────
 *
 * The owner's screenshot: two rows reading `shady@macmini`, no headings, a
 * bare line between groups and `ALIAS` shouted in the middle of a row. What
 * these cases watch is the surface a person actually sees — rendered sections,
 * the fact that tells two rows apart, and the keyboard never stopping on a
 * heading.
 */
describe('sections and the row column (ALX-3577)', () => {
  let container: HTMLDivElement

  beforeEach(() => {
    container = document.createElement('div')
    document.body.append(container)
  })

  afterEach(() => {
    container.remove()
  })

  async function waitForItems(): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, 0))
  }

  function typeQuery(input: HTMLInputElement, value: string): void {
    input.value = value
    input.dispatchEvent(new Event('input', { bubbles: true }))
  }

  function input(): HTMLInputElement {
    return container.querySelector<HTMLInputElement>('.quick-connect__search input')!
  }

  function rowTexts(): string[] {
    return Array.from(container.querySelectorAll('.quick-connect__item')).map((el) =>
      (el.textContent ?? '').trim(),
    )
  }

  function headerTexts(): string[] {
    return Array.from(container.querySelectorAll('.quick-connect__group-header')).map((el) =>
      (el.textContent ?? '').trim(),
    )
  }

  /** Two saved connections on one address, an alias and the caret's own row. */
  function makePicker(): void {
    const profileClient = {
      listProfiles: vi.fn().mockResolvedValue([
        {
          id: 'ssh:custom:macmini-home:uuid',
          type: 'ssh' as const,
          name: 'macmini (home)',
          group: 'g-home',
          options: { host: 'macmini', user: 'shady', keySecret: 'sec:key' },
        },
        {
          id: 'ssh:custom:bastion:uuid',
          type: 'ssh' as const,
          name: 'bastion',
          options: { host: 'bastion.example.com', user: 'root', auth: 'agent' },
        },
      ]),
      listGroups: vi.fn().mockResolvedValue([{ id: 'g-home', name: 'Home' }]),
      listSSHAliases: vi.fn().mockResolvedValue({
        aliases: [{ alias: 'proxmox', hostName: '192.168.0.20', user: 'root' }],
        unavailable: null,
      }),
    }
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    ctrl.mount(container, [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn()),
      new SSHQuickConnectProvider(profileClient as never, vi.fn()),
      new SSHAliasQuickConnectProvider(profileClient as never, vi.fn()),
      new AdHocQuickConnectProvider(vi.fn()),
    ])
    ctrl.show()
  }

  it('heads every non-empty section, the path one in its own case', async () => {
    makePicker()
    await waitForItems()

    // The first section is headed too — the heading was missing at the top as
    // well as between the groups.
    expect(headerTexts()).toEqual(['Saved connections', '~/.ssh/config', 'Actions'])

    const headers = Array.from(container.querySelectorAll('.quick-connect__group-header'))
    // A caption upper-cases, so the path is not one: it is a mono span.
    expect(headers[0].querySelector('.ui-caption')).toBeTruthy()
    expect(headers[1].querySelector('.ui-caption')).toBeNull()
    expect(headers[1].querySelector('.quick-connect__group-path')?.textContent).toBe(
      '~/.ssh/config',
    )
  })

  it('sections the listbox by group, and a heading is never an option', async () => {
    makePicker()
    await waitForItems()

    const groups = Array.from(container.querySelectorAll('[role="group"]'))
    expect(groups.map((g) => g.getAttribute('aria-label'))).toEqual([
      'Saved connections',
      '~/.ssh/config',
      'Actions',
    ])
    // Four rows, three headings: the headings are not rows, and no row is a
    // heading — which is what `role="presentation"` inside the group buys.
    expect(container.querySelectorAll('.quick-connect__item')).toHaveLength(4)
    expect(container.querySelectorAll('.quick-connect__group-header[role="option"]')).toHaveLength(
      0,
    )
  })

  it('tells the two connections apart by the facts that differ, in one right column', async () => {
    makePicker()
    await waitForItems()

    const rows = rowTexts()
    // No `shady@macmini   macmini`: the second line says what the address does
    // not — the name, the group — and the right column says how it signs in.
    expect(rows[0]).toContain('shady@macmini')
    expect(rows[0]).toContain('macmini (home) · Home')
    expect(rows[0]).toContain('Vault key')
    // The address is not repeated beside itself.
    expect(rows[0].match(/shady@macmini/g)).toHaveLength(1)

    expect(rows[1]).toContain('SSH agent')
    // An alias: same row shape, its source as a calm chip at the edge.
    expect(rows[2]).toContain('root@proxmox')
    expect(rows[2]).toContain('192.168.0.20')
    expect(rows[2]).toContain('ssh config')
    expect(rows[2]).not.toContain('ALIAS')
  })

  it('filters by the second line and by the method, so two profiles on one address split', async () => {
    makePicker()
    await waitForItems()
    typeQuery(input(), 'macmini home')
    expect(rowTexts()).toHaveLength(1)
    expect(rowTexts()[0]).toContain('shady@macmini')

    typeQuery(input(), 'macmini vault')
    expect(rowTexts()).toHaveLength(1)
    expect(rowTexts()[0]).toContain('Vault key')

    typeQuery(input(), 'agent')
    expect(rowTexts()).toHaveLength(1)
    expect(rowTexts()[0]).toContain('bastion')
  })

  it('never stops the keyboard on a heading: ↓ crosses sections row by row', async () => {
    makePicker()
    await waitForItems()

    const selected = (): string =>
      container.querySelector<HTMLElement>('.quick-connect__item--selected')?.textContent ?? ''

    expect(selected()).toContain('shady@macmini')
    // Row 1 is the last of the saved connections; ↓ lands on the first alias
    // row rather than on the `~/.ssh/config` heading.
    input().dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    expect(selected()).toContain('bastion')
    input().dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    expect(selected()).toContain('root@proxmox')
    // …and up again, still never on a heading.
    input().dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowUp', bubbles: true }))
    expect(selected()).toContain('bastion')
    expect(container.querySelector('.quick-connect__group-header--selected')).toBeNull()
    expect(container.querySelectorAll('.quick-connect__item--selected')).toHaveLength(1)
  })

  // nocx-sjqca: the arrows move a SELECTION, not the browser's focus, so
  // nothing scrolled the list — with more rows than fit, the highlighted row
  // walked off the bottom edge and stayed there until the index wrapped.
  // jsdom has no layout, so what is asserted here is that the row the
  // keyboard landed on is the one the browser is asked to bring into view;
  // the real geometry is the e2e criterion.
  it('asks the browser to bring the row the arrows landed on into view', async () => {
    makePicker()
    await waitForItems()

    const rows = Array.from(container.querySelectorAll<HTMLElement>('.quick-connect__item'))
    const scrolled = rows.map((row) => {
      const spy = vi.fn()
      row.scrollIntoView = spy
      return spy
    })

    input().dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))
    input().dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }))

    // Row 2 (the alias) is selected, and it is the row that was scrolled —
    // by the minimum, so a visible row does not jump under the pointer.
    expect(rows[2].classList.contains('quick-connect__item--selected')).toBe(true)
    expect(scrolled[2]).toHaveBeenCalledWith({ block: 'nearest' })
    // The row it did not land on was never scrolled: one call per landing,
    // not a sweep of the list.
    expect(scrolled[3]).not.toHaveBeenCalled()
  })

  // Review of ALX-3756 §1: the scroll hung off the whole filtered list, so a
  // query that kept the list long scrolled it back to the selected index even
  // though nobody had moved the keyboard — after the person had scrolled the
  // list by hand. The selection is the only trigger now.
  it('does not scroll when the query changes the list under a still selection', async () => {
    makePicker()
    await waitForItems()

    // A prototype-level spy, not one per row: filtering replaces the rows, so
    // a spy attached to an element that is about to be detached would pass by
    // missing the scroll rather than by preventing it.
    const proto = Element.prototype as unknown as {
      scrollIntoView?: (options?: ScrollIntoViewOptions) => void
    }
    const original = proto.scrollIntoView
    const scrolled = vi.fn()
    proto.scrollIntoView = scrolled
    try {
      const list = container.querySelector<HTMLElement>('.quick-connect__list')!
      // The person scrolled the list with the wheel: the selection is on row
      // 0, which is now above the visible box.
      list.scrollTop = 96

      // A query only that row still matches: the list re-derives, the
      // selection stays on index 0, and nothing may be scrolled.
      typeQuery(input(), 'shady')

      expect(container.querySelectorAll('.quick-connect__item')).toHaveLength(1)
      expect(scrolled).not.toHaveBeenCalled()
      expect(list.scrollTop).toBe(96)
    } finally {
      proto.scrollIntoView = original
    }
  })

  it.each(['replaced', 'removed', 'unchanged'])(
    'checks the selected remote session when the target is %s',
    async (change) => {
      const first = vi.fn()
      const replacement = vi.fn()
      const target = { id: 'pane-1', sessionId: 'session-a', title: 'Remote Host', run: first }
      let targets = [target]
      const ctrl = new QuickConnectController()
      const command = createRemoteReconnectCommand(() => targets)
      try {
        ctrl.mount(container, [
          new ActionsQuickConnectProvider(vi.fn(), vi.fn(), undefined, undefined, () => [
            { id: command.id, label: command.label, kind: 'command', drill: command, run: vi.fn() },
          ]),
        ])
        ctrl.showPalette()
        await vi.waitFor(() => expect(rowTexts().join(' ')).toContain('Reconnect remote helper'))
        typeQuery(input(), 'Reconnect remote helper')
        const enter = () =>
          input().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
        enter()
        await vi.waitFor(() => expect(rowTexts().join(' ')).toContain('Remote Host'))
        typeQuery(input(), 'Remote')
        if (change === 'replaced') {
          targets = [{ ...target, sessionId: 'session-b', run: replacement }]
        } else if (change === 'removed') {
          targets = []
        }
        enter()
        expect(replacement).not.toHaveBeenCalled()
        if (change === 'unchanged') {
          expect(first).toHaveBeenCalledOnce()
          await vi.waitFor(() => expect(container.querySelector('dialog')?.open).toBe(false))
        } else {
          expect(first).not.toHaveBeenCalled()
          expect(input().value).toBe('Remote')
          expect(container.querySelector('[role="alert"]')?.textContent ?? '').toContain(
            'Could not reconnect to the existing remote session.',
          )
        }
      } finally {
        ctrl.destroy()
      }
    },
  )

  it('does not wipe the typed filter or reload when a provider signal changes while open', async () => {
    const [remoteTargetsRevision, setRemoteTargetsRevision] = createSignal(0)
    const openSSH = vi.fn()
    const listProfiles = vi.fn().mockResolvedValue([
      {
        id: 'ssh:custom:c4-six-tabs:uuid',
        type: 'ssh' as const,
        name: 'C4 six tabs',
        options: { host: '127.0.0.1', user: 'e2e', port: 44599 },
      },
    ])
    const profileClient = {
      listProfiles,
      listGroups: vi.fn().mockResolvedValue([]),
      listSSHAliases: vi.fn().mockResolvedValue({ aliases: [], unavailable: null }),
    }
    const readRemoteTargets = (): QuickConnectItem[] => {
      remoteTargetsRevision()
      return []
    }
    const ctrl = new QuickConnectController()
    afterEach(() => ctrl.destroy())
    ctrl.mount(container, [
      new ActionsQuickConnectProvider(vi.fn(), vi.fn(), undefined, undefined, readRemoteTargets),
      new SSHQuickConnectProvider(profileClient as never, openSSH),
    ])
    ctrl.showPalette()
    await waitForItems()

    typeQuery(input(), 'C4 six tabs')
    expect(rowTexts()).toHaveLength(1)
    expect(rowTexts()[0]).toContain('C4 six tabs')

    // A background pane finishing open bumps the signal read by
    // ActionsQuickConnectProvider; the open palette must not reset its
    // filter or drop back to Loading… right before Enter.
    setRemoteTargetsRevision((n) => n + 1)

    expect(input().value).toBe('C4 six tabs')
    expect(listProfiles).toHaveBeenCalledTimes(1)

    input().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))
    expect(openSSH).toHaveBeenCalledOnce()
  })

  it('refuses a second remote helper reconnect while one is in progress and preserves palette, filter, and focus', async () => {
    let resolveA!: () => void
    const reconnectA = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveA = resolve
        }),
    )
    const reconnectB = vi.fn(() => Promise.resolve())
    let pending = false
    const isPending = () => pending
    const targets = [
      {
        id: 'pane-a',
        sessionId: 'session-a',
        title: 'Host Alpha',
        pending: isPending,
        run: () => {
          if (pending) return
          pending = true
          void reconnectA().finally(() => {
            pending = false
          })
        },
      },
      {
        id: 'pane-b',
        sessionId: 'session-b',
        title: 'Host Beta',
        pending: isPending,
        run: () => {
          if (pending) return
          pending = true
          void reconnectB().finally(() => {
            pending = false
          })
        },
      },
    ]
    const ctrl = new QuickConnectController()
    const command = createRemoteReconnectCommand(() => targets)
    try {
      ctrl.mount(container, [
        new ActionsQuickConnectProvider(vi.fn(), vi.fn(), undefined, undefined, () => [
          {
            id: command.id,
            label: command.label,
            detail: command.detail,
            kind: 'command',
            drill: command,
            run: vi.fn(),
          },
        ]),
      ])

      const enter = () =>
        input().dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true }))

      // Launch A first and hold it in flight.
      ctrl.showPalette()
      await vi.waitFor(() => expect(rowTexts().join(' ')).toContain('Reconnect remote helper'))
      typeQuery(input(), 'Reconnect remote helper')
      enter()
      await vi.waitFor(() => expect(rowTexts().join(' ')).toContain('Host Alpha'))
      typeQuery(input(), 'Alpha')
      enter()
      expect(reconnectA).toHaveBeenCalledOnce()
      expect(isPending()).toBe(true)
      await vi.waitFor(() => expect(container.querySelector('dialog')?.open).toBe(false))

      // While A is in flight, open Quick Connect and select B.
      ctrl.showPalette()
      await vi.waitFor(() => expect(rowTexts().join(' ')).toContain('Reconnect remote helper'))
      typeQuery(input(), 'Reconnect remote helper')
      enter()
      await vi.waitFor(() => expect(rowTexts().join(' ')).toContain('Host Beta'))
      typeQuery(input(), 'Beta')
      input().focus()
      enter()

      // Visible refusal, palette/filter/focus kept, B not launched.
      expect(reconnectB).not.toHaveBeenCalled()
      expect(container.querySelector('dialog')?.open).toBe(true)
      expect(input().value).toBe('Beta')
      await vi.waitFor(() => expect(document.activeElement).toBe(input()))
      expect(container.querySelector('[role="alert"]')?.textContent ?? '').toContain(
        'A remote helper reconnect is already in progress.',
      )

      // Finish A, then select B again -> launches B exactly once and closes.
      resolveA()
      await vi.waitFor(() => expect(isPending()).toBe(false))
      enter()
      expect(reconnectB).toHaveBeenCalledOnce()
      await vi.waitFor(() => expect(container.querySelector('dialog')?.open).toBe(false))
    } finally {
      ctrl.destroy()
    }
  })
})
