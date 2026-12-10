// @vitest-environment jsdom
/**
 * The scroll contract of every CONTAINED settings page, guarded (nocx-rnz2j).
 *
 * The defect this file exists for (ALX-3565): `.ui-collection-view` grew and
 * could shrink, but it could not CLIP — and a contained page
 * (`.ui-page__contained { overflow: hidden }`) hands its child a bounded box
 * and nothing else. On `Settings → Connections` the collection view sits
 * beside `Remote footprint`; a `PageSection` keeps `min-height: auto`, so
 * flexbox cannot shrink it and instead collapses the collection view to 0px.
 * The list disappears and the toolbar — painting no background of its own —
 * lands on top of the section's heading. `.sr-root` on Secrets had the same
 * hole from the other side: `min-height: 60vh` and no `flex: 1 1 auto;
 * min-height: 0`, so a list longer than the window was clipped without a
 * scroller.
 *
 * ── Why the page list is READ, not remembered ──
 * The contract binds every page registered with `scrollMode: 'contained'`,
 * not the three that happen to exist today. The first test derives that set
 * from `settings.tsx`; adding a fourth contained page fails here until its
 * surface is brought under the same obligations. A remembered list would let
 * it in silently, which is exactly how the first two were missed.
 *
 * ── Why this test reads files from disk ──
 * jsdom computes no layout, so no DOM assertion here can go red when someone
 * drops `overflow: hidden`. `ui/scroll-ownership.test.tsx` works around that
 * by injecting a hand-copied CSS string, which proves the invariant about the
 * copy rather than about the shipped rule. So this one reads the real
 * stylesheets the chain spans, the way `ui/match-contrast.test.ts` already
 * reads `floating-panel.css` for the same reason.
 *
 * ── The three halves ──
 *  1. The CSS half requires every link the DOM walk finds to declare, in the
 *     shipped stylesheet, that it grows (`flex-grow: 1`) and that its
 *     automatic minimum size is not its content (`min-height: 0`), and
 *     requires the collection view to clip its toolbar.
 *  2. The DOM half renders each contained surface inside a real
 *     `Page scrollMode="contained"` and WALKS from the scroll owner up to the
 *     page root. The chain is discovered, not asserted from memory, so an
 *     inserted wrapper inherits the obligations.
 *  3. The slot half proves that what sits below the list travels INSIDE the
 *     one scroller — a sibling is what fell out of the collapsed box.
 *
 * A real browser still owns the proof that the resolved layout scrolls; the
 * e2e suite is where that lives. This is the structural guard beneath it.
 */
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, cleanup, waitFor } from '@solidjs/testing-library'
import { Page } from './ui/page'
import { ConnectionsView } from './connections'
import { SecretsSection } from './secrets'
import { SnippetsSection } from './snippets/snippets-settings'
import { SnippetsStore, type Snippet } from './snippets/snippets-store'
import { ProfileClient, type SSHProfile } from './profiles'
import type { FootprintClient } from './footprint-client'
import type { ShellFootprintStatusResult } from './generated/shell.footprint.status'
import { createVaultState } from './vault'
import type { VaultClient, InventoryEntry } from './vault-client'
import { Dispatcher } from './dispatcher'
import { fixedEndpoint } from './endpoint'

const dirname =
  (import.meta as { dirname?: string }).dirname ?? resolve(new URL('.', import.meta.url).pathname)

const src = (p: string): string => readFileSync(resolve(dirname, p), 'utf8')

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

/** One connection is enough for the chain below: CollectionView renders its
 *  body — the scroll owner — only when the list has items. */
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

/** A ProfileClient whose calls never reach a socket. */
function mockProfileClient(): ProfileClient {
  const pc = new ProfileClient(new Dispatcher(fixedEndpoint(9876)))
  vi.spyOn(pc, 'listProfiles').mockResolvedValue(ONE_PROFILE)
  vi.spyOn(pc, 'listGroups').mockResolvedValue([])
  vi.spyOn(pc, 'sessionStatus').mockResolvedValue({ statuses: {} })
  vi.spyOn(pc, 'loadEffective').mockResolvedValue({ profiles: [] })
  return pc
}

/** The footprint client, present so the section renders in the slot — which
 *  is the placement this file proves. Empty, because the rows are not the
 *  subject. */
function mockFootprintClient(): FootprintClient {
  return {
    status: () =>
      Promise.resolve({ destinations: [], helpers: [] } as unknown as ShellFootprintStatusResult),
  } as unknown as FootprintClient
}

/** An unsealed vault with one secret: the collection body exists exactly when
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
  mount: () => Promise<import('solid-js').JSX.Element>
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
 *  the surface inside. Resolves once the list has loaded, which is when the
 *  scroll owner exists. */
async function renderContainedPage(id: string): Promise<HTMLElement> {
  const surface = await SURFACES[id].mount()
  const { container } = render(() => (
    <Page title={id} scrollMode="contained">
      {surface}
    </Page>
  ))
  await waitFor(() => expect(container.querySelector('.ui-collection-view__body')).not.toBeNull())
  return container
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

describe('the toolbar inside a collection view', () => {
  it('paints its own opaque background, so it never shows the content behind it', () => {
    // The connections surface used to own this background, which is why the
    // same component looked different on the next page that used it.
    expect(shippedValue(['ui-toolbar'], 'background')).toBe('var(--color-canvas)')
    // And it stays above the body it heads when both scroll.
    expect(shippedValue(['ui-toolbar'], 'position')).toBe('relative')
    expect(shippedValue(['ui-toolbar'], 'z-index')).toBe('1')
  })
})

describe('what sits below the list', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('the footprint section travels inside the one scroller, not beside it', async () => {
    const container = await renderContainedPage('connections')

    const section = container.querySelector('#remote-footprint')
    expect(section).not.toBeNull()
    // Inside the body — so it scrolls with the list instead of competing for
    // the same height and collapsing the list to 0px.
    expect(container.querySelector('.ui-collection-view__body #remote-footprint')).not.toBeNull()
    // And inside the kit's own slot, not as a hand-placed sibling.
    expect(container.querySelector('.ui-collection-view__after #remote-footprint')).not.toBeNull()
    // The surface root holds the collection view (and the editor's dialog
    // mount), never a second block that the flex chain has to share with.
    const root = container.querySelector('.cm-root')!
    expect(root.querySelector(':scope > #remote-footprint')).toBeNull()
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
