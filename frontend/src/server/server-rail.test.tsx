// @vitest-environment jsdom
/**
 * ServerRail — the right rail's server group as a person uses it
 * (nocx-zs789).
 *
 * Every test drives the surface a user reaches: the rail button, the pin in
 * the launcher, the context menu, the customization dialog. The arrangement is
 * held in a signal by the test because that is the document's role in the
 * product: the component reports a change and draws whatever it is handed
 * back, so a "save" here is the signal taking the new value — which is also
 * what a restart looks like.
 */
import { cleanup, fireEvent, render } from '@solidjs/testing-library'
import { createSignal } from 'solid-js'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mountSidebar, type SidebarHandle, type SidebarViewDescriptor } from '../sidebar'
import { clearStack } from '../ui/overlay/stack'
import { LayersIcon, ServerIcon } from '../ui/icons'
import type { RailModule } from './rail-layout'
import type { ServerModule } from './modules'
import { ActivityRail } from '../ui/activity-rail'
import { createServerRail, ServerRailOverlays, mountServerRail } from './server-rail'

afterEach(() => {
  cleanup()
  clearStack()
  handle?.destroy()
  handle = null
  // The overlays of a sidebar-rooted mount are their own roots, which
  // `cleanup()` cannot see — a dialog left open in one of them answers
  // `dialog[open]` for the NEXT test.
  for (const dispose of railDisposers.splice(0)) dispose()
})

const MODULES: ServerModule[] = [
  {
    id: 'services',
    title: () => 'Services',
    summary: () => 'Services running on this host',
    icon: LayersIcon,
  },
  {
    id: 'logs',
    title: () => 'Logs',
    summary: () => 'The host journal',
    icon: ServerIcon,
  },
  {
    id: 'docker',
    title: () => 'Docker',
    summary: () => 'Containers on this host',
    icon: ServerIcon,
  },
]

function rail(): HTMLElement | null {
  return document.querySelector('[data-server-rail]')
}

function hub(): HTMLButtonElement {
  return document.querySelector('[data-server-hub]') as HTMLButtonElement
}

function pinnedButton(id: string): HTMLButtonElement | null {
  return document.querySelector(`[data-server-module="${id}"]`)
}

function launcher(): HTMLElement | null {
  return document.querySelector('[data-testid="server-launcher"]')
}

function pinButton(id: string): HTMLButtonElement {
  return document.querySelector(`[data-module-pin="${id}"]`) as HTMLButtonElement
}

function customization(): HTMLDialogElement {
  return document.querySelector('dialog[open]') as HTMLDialogElement
}

const FILES_VIEW: SidebarViewDescriptor = {
  id: 'files',
  title: () => 'Files',
  icon: ServerIcon,
  view: () => <div>files</div>,
  order: 0,
}

/** `mountSidebar` owns its own root and `cleanup()` does not undo it: without
 *  this, a test finds the PREVIOUS test's bar by `document.querySelector` and
 *  drives a tree whose owners were destroyed. */
let handle: SidebarHandle | null = null

/** The overlays roots a sidebar-mounted rail opened; `cleanup()` cannot see a
 *  plain `render()` root, so the file disposes them itself. */
const railDisposers: Array<() => void> = []

/**
 * The rail as the activity bar mounts it: the sidebar's own root in a bar,
 * plus the surface's overlays in a host of their own — the shape the
 * composition root builds (nocx-e6kmg.2).
 */
function mountInBar(): {
  bar: HTMLElement
  toolbar: HTMLElement
  overlaysHost: HTMLElement
} {
  const bar = document.createElement('div')
  bar.id = 'activitybar'
  const panel = document.createElement('div')
  panel.id = 'sidebar'
  const overlaysHost = document.createElement('div')
  document.body.append(bar, panel, overlaysHost)
  const [layout, setLayout] = createSignal<readonly RailModule[]>([])
  // The overlays are mounted into their OWN host, exactly as the composition
  // root does — the rail's buttons come through the sidebar as data, and
  // nothing of the surface's markup sits in the bar.
  const serverRail = mountServerRail(overlaysHost, {
    layout,
    modules: MODULES,
    activeMachine: () => 'deploy@prod-eu-1',
    onOpenConnections: () => undefined,
    onLayoutChange: setLayout,
  })
  railDisposers.push(serverRail.dispose)
  handle = mountSidebar(
    bar,
    panel,
    [FILES_VIEW],
    [],
    null,
    undefined,
    undefined,
    undefined,
    undefined,
    serverRail.groups,
  )
  const toolbar = bar.querySelector('[role="toolbar"]') as HTMLElement
  return { bar, toolbar, overlaysHost }
}

