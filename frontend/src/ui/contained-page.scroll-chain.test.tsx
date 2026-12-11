// @vitest-environment jsdom
/**
 * The scroll contract of every CONTAINED settings page, guarded (nocx-rnz2j).
 *
 * The defect this file exists for (ALX-3565): `.ui-collection-view` grew and
 * could shrink, but it could not CLIP — and a contained page
 * (`.ui-page__contained { overflow: hidden }`) hands its child a bounded box
 * and nothing else. On `Settings → Connections` the collection view sat beside
 * `Remote footprint`; a `PageSection` keeps `min-height: auto`, so flexbox
 * cannot shrink it and instead collapses the collection view to 0px. The list
 * disappeared and the toolbar landed on top of the section's heading.
 * `.sr-root` on Secrets had the same hole from the other side:
 * `min-height: 60vh` and no `flex: 1 1 auto; min-height: 0`, so a list longer
 * than the window was clipped without a scroller.
 *
 * ── What keeps the class from coming back ──
 * Three gates, and this file is two of them (the third is the type, see
 * `settings-rail-pages.ts`):
 *  1. THE COUNT — a contained surface root and `.ui-page__contained` may hold
 *     exactly ONE in-flow child. The bug needed a second one: two children of
 *     a bounded box, one unshrinkable, is what collapses the other. This is
 *     asserted for every contained page, so a new `<PageSection>` or
 *     `<StatusCard>` next to the collection view fails here whatever it is
 *     called — the old check named one id, which guarded an element rather
 *     than the invariant.
 *  2. THE CHAIN — every link the DOM walk finds declares `flex-grow: 1` and
 *     `min-height: 0`, the view clips, the body owns the only `overflow-y`.
 *  3. THE SLOT — what sits below the list travels INSIDE the one scroller, and
 *     the populated case is proved with a populated fixture: an empty one would
 *     pass whether the rows rendered inside or not.
 *
 * ── Why the page list is READ, not remembered ──
 * The contract binds every page registered with `scrollMode: 'contained'`, not
 * the three that happen to exist today. The first test derives that set from
 * `settings.tsx`; adding a fourth contained page fails here until its surface
 * is brought under the same obligations.
 *
 * ── Why this test reads files from disk ──
 * jsdom computes no layout, so no DOM assertion here can go red when someone
 * drops `overflow: hidden`. `scroll-ownership.test.tsx` works around that by
 * injecting a hand-copied CSS string, which proves the invariant about the copy
 * rather than about the shipped rule. So this one reads the real stylesheets
 * the chain spans, the way `match-contrast.test.ts` already reads
 * `floating-panel.css` for the same reason.
 *
 * A real browser still owns the proof that the resolved layout scrolls; the e2e
 * suite is where that lives. This is the structural guard beneath it.
 */
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, cleanup, waitFor, within } from '@solidjs/testing-library'
import type { JSX } from 'solid-js'
import { Page } from './page'
import { ConnectionsView } from '../connections'
import { SecretsSection } from '../secrets'
import { SnippetsSection } from '../snippets/snippets-settings'
import { SnippetsStore, type Snippet } from '../snippets/snippets-store'
import { ProfileClient, type SSHProfile } from '../profiles'
import type { FootprintClient } from '../footprint-client'
import type { ShellFootprintStatusResult } from '../generated/shell.footprint.status'
import { createVaultState } from '../vault'
import type { VaultClient, InventoryEntry } from '../vault-client'
import { Dispatcher } from '../dispatcher'
import { fixedEndpoint } from '../endpoint'

const dirname =
  (import.meta as { dirname?: string }).dirname ?? resolve(new URL('.', import.meta.url).pathname)

/** `frontend/src` — this file lives one level down, in the kit. */
const SRC_ROOT = resolve(dirname, '..')

const src = (p: string): string => readFileSync(resolve(SRC_ROOT, p), 'utf8')

/** The stylesheets the chain spans: the page frame and every surface that
 *  registers `scrollMode: 'contained'`, plus the two kit components in it.
 *  Read from disk on purpose — see the file comment. */
