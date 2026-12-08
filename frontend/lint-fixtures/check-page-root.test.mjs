import { describe, expect, it } from 'vitest'
import { scanSource, violationKey } from './check-page-root.mjs'

/**
 * The Page-root checker's own tests (ALX-3231).
 *
 * The rule: an application surface is built on the kit's Page from the point
 * it is MOUNTED at, followed through its own components — never on
 * surface-owned chrome beside it, never through an unused import, never
 * through a branch, and never outside the SolidPaneContent seam. Both
 * directions are asserted: a rule that over-reaches gets turned off, which
 * is the same outcome as not having it at all.
 */

const HEADER =
  "import { render } from 'solid-js/web'\n" +
  "import { SolidPaneContent } from '../src/solid-pane-content'\n"

const surface = (name, body) => `${HEADER}
class ${name} extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => ${body}, root)
  }
}
export { ${name} }
`

describe('must trip', () => {
  it('flags a surface-owned header instead of Page', () => {
    const hits = scanSource(
      'surface.tsx',
      surface(
        'HeaderPane',
        `(
        <section class="custom">
          <header class="custom__header">Custom</header>
        </section>
      )`,
      ),
    )
    expect(hits.length).toBe(1)
    expect(hits[0].id).toBe('HeaderPane')
    expect(hits[0].reason).toContain('renders around the Page skeleton')
  })

  it('flags Page imported but never rendered', () => {
    const hits = scanSource(
      'surface.tsx',
      `import { Page } from '../src/ui/page'\n` +
        surface(
          'UnusedPane',
          `(
        <section class="custom">
          <header>Custom</header>
        </section>
      )`,
        ),
    )
    expect(hits.length).toBe(1)
  })

  it('flags a branch of the surface that renders around Page', () => {
    const hits = scanSource(
      'surface.tsx',
      `import { Page } from '../src/ui/page'\n` +
        `function Surface(props: { ready: boolean }) {
  if (!props.ready) {
    return <section class="custom-loading">loading</section>
  }
  return <Page title="Surface" titleHidden>body</Page>
}\n` +
        surface('BranchyPane', `<Surface ready={false} />`),
    )
    expect(hits.length).toBe(1)
    expect(hits[0].reason).toContain('renders around the Page skeleton')
  })

  it('flags a kit component that does not compose Page as the root', () => {
    // A card from the kit is still a card: importing from src/ui/ is not the
    // same as being built on the page skeleton.
    const hits = scanSource(
      'surface.tsx',
      `import { StatusCard } from './src/ui/status-card'\n` +
        surface('CardPane', `<StatusCard title="Nothing to show" />`),
    )
    expect(hits.length).toBe(1)
    expect(hits[0].reason).toContain('renders around the Page skeleton')
  })

  it('flags chrome drawn beside the Page inside one wrapper', () => {
    const hits = scanSource(
      'surface.tsx',
      `import { Page } from './src/ui/page'\n` +
        surface(
          'ChromePane',
          `(
        <div class="chrome-pane">
          <header class="chrome-pane__header">Chrome</header>
          <Page title="Chrome" titleHidden>body</Page>
        </div>
      )`,
        ),
    )
    expect(hits.length).toBe(1)
    expect(hits[0].reason).toContain('renders around the Page skeleton')
  })

  it('flags a tab that opens its own render root in mount()', () => {
    // No `renderContent` anywhere: the surface does the host work itself.
    const hits = scanSource(
      'surface.tsx',
      `import { render } from 'solid-js/web'\n` +
        `import { BasePaneContent } from '../src/pane-content'\n` +
        `class RogueTab extends BasePaneContent {
  mount(target: HTMLElement): Promise<void> {
    render(() => <section class="rogue">rogue</section>, target)
    return Promise.resolve()
  }
}
export { RogueTab }
`,
    )
    expect(hits.length).toBe(1)
    expect(hits[0].reason).toContain('instead of the SolidPaneContent seam')
  })

  it('flags a renderContent outside the SolidPaneContent seam', () => {
    const hits = scanSource(
      'surface.tsx',
      `import { render } from 'solid-js/web'\n` +
        `import { Page } from '../src/ui/page'\n` +
        `class RoguePane {
  renderContent(root: HTMLElement): () => void {
    return render(() => <Page title="Rogue">body</Page>, root)
  }
}
export { RoguePane }
`,
    )
    expect(hits.length).toBe(1)
    expect(hits[0].reason).toBe('renderContent outside SolidPaneContent')
  })
})

describe('must stay silent', () => {
  it('the mounted root IS Page', () => {
    const hits = scanSource(
      'surface.tsx',
      `import { Page } from '../src/ui/page'\n` +
        surface('GoodPane', `<Page title="Good" titleHidden scrollMode="contained">body</Page>`),
    )
    expect(hits).toEqual([])
  })

  it('a surface wrapper that renders Page inside itself', () => {
    const hits = scanSource(
      'surface.tsx',
      `import { Page } from '../src/ui/page'\n` +
        `function Surface() {
  return (
    <div class="surface-shell">
      <Page title="Wrapped" titleHidden>body</Page>
    </div>
  )
}\n` +
        surface('WrappedPane', `<Surface />`),
    )
    expect(hits).toEqual([])
  })

  it('a kit component that itself composes Page is a documented derivative', () => {
    // The kit's own Page, reached through a name the surface imports: the
    // derivative rule follows the import into `src/ui/` and asks the same
    // question of ITS composition, so it needs no hand-kept list.
    const hits = scanSource(
      'surface.tsx',
      `import { Page } from './src/ui/page'\n` +
        surface('KitPane', `<Page title="Kit" titleHidden>body</Page>`),
    )
    expect(hits).toEqual([])
  })

  it('objects that are not surfaces, and markup with no renderContent', () => {
    expect(
      scanSource(
        'surface.tsx',
        `const menu = { id: 'x', label: 'X', onSelect: () => {} }\n` +
          `function plain(): string { return '<section class="custom"></section>' }\n`,
      ),
    ).toEqual([])
  })
})

describe('baseline keys', () => {
  it('survive line moves: file and class, never a line number', () => {
    const hits = scanSource(
      'surface.tsx',
      surface('HeaderPane', `<section class="custom"><header>x</header></section>`),
    )
    expect(violationKey(hits[0])).toBe('surface.tsx:HeaderPane')
  })
})