/** Mount the rail over one document-shaped signal.
 *
 *  The product mounts the group's two halves separately (nocx-e6kmg.2): the
 *  BUTTONS are data the kit's rail owner draws, and the launcher/menu/dialog
 *  are portalled overlays in a host of their own. This helper does the same
 *  thing, so a test drives the shape the composition root builds.
 */
function mount(initial: readonly RailModule[] = [], machine: string | null = 'deploy@prod-eu-1') {
  const [layout, setLayout] = createSignal<readonly RailModule[]>(initial)
  const [host, setHost] = createSignal<string | null>(machine)
  const onOpenConnections = vi.fn()
  const changes: (readonly RailModule[])[] = []
  let controller: ReturnType<typeof createServerRail> | null = null
  render(() => {
    controller = createServerRail({
      layout,
      modules: MODULES,
      activeMachine: () => host(),
      onOpenConnections,
      onLayoutChange: (next) => {
        changes.push(next)
        setLayout(next)
      },
    })
    return (
      <>
        <ActivityRail
          label="Activity bar"
          top={controller.groups()}
          bottom={[
            {
              id: 'actions',
              label: 'Actions',
              buttons: [
                {
                  id: 'settings',
                  title: 'Settings',
                  icon: ServerIcon,
                  onClick: () => undefined,
                },
              ],
            },
          ]}
        />
        <ServerRailOverlays controller={controller} />
      </>
    )
  })
  return {
    layout,
    setLayout,
    setHost,
    onOpenConnections,
    changes,
    controller: () => controller,
  }
}

describe('the default rail', () => {
  it('holds one Server button and no module button until something is pinned', () => {
    mount()
    expect(rail()).not.toBeNull()
    expect(hub()).not.toBeNull()
    expect(rail()!.querySelectorAll('[data-server-module]')).toHaveLength(0)
    // And it is the whole server group: the side-panel views are the bar's,
    // not this component's, so nothing else may appear here.
    expect(rail()!.querySelectorAll('button')).toHaveLength(1)
  })

  it('does not put a rail indicator on the group — a module is a tab launcher', () => {
    mount()
    expect(hub().getAttribute('data-rail-indicator')).toBeNull()
  })

  it('draws a stored arrangement on mount, which is what a restart is', () => {
    // The document says `logs` was pinned out. Nothing here remembers that
    // between mounts; the second mount sees only the stored value.
    const first = mount([{ id: 'logs', placement: 'rail' }])
    expect(pinnedButton('logs')).not.toBeNull()
    first.setLayout([{ id: 'logs', placement: 'rail' }])
    cleanup()
    mount([{ id: 'logs', placement: 'rail' }])
    expect(pinnedButton('logs')).not.toBeNull()
    expect(pinnedButton('services')).toBeNull()
  })
})

