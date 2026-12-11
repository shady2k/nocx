import { describe, expect, it } from 'vitest'
import { reconcileRailPages, type SettingsPage } from './settings-rail-pages'

function generated(id: string, groupId?: string): SettingsPage {
  return { kind: 'generated', id, title: id, groupId }
}

function component(id: string, title: string, ownsSection?: string): SettingsPage {
  return {
    kind: 'component',
    id,
    title,
    scrollMode: 'page',
    ownsSection,
    renderContent: () => null,
  }
}

describe('reconcileRailPages', () => {
  it('leaves a registry with no collision exactly as it was', () => {
    const pages = [
      component('connections', 'Connections'),
      generated('History'),
      component('about', 'About'),
    ]
    expect(reconcileRailPages(pages)).toEqual(pages)
  })

  it('drops the generated section a component page owns, keeping the page', () => {
    const skills = component('skills', 'Skills', 'Skills')
    const kept = reconcileRailPages([generated('History'), generated('Skills'), skills])
    expect(kept).toEqual([generated('History'), skills])
  })

  it('drops the owned section wherever it sits in the order', () => {
    const skills = component('skills', 'Skills', 'Skills')
    const kept = reconcileRailPages([generated('Skills'), skills, generated('History')])
    expect(kept).toEqual([skills, generated('History')])
  })

  // The defect this module exists for, in the shape it shipped in: a
  // declaration whose section is "Skills" beside a component page titled
  // "Skills", ids differing only in case, and nothing anywhere that could see
  // it. Without ownsSection it is two rail rows under one name.
  it('refuses a generated section that collides with a component page title', () => {
    expect(() => reconcileRailPages([generated('Skills'), component('skills', 'Skills')])).toThrow(
      /two pages answer to one name/,
    )
  })

  it('names both ends of the collision, and how to resolve it', () => {
    let message = ''
    try {
      reconcileRailPages([generated('Skills'), component('skills', 'Skills')])
    } catch (err) {
      message = err instanceof Error ? err.message : String(err)
    }
    expect(message).toContain('generated section "Skills"')
    expect(message).toContain('internal/settings')
    expect(message).toContain('component page "skills"')
    expect(message).toContain('settings.tsx')
    expect(message).toContain('ownsSection')
  })

  it('refuses two component pages with one title', () => {
    expect(() =>
      reconcileRailPages([component('endpoints', 'Endpoints'), component('models', 'Endpoints')]),
    ).toThrow(/both titled "Endpoints"/)
  })

  it('refuses ids that differ only in case, whatever the titles say', () => {
    expect(() =>
      reconcileRailPages([component('vault', 'Protection'), component('Vault', 'Secrets')]),
    ).toThrow(/differ only in case/)
  })

  // An ownsSection naming a section the backend did not declare is tolerated:
  // the page renders with no rows above its content, which is what an older
  // backend looks like. A typo cannot hide a duplicate, because the duplicate
  // it failed to absorb is what throws.
  it('tolerates a page owning a section no declaration produced', () => {
    const skills = component('skills', 'Skills', 'Skills')
    expect(reconcileRailPages([generated('History'), skills])).toEqual([
      generated('History'),
      skills,
    ])
  })
})

// ── The compile-time gate (nocx-rnz2j) ─────────────────────────────────────
//
// The invariant "a contained page owns no section" cannot be expressed as a
// runtime assertion anyone will remember to write, and the structural test in
// `ui/contained-page.scroll-chain.test.tsx` mounts the surface directly — past
// `settings.tsx` — so it would stay green while the rail rendered an owned
// `<PageSection>` above it again. So the registry's TYPE carries it, and the
// two tests below are the proof that the type still carries it: one object that
// must be refused, one that must be accepted.
//
// `@ts-expect-error` is the assertion. `tsc --noEmit -p tsconfig.test.json`
// fails on an unused directive, so it goes red the moment the union goes back
// to one member with `ownsSection?: string` — which is exactly the regression
// that matters (measured: reverting the union makes `tsc` report
// "Unused '@ts-expect-error' directive" on this line).
describe('the contained page contract', () => {
  it('refuses ownsSection on a contained page at compile time', () => {
    const page: SettingsPage = {
      kind: 'component',
      id: 'skills',
      title: 'Skills',
      scrollMode: 'contained',
      // @ts-expect-error a contained page owns no section: settings.tsx would
      // render the section as an unshrinkable <PageSection> above the page's
      // content inside `.ui-page__contained`, collapsing the collection view
      // below it to 0px (nocx-rnz2j). Move the page to scrollMode: 'page'.
      ownsSection: 'Skills',
      renderContent: () => null,
    }
    // The object still exists at runtime — the refusal is the compiler's, and
    // that is the point: nothing here has to be remembered at review time.
    expect(page.kind).toBe('component')
  })

  it('accepts ownsSection on a page-mode page, and a contained page without it', () => {
    const owning: SettingsPage = {
      kind: 'component',
      id: 'updates',
      title: 'Updates',
      scrollMode: 'page',
      ownsSection: 'Updates',
      renderContent: () => null,
    }
    const contained: SettingsPage = {
      kind: 'component',
      id: 'connections',
      title: 'Connections',
      scrollMode: 'contained',
      renderContent: () => null,
    }
    expect(reconcileRailPages([owning, contained])).toEqual([owning, contained])
  })
})