const STYLESHEETS = [
  'styles/base.css',
  'styles/surfaces/connections.css',
  'styles/surfaces/secrets.css',
  'styles/components/snippets.css',
  'styles/components/collection-view.css',
  'styles/components/toolbar.css',
].map((p) => src(p))

type Rule = { selectors: string[]; body: string }

/** Top-level rules only. An at-rule block (`@media`) is skipped whole: a
 *  declaration that only holds at some viewport width does not hold. */
function topLevelRules(css: string): Rule[] {
  const rules: Rule[] = []
  const source = css.replace(/\/\*[\s\S]*?\*\//g, '')
  let depth = 0
  let head = ''
  let body = ''
  for (const ch of source) {
    if (ch === '{') {
      depth++
      if (depth === 1) {
        body = ''
        continue
      }
    } else if (ch === '}') {
      depth--
      if (depth === 0) {
        const selector = head.trim()
        if (!selector.startsWith('@')) {
          rules.push({ selectors: selector.split(',').map((s) => s.trim()), body })
        }
        head = ''
        continue
      }
    }
    if (depth === 0) head += ch
    else body += ch
  }
  return rules
}

const RULES: Rule[] = STYLESHEETS.flatMap(topLevelRules)

/** The value a shipped rule gives `property` for an element carrying
 *  `classes`, or null. Every matching class contributes, later rules winning,
 *  which is how the cascade resolves it in the browser. */
function shippedValue(classes: readonly string[], property: string): string | null {
  let found: string | null = null
  const pattern = new RegExp(`(?:^|;)\\s*${property}\\s*:\\s*([^;]+)`)
  for (const rule of RULES) {
    // A compound or descendant selector is not a rule about this element
    // alone; only a bare class selector is.
    if (!rule.selectors.some((s) => /^\.[\w-]+$/.test(s) && classes.includes(s.slice(1)))) continue
    const m = rule.body.match(pattern)
    if (m) found = m[1].trim()
  }
  return found
}

/** flex-grow, from either the `flex` shorthand or the longhand. `flex: 1 1 auto`
 *  and `flex: 1` both grow; `flex: 0 0 auto` does not. */
function flexGrow(classes: readonly string[]): string | null {
  const longhand = shippedValue(classes, 'flex-grow')
  if (longhand !== null) return longhand
  const shorthand = shippedValue(classes, 'flex')
  if (shorthand === null) return null
  return shorthand.trim().split(/\s+/)[0]
}

/** The LEFT edge of a rule's padding, from the shorthand or the longhand. */
function paddingLeft(classes: readonly string[]): string | null {
  const explicit = shippedValue(classes, 'padding-left')
  if (explicit !== null) return explicit
  const shorthand = shippedValue(classes, 'padding')
  if (shorthand === null) return null
  const parts = shorthand.trim().split(/\s+/)
  // 2 values are vertical/horizontal, 4 are top/right/bottom/left.
  return parts.length === 4 ? parts[3] : parts[1]
}

function identity(el: Element): string {
  return el.className || el.tagName.toLowerCase()
}

/** The children that take part in the flow. A `<dialog>` is out of it (the
 *  editor and the confirms mount there and are not flex items), so it is not
 *  counted; everything else is, because everything else competes for the
 *  bounded height. */
function flowChildren(el: Element): Element[] {
  return Array.from(el.children).filter((child) => child.tagName !== 'DIALOG')
}

// ── The pages under the contract ───────────────────────────────────────────

/** Every page `settings.tsx` registers with `scrollMode: 'contained'`, read
 *  from the source so a new one cannot slip in under a remembered list. Each
 *  page literal starts with `const <name>: SettingsPage = {`; the chunk runs
 *  to the next one, and the `id` in it names the page. */
function containedPageIds(): string[] {
  const chunks = src('settings.tsx').split(/const \w+: SettingsPage = \{/)
  const ids: string[] = []
  for (const chunk of chunks.slice(1)) {
    if (!chunk.includes("scrollMode: 'contained'")) continue
    const id = chunk.match(/\bid: '([a-z-]+)'/)?.[1]
    if (id) ids.push(id)
  }
  return ids.sort()
}

/** One connection is enough for the chain below: the body exists as soon as
 *  the surface renders — it holds the empty state too (nocx-rnz2j) — but a
 *  populated list is what the chain was broken by, so this fixture is the list
 *  the defect showed. */
const ONE_PROFILE: SSHProfile[] = [
  {
    id: 'ssh:p1',
    type: 'ssh',
    name: 'prod-web',
    options: {
      host: 'web.example.com',
      port: 22,
      user: 'deploy',
      keepaliveInterval: 0,
      readyTimeout: 0,
      agentForward: false,
      canBeJumpServer: false,
    },
  },
]

const ONE_SECRET: InventoryEntry = {
  id: 'secrow:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
  kind: 'password',
  name: 'SSH password for deploy',
  provider: 'system',
  ownerId: 'cred:prod-deploy',
  usedBy: 12,
  reachable: true,
}

const ONE_SNIPPET: Snippet = { id: 'snip-1', title: 'Deploy', body: 'make deploy' }

/** The number of hosts in the footprint fixture: more than a window shows, so
 *  the section is taller than the list above it — the shape that collapsed the
 *  collection view. */
const FOOTPRINT_HOSTS = 16

function destination(i: number): ShellFootprintStatusResult['destinations'][number] {
  return {
    identity: `deploy@host-${String(i + 1).padStart(2, '0')}.example.com:22`,
    generation: 'v10',
    path: '~/.nocx',
    protocolVersion: '1',
    scriptVersion: 'v72',
    lastObservedAt: '2026-12-02T01:33:00Z',
    removableProfileId: `ssh:p${i + 1}`,
  }
}

function helper(i: number): NonNullable<ShellFootprintStatusResult['helpers']>[number] {
  return {
    identity: `deploy@host-${String(i + 1).padStart(2, '0')}.example.com:22`,
    fingerprint: `SHA256:${'f'.repeat(8)}${i}`,
    path: `~/.nocx/helper/47-linux-amd64-${'a'.repeat(8)}${i}/`,
    hash: `${'b'.repeat(12)}${i}`,
    installedAt: '2026-12-10T14:20:00Z',
    removableProfileId: `ssh:p${i + 1}`,
  }
}

const DESTINATIONS = Array.from({ length: FOOTPRINT_HOSTS }, (_, i) => destination(i))
const REPLACED_HOSTS = [0, 1].map((i) => {
  const current = helper(i)
  const previous = {
    ...current,
    fingerprint: `SHA256:${'e'.repeat(8)}${i}`,
    path: `~/.nocx/helper/46-linux-amd64-${'c'.repeat(8)}${i}/`,
    hash: `${'d'.repeat(12)}${i}`,
    installedAt: '2026-12-09T14:20:00Z',
    removableProfileId: `ssh:previous-${i + 1}`,
  }
  return { current, previous }
})
const HELPERS = [
  ...Array.from({ length: FOOTPRINT_HOSTS }, (_, i) => helper(i)),
  ...REPLACED_HOSTS.map(({ previous }) => previous),
]
const FOOTPRINT_ROWS = new Set([...DESTINATIONS, ...HELPERS].map((entry) => entry.identity)).size

/** A ProfileClient whose calls never reach a socket. */
function mockProfileClient(profiles: SSHProfile[] = ONE_PROFILE): ProfileClient {
  const pc = new ProfileClient(new Dispatcher(fixedEndpoint(9876)))
  vi.spyOn(pc, 'listProfiles').mockResolvedValue(profiles)
  vi.spyOn(pc, 'listGroups').mockResolvedValue([])
  vi.spyOn(pc, 'sessionStatus').mockResolvedValue({ statuses: {} })
  vi.spyOn(pc, 'loadEffective').mockResolvedValue({ profiles: [] })
  return pc
}

/** The footprint client, present so the section renders in the slot — which is
 *  the placement this file proves. POPULATED on purpose: with empty arrays the
 *  assertions below would pass whether the rows landed inside the slot or
 *  beside it, and the acceptance case is a footprint longer than the window. */
function mockFootprintClient(): FootprintClient {
  return {
    status: () =>
      Promise.resolve({
        destinations: DESTINATIONS,
        helpers: HELPERS,
      } as unknown as ShellFootprintStatusResult),
  } as unknown as FootprintClient
}

/** An unsealed vault with one secret: the collection body exists as soon as
 *  the list has something to scroll. */
function mockVaultClient(): VaultClient {
  return {
    status: () =>
      Promise.resolve({
        state: 'unsealed' as const,
        hasPassphrase: true,
        autoSealMinutes: 0,
        providers: [],
        defaultProvider: null,
      }),
    inventory: () => Promise.resolve({ entries: [ONE_SECRET] }),
  } as unknown as VaultClient
}

/** A snippets store over one snippet — the same shape the palette holds.
 *  The writes are present because the store type is the real one, and unused
 *  because the scroll chain never writes. */
function mockSnippetsStore(): SnippetsStore {
  return new SnippetsStore({
    list: () => Promise.resolve({ snippets: [ONE_SNIPPET] }),
    create: () => Promise.resolve(ONE_SNIPPET),
    update: () => Promise.resolve(ONE_SNIPPET),
    remove: () => Promise.resolve({ id: ONE_SNIPPET.id }),
    reorder: () => Promise.resolve({ snippets: [ONE_SNIPPET] }),
  })
}

/** How each contained page is mounted, and the class its surface root draws.
 *  The mapping is the test's own knowledge of the surfaces; the page LIST is
 *  read from `settings.tsx`, so a page with no entry here fails.
 *
 *  `mount` is async because the surface reads its data on mount and the
 *  collection body exists only once it has: the vault's status is refreshed
 *  before the section mounts, the way `secrets.test.tsx` does it, so the
 *  effect that loads the inventory has something to see. */
interface Surface {
  root: string
  mount: () => Promise<JSX.Element>
}

const SURFACES: Record<string, Surface> = {
  connections: {
    root: 'cm-root',
    mount: () =>
      Promise.resolve(
        <ConnectionsView client={mockProfileClient()} footprintClient={mockFootprintClient()} />,
      ),
  },
  secrets: {
    root: 'sr-root',
    mount: async () => {
      const client = mockVaultClient()
      const controller = createVaultState(client)
      await controller.refresh()
      return <SecretsSection vaultClient={client} vaultController={controller} />
    },
  },
  snippets: {
    root: 'sn-root',
    mount: async () => {
      const store = mockSnippetsStore()
      await store.refresh()
      return <SnippetsSection store={store} />
    },
  },
}

/** The page as Settings mounts it: a real `Page scrollMode="contained"` with
 *  the surface inside. Resolves once the body exists, which is when the scroll
 *  owner does. */
async function renderPage(surface: JSX.Element, id: string): Promise<HTMLElement> {
  const { container } = render(() => (
    <Page title={id} scrollMode="contained">
      {surface}
    </Page>
  ))
  await waitFor(() => expect(container.querySelector('.ui-collection-view__body')).not.toBeNull())
  return container
}

async function renderContainedPage(id: string): Promise<HTMLElement> {
  return renderPage(await SURFACES[id].mount(), id)
}

describe('the set of contained settings pages', () => {
  it('is discovered from settings.tsx and every one is brought under the contract', () => {
    const ids = containedPageIds()
    // If this assertion is what failed, a page was added or removed: bring its
    // surface into SURFACES and make it pass the chain below, or take it out
    // of `scrollMode: 'contained'`. Do not edit this list alone.
    expect(ids).toEqual(['connections', 'secrets', 'snippets'])
    expect(Object.keys(SURFACES).sort()).toEqual(ids)
  })
})

describe.each([['connections'], ['secrets'], ['snippets']])('the %s page scroll chain', (id) => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('holds exactly one in-flow child in its root and in the contained page', async () => {
    const container = await renderContainedPage(id)
    const contained = container.querySelector('.ui-page__contained')!
    const surface = container.querySelector(`.${SURFACES[id].root}`)!

    // The invariant the 0px collapse needed two children to break. A
    // `<PageSection>`, a `<StatusCard>`, a stray wrapper — whatever it is
    // called, a second flow child of the surface root or of the bounded box
    // fails here. `<dialog>` is excluded: it is out of the flow by definition.
    expect(flowChildren(contained).map(identity)).toEqual([SURFACES[id].root])
    expect(flowChildren(surface).map(identity)).toEqual(['ui-collection-view'])
  })

  it('every element between the page root and the scroll owner grows and may shrink', async () => {
    const container = await renderContainedPage(id)
    const owner = container.querySelector<HTMLElement>('.ui-collection-view__body')!
    const root = container.querySelector<HTMLElement>('.ui-page')!

    const chain: HTMLElement[] = []
    for (let el = owner.parentElement; el && el !== root.parentElement; el = el.parentElement) {
      chain.push(el)
    }
    expect(chain.map(identity)).toContain(SURFACES[id].root)
    expect(chain.map(identity)).toContain('ui-collection-view')
    expect(chain.map(identity)).toContain('ui-page__contained')

    const broken = chain
      .map((el) => {
        const classes = Array.from(el.classList)
        return { el, grow: flexGrow(classes), minHeight: shippedValue(classes, 'min-height') }
      })
      .filter((link) => link.grow !== '1' || link.minHeight !== '0')
      .map(
        (link) => `${identity(link.el)} (flex-grow: ${link.grow}, min-height: ${link.minHeight})`,
      )

    expect(broken).toEqual([])
  })

  it('the collection view clips, so its toolbar cannot leave the component', async () => {
    const container = await renderContainedPage(id)
    const view = container.querySelector<HTMLElement>('.ui-collection-view')!
    const classes = Array.from(view.classList)

    expect(flexGrow(classes)).toBe('1')
    expect(shippedValue(classes, 'min-height')).toBe('0')
    // The defect: without this the toolbar overflows a collapsed box and
    // paints itself over whatever comes after the list.
    expect(shippedValue(classes, 'overflow')).toBe('hidden')
  })

  it('the body owns exactly one vertical scroller', async () => {
    const container = await renderContainedPage(id)
    const owner = container.querySelector<HTMLElement>('.ui-collection-view__body')!

    // One body, never two: a second scroller is a second thing to keep in
    // step, and the one that is not noticed is the one that clips.
    expect(container.querySelectorAll('.ui-collection-view__body')).toHaveLength(1)
    const classes = Array.from(owner.classList)

    expect(flexGrow(classes)).toBe('1')
    // Not min-height: 0 — overflow that is not `visible` already zeroes a flex
    // item's automatic minimum size, and this declaration is what does it.
    expect(shippedValue(classes, 'overflow-y')).toBe('auto')
  })

  it('the contained page area keeps the flex chain out of the surface below it', () => {
    // base.css calls this boundary load-bearing: without it the chain reaches
    // into the child, which re-expands to content height and never bounds.
    expect(shippedValue(['ui-page__contained'], 'overflow')).toBe('hidden')
  })
})

describe('the toolbar', () => {
  it('paints its own opaque background, so it never shows the content behind it', () => {
    // The connections surface used to own this background, which is why the
    // same component looked different on the next page that used it.
    expect(shippedValue(['ui-toolbar'], 'background')).toBe('var(--color-canvas)')
    // And it stays above the body it heads when both scroll.
    expect(shippedValue(['ui-toolbar'], 'position')).toBe('relative')
    expect(shippedValue(['ui-toolbar'], 'z-index')).toBe('1')
  })

  it('keeps its height in any flex column, not only inside a collection view', () => {
    // The kit's own declaration, on the component, so the next parent does not
    // have to remember it — `flex-shrink: 1` is the default and it squeezes
    // the bar once the body overflows.
    expect(shippedValue(['ui-toolbar'], 'flex')).toBe('0 0 auto')

    // And the caller does not redeclare it: one owner, or the two agree here
    // and disagree the first time either changes (AGENTS.md, "Look for the
    // existing answer").
    const collectionCss = src('styles/components/collection-view.css').replace(
      /\/\*[\s\S]*?\*\//g,
      '',
    )
    expect(collectionCss).not.toMatch(/\.ui-collection-view\s*>\s*\.ui-toolbar/)
  })
})

describe('what sits below the list', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('renders every footprint row inside the one scroller, not beside it', async () => {
    const container = await renderContainedPage('connections')
    const body = container.querySelector('.ui-collection-view__body')!

    const slot = body.querySelector<HTMLElement>(':scope > .ui-collection-view__after')
    expect(slot).not.toBeNull()
    expect(slot!.querySelector('#remote-footprint')).not.toBeNull()

    // Keep enough addresses to exercise the populated slot. Each address has
    // one row, with a separate action for each observed machine in its details.
    expect(FOOTPRINT_ROWS).toBeGreaterThanOrEqual(15)
    expect(slot!.querySelectorAll('#remote-footprint .ui-record-row')).toHaveLength(FOOTPRINT_ROWS)
    const footprint = within(slot!.querySelector<HTMLElement>('#remote-footprint')!)
    for (const { current, previous } of REPLACED_HOSTS) {
      const disclosure = footprint.getByRole('button', { name: current.identity })
      const row = within(disclosure.closest<HTMLElement>('.ui-record-row')!)
      disclosure.click()
      await waitFor(() => {
        for (const machine of [current, previous]) {
          expect(
            row.getByRole('button', {
              name: `Uninstall helper for SSH host key ${machine.fingerprint}`,
            }),
          ).toBeTruthy()
        }
      })
    }

    // And the section is not a sibling of the collection view, by id or by
    // position: the count above is the general form of this, and this is the
    // specific one the defect shipped as.
    const surface = container.querySelector('.cm-root')!
    expect(surface.querySelector(':scope > #remote-footprint')).toBeNull()
    expect(flowChildren(surface).map(identity)).toEqual(['ui-collection-view'])
  })

  it('keeps the empty state and a populated footprint in the same body', async () => {
    // 0 connections + a footprint taller than the window: the acceptance case
    // the defect hid. Both must live in ONE body — the component used to
    // render the empty state beside the body, which put the footprint outside
    // the scroller entirely.
    const container = await renderPage(
      <ConnectionsView client={mockProfileClient([])} footprintClient={mockFootprintClient()} />,
      'connections',
    )
    const body = container.querySelector('.ui-collection-view__body')!

    expect(container.querySelectorAll('.ui-collection-view__body')).toHaveLength(1)
    // The empty state is the body's own child, above the slot.
    expect(body.querySelector(':scope > .ui-empty-state')?.textContent).toContain(
      'No connections yet',
    )
    expect(
      body.querySelector(':scope > .ui-collection-view__after #remote-footprint'),
    ).not.toBeNull()
    expect(
      body.querySelectorAll(':scope > .ui-collection-view__after #remote-footprint .ui-record-row'),
    ).toHaveLength(FOOTPRINT_ROWS)
    // No connection list at all: the empty state replaces it and the slot
    // stays below it, in the same scroller.
    expect(body.querySelector('[role="list"][aria-label="Connection list"]')).toBeNull()
  })

  it('the below-the-list slot is separated by the kit gutter, not by the surface', () => {
    // margin-top spaces it from the rows, padding gives it the same text
    // axis as the toolbar and the rows, and the border is the one separator
    // the kit draws between the list and what answers for it.
    expect(shippedValue(['ui-collection-view__after'], 'margin-top')).toBe('var(--space-6)')
    expect(shippedValue(['ui-collection-view__after'], 'border-top')).toBe(
      '1px solid var(--color-divider)',
    )
    expect(paddingLeft(['ui-collection-view__after'])).toBe('var(--space-6)')
    expect(shippedValue(['ui-collection-view__after'], 'max-width')).toBe('72rem')
  })
})

describe('group headings in the connections list', () => {
  it('sit on the same text axis as the toolbar and the rows', () => {
    // 12px against the toolbar's 24px was what made a group heading look
    // like a different list's.
    expect(paddingLeft(['cm-group-header'])).toBe('var(--space-6)')
    expect(paddingLeft(['cm-group-empty'])).toBe('var(--space-6)')
  })
})

describe('the settings rail', () => {
  it('keeps its last item clear of the pet layer', () => {
    expect(shippedValue(['ui-page__rail'], 'padding-bottom')).toBe('var(--space-8)')
  })
})