describe('the launcher', () => {
  it('lists the modules of the active host when Server is activated', () => {
    mount()
    fireEvent.click(hub())
    expect(launcher()).not.toBeNull()
    expect(document.querySelector('[data-server-host="deploy@prod-eu-1"]')).not.toBeNull()
    expect(
      [...document.querySelectorAll('[data-module-row]')].map((r) =>
        r.getAttribute('data-module-row'),
      ),
    ).toEqual(['services', 'logs', 'docker'])
  })

  it('pins a module out with one click, and the button appears immediately', () => {
    const { layout, changes } = mount()
    fireEvent.click(hub())
    fireEvent.click(pinButton('services'))
    expect(pinnedButton('services')).not.toBeNull()
    expect(pinButton('services').getAttribute('aria-pressed')).toBe('true')
    // The change is written whole: the resolved list, so a module this build
    // added after the arrangement is kept rather than dropped.
    expect(changes[changes.length - 1]).toEqual([
      { id: 'services', placement: 'rail' },
      { id: 'logs', placement: 'menu' },
      { id: 'docker', placement: 'menu' },
    ])
    expect(layout().find((entry) => entry.id === 'services')?.placement).toBe('rail')
    // Pinning from the list does not close the launcher: a person pins two
    // modules without reopening it for the second.
    expect(launcher()).not.toBeNull()
  })

  it('unpins with the same control, and the button leaves the rail', () => {
    mount([{ id: 'services', placement: 'rail' }])
    fireEvent.click(hub())
    fireEvent.click(pinButton('services'))
    expect(pinnedButton('services')).toBeNull()
    expect(pinButton('services').getAttribute('aria-pressed')).toBe('false')
  })

  it('explains the state without an SSH host and offers the way to connect', () => {
    const { onOpenConnections } = mount([], null)
    fireEvent.click(hub())
    expect(launcher()!.textContent).toContain('No active SSH connection')
    const connect = [...launcher()!.querySelectorAll('button')].find((b) =>
      b.textContent?.includes('Open connections'),
    )
    expect(connect).toBeDefined()
    fireEvent.click(connect!)
    expect(onOpenConnections).toHaveBeenCalledTimes(1)
    expect(launcher()).toBeNull()
  })

  it('offers the way back when every module is hidden', () => {
    mount(
      [
        { id: 'services', placement: 'hidden' },
        { id: 'logs', placement: 'hidden' },
        { id: 'docker', placement: 'hidden' },
      ],
      'deploy@prod-eu-1',
    )
    fireEvent.click(hub())
    expect(launcher()!.textContent).toContain('All server modules are hidden')
    // The footer's way into the dialog is present whatever the body says —
    // hiding everything must never lock the person out of the rail.
    expect(launcher()!.querySelector('.ui-popover__footer')!.textContent).toContain(
      'Customize rail…',
    )
  })
  it("resets to the document's untouched state, and the row stops offering it", () => {
    const { layout } = mount([{ id: 'services', placement: 'rail' }])
    fireEvent.contextMenu(hub())
    const reset = [...document.querySelectorAll('[role="menuitem"]')].find((item) =>
      item.textContent?.includes('Reset to default'),
    )
    expect(reset).toBeDefined()
    fireEvent.click(reset!)
    // Empty IS the default — writing the catalogue out would store an
    // arrangement that merely equals it, and every surface that asks "has
    // this person arranged anything?" would answer yes forever.
    expect(layout()).toEqual([])
    expect(pinnedButton('services')).toBeNull()
    fireEvent.contextMenu(hub())
    expect(
      [...document.querySelectorAll('[role="menuitem"]')].some((item) =>
        item.textContent?.includes('Reset to default'),
      ),
    ).toBe(false)
  })
})

describe('a pinned button', () => {
  it('opens the launcher at itself and can be reordered from its menu', () => {
    mount([
      { id: 'services', placement: 'rail' },
      { id: 'logs', placement: 'rail' },
    ])
    fireEvent.click(pinnedButton('logs')!)
    expect(launcher()).not.toBeNull()

    // Move it up. jsdom reports a zero-size box, so the menu is placed at the
    // clamp's corner; the action is what this asserts, not the geometry.
    fireEvent.contextMenu(pinnedButton('logs')!)
    const moveUp = [...document.querySelectorAll('[role="menuitem"]')].find((item) =>
      item.textContent?.includes('Move up'),
    )
    expect(moveUp).toBeDefined()
    fireEvent.click(moveUp!)
    expect(
      document.querySelectorAll('[data-server-module]')[0].getAttribute('data-server-module'),
    ).toBe('logs')
  })

  it('carries the actions that remove it from the rail and hide it', () => {
    const { layout } = mount([{ id: 'services', placement: 'rail' }])
    fireEvent.contextMenu(pinnedButton('services')!)
    const labels = [...document.querySelectorAll('[role="menuitem"]')].map((i) => i.textContent)
    expect(labels).toEqual(['Remove from rail', 'Hide module', 'Customize rail…'])
    const hide = [...document.querySelectorAll('[role="menuitem"]')].find((i) =>
      i.textContent?.includes('Hide module'),
    )!
    fireEvent.click(hide)
    expect(pinnedButton('services')).toBeNull()
    expect(layout().find((entry) => entry.id === 'services')?.placement).toBe('hidden')
  })
})

describe('the customization dialog', () => {
  // THE DIALOG IS PORTALED, and this is the test that says why. The rail is
  // mounted inside the activity bar, which is one `role="toolbar"` with a
  // single roving tabindex stop and a keydown handler that acts on whichever
  // button holds it. A dialog left in that subtree puts its own buttons —
  // present in the DOM even while closed — into the same walk, and its
  // Enter/Space bubbles into the bar's handler, so "Save" would click a rail
  // button instead (nocx-zs789).
  it('is mounted outside the toolbar it lives in', () => {
    const { bar, overlaysHost } = mountInBar()
    const toolbar = bar.querySelector('[role="toolbar"]') as HTMLElement
    // The bar's keyboard walk is its buttons and nothing else: the action
    // slot plus the Server launcher, before and after the dialog opens.
    expect(toolbar.querySelectorAll('button')).toHaveLength(2)
    expect(overlaysHost.closest('[role="toolbar"]')).toBeNull()

    fireEvent.click(hub())
    const customize = [...launcher()!.querySelectorAll('button')].find((b) =>
      b.textContent?.includes('Customize rail…'),
    )!
    fireEvent.click(customize)

    const dialog = customization()
    expect(dialog).not.toBeNull()
    expect(dialog.closest('[role="toolbar"]')).toBeNull()
    expect(toolbar.querySelectorAll('button')).toHaveLength(2)
  })

  it('changes a module to Hidden and saves it', () => {
    const { layout } = mount()
    fireEvent.click(hub())
    const customize = [...launcher()!.querySelectorAll('button')].find((b) =>
      b.textContent?.includes('Customize rail…'),
    )!
    fireEvent.click(customize)
    const dialog = customization()
    expect(dialog).not.toBeNull()

    const row = dialog.querySelector('[data-customize-row="logs"]')!
    const hidden = [...row.querySelectorAll('[role="radio"]')].find(
      (b) => b.textContent === 'Hidden',
    )!
    fireEvent.click(hidden)
    const save = [...dialog.querySelectorAll('button')].find((b) => b.textContent === 'Save')!
    fireEvent.click(save)

    expect(layout().find((entry) => entry.id === 'logs')?.placement).toBe('hidden')
    // And the list behind it no longer offers the module.
    fireEvent.click(hub())
    expect(document.querySelector('[data-module-row="logs"]')).toBeNull()
  })

  it('reorders with the keyboard-accessible controls as well as by drag', () => {
    const { layout } = mount()
    fireEvent.click(hub())
    fireEvent.click(
      [...launcher()!.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('Customize rail…'),
      )!,
    )
    const dialog = customization()
    fireEvent.click(dialog.querySelector('[data-module-down="services"]')!)
    expect(
      [...dialog.querySelectorAll('[data-customize-row]')].map((r) =>
        r.getAttribute('data-customize-row'),
      ),
    ).toEqual(['logs', 'services', 'docker'])
    fireEvent.click([...dialog.querySelectorAll('button')].find((b) => b.textContent === 'Save')!)
    expect(layout().map((entry) => entry.id)).toEqual(['logs', 'services', 'docker'])
  })

  it('resets the draft to the default, and Cancel keeps the stored arrangement', () => {
    mount([{ id: 'services', placement: 'rail' }])
    fireEvent.click(hub())
    fireEvent.click(
      [...launcher()!.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('Customize rail…'),
      )!,
    )
    const dialog = customization()
    fireEvent.click(
      [...dialog.querySelectorAll('button')].find((b) => b.textContent === 'Reset to default')!,
    )
    expect(
      dialog.querySelector(
        '[data-customize-row="services"] .ui-segmented-control [aria-checked="true"]',
      )?.textContent,
    ).toBe('In the menu')
    fireEvent.click([...dialog.querySelectorAll('button')].find((b) => b.textContent === 'Cancel')!)
    // The rail still draws the stored arrangement; Cancel is not a save.
    expect(pinnedButton('services')).not.toBeNull()
  })

  it('says when every module is hidden, so nobody hides their way out of the rail', () => {
    mount()
    fireEvent.click(hub())
    fireEvent.click(
      [...launcher()!.querySelectorAll('button')].find((b) =>
        b.textContent?.includes('Customize rail…'),
      )!,
    )
    const dialog = customization()
    for (const id of ['services', 'logs', 'docker']) {
      const row = dialog.querySelector(`[data-customize-row="${id}"]`)!
      fireEvent.click(
        [...row.querySelectorAll('[role="radio"]')].find((b) => b.textContent === 'Hidden')!,
      )
    }
    expect(dialog.textContent).toContain('Every module is hidden')
  })
})

/**
 * The rail as the ACTIVITY BAR mounts it: inside `[role="toolbar"]`, which owns
 * a roving tabindex over every button it contains.
 *
 * This is the review's blocking finding (nocx-zs789). The group is a component
 * in the bar, so anything it renders in the tree is inside that walk — and the
 * customization dialog, unlike `Popover` and `ContextMenu`, does not portal
 * itself. Two regressions came of it: the CLOSED dialog's four buttons were
 * swept into the arrow-key walk past the Server button, and the OPEN dialog's
 * Enter/Space bubbled to the bar's handler, which clicked a rail button instead
 * of the control the person had focused.
 */
describe('the right rail inside the activity bar', () => {
  afterEach(() => {
    handle?.destroy()
    handle = null
    document.body.replaceChildren()
  })

  it('keeps the closed dialog out of the toolbar, so the walk skips it', () => {
    const { bar, toolbar } = mountInBar()
    // Rendered (it is how the kit opens instantly), but not in the bar's tree.
    expect(document.querySelector('dialog')).not.toBeNull()
    expect(toolbar.querySelector('dialog')).toBeNull()
    // Two stops and no more: the view, and the Server button.
    expect([...toolbar.querySelectorAll('button')]).toHaveLength(2)

    // The walk from the Server button comes back to the view, not into a
    // hidden dialog's controls.
    const viewButton = bar.querySelector<HTMLElement>('button[data-view="files"]')!
    const server = bar.querySelector<HTMLElement>('[data-server-hub]')!
    fireEvent.keyDown(toolbar, { key: 'ArrowDown' })
    expect(document.activeElement).toBe(server)
    fireEvent.keyDown(toolbar, { key: 'ArrowDown' })
    expect(document.activeElement).toBe(viewButton)
  })

  it('lets the open dialog keep its own keys', () => {
    const { bar } = mountInBar()
    fireEvent.click(bar.querySelector('[data-server-hub]')!)
    fireEvent.click(
      [...document.querySelectorAll('[data-testid="server-launcher"] button')].find((b) =>
        b.textContent?.includes('Customize rail…'),
      )!,
    )
    const dialog = customization()
    expect(dialog.closest('[role="toolbar"]')).toBeNull()

    const save = [...dialog.querySelectorAll('button')].find((b) => b.textContent === 'Save')!
    save.focus()

    // Arrow keys belong to the dialog while it is open — the toolbar's walk
    // used to take them from the segmented controls and the footer.
    fireEvent.keyDown(save, { key: 'ArrowDown' })
    expect(document.activeElement).toBe(save)
    fireEvent.keyDown(save, { key: 'ArrowLeft' })
    expect(document.activeElement).toBe(save)

    // And Enter is the dialog's: nothing above it may preventDefault and click
    // a rail button instead of the focused control.
    const enter = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })
    save.dispatchEvent(enter)
    expect(enter.defaultPrevented).toBe(false)
  })
})
