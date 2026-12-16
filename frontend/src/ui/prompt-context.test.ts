// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { createPromptContext, updatePromptContext } from './prompt-context'

const dirname =
  (import.meta as { dirname?: string }).dirname ?? resolve(new URL('.', import.meta.url).pathname)
const CSS = resolve(dirname, '../styles/components/prompt-context.css')

/** The declaration block of the first rule whose selector is exactly `selector`. */
function ruleFor(cssText: string, selector: string): string {
  const withoutComments = cssText.replace(/\/\*[\s\S]*?\*\//g, '')
  // Whitespace is the formatter's, not the rule's: prettier breaks a long
  // selector list across lines and indents the continuation, so a selector is
  // compared with its runs of whitespace collapsed to one space.
  const canonical = (value: string): string => value.replace(/\s+/g, ' ').trim()
  for (const block of withoutComments.split('}')) {
    const [head, body] = block.split('{')
    if (head !== undefined && body !== undefined && body.trim() !== '') {
      if (head.split(',').map(canonical).includes(canonical(selector))) return body
    }
  }
  throw new Error(`no rule for ${selector}`)
}

describe('createPromptContext — the DOM contract', () => {
  it('renders the path alone when there is no host and no branch', () => {
    const el = createPromptContext({ path: '~/repos/nocx' })
    expect(el.tagName).toBe('SPAN')
    expect(el.className).toBe('ui-prompt-context')
    expect(el.dataset.tone).toBe('normal')
    expect(el.querySelector(':scope > [data-part="host"]')).toBeNull()
    expect(el.querySelector(':scope > .ui-prompt-context__colon')).toBeNull()
    const path = el.querySelector<HTMLElement>(':scope > [data-part="path"]')
    expect(path?.textContent).toBe('~/repos/nocx')
    expect(el.textContent).toBe('~/repos/nocx')
  })

  it('a host reads muted, then a hidden colon, then the path — one element with one where', () => {
    const el = createPromptContext({ host: 'dev@staging', path: '~/repos/nocx' })
    const host = el.querySelector<HTMLElement>(':scope > [data-part="host"]')
    const colon = el.querySelector<HTMLElement>(':scope > .ui-prompt-context__colon')
    expect(host?.textContent).toBe('dev@staging')
    expect(host?.hasAttribute('data-emphasis')).toBe(false)
    expect(colon?.textContent).toBe(':')
    expect(colon?.getAttribute('aria-hidden')).toBe('true')
    expect(el.textContent).toBe('dev@staging:~/repos/nocx')
  })

  it('a connection name reads first, then a divider, then the host (nocx-ouru5.1.2)', () => {
    const el = createPromptContext(
      { name: 'Production', host: 'dev@staging', hostStrong: true, path: '~' },
      { presentation: 'composer' },
    )
    const name = el.querySelector<HTMLElement>(':scope > [data-part="name"]')
    const divider = el.querySelector<HTMLElement>(':scope > .ui-prompt-context__divider')
    const host = el.querySelector<HTMLElement>(':scope > [data-part="host"]')
    expect(name?.textContent).toBe('Production')
    expect(divider?.textContent).toBe('·')
    expect(divider?.getAttribute('aria-hidden')).toBe('true')
    // TEXT ORDER, not just presence: the name is what the person called the
    // connection, and the host is where Enter goes.
    expect(el.textContent).toBe('Production·dev@staging:~')
    const order = [...el.children].map((c) => c.getAttribute('data-part') ?? c.className)
    expect(order.indexOf('name')).toBeLessThan(order.indexOf('host'))
    expect(name!.compareDocumentPosition(host!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('no name draws no name and no divider — the host stands alone', () => {
    const el = createPromptContext({ host: 'dev@staging', path: '~' })
    expect(el.querySelector('[data-part="name"]')).toBeNull()
    expect(el.querySelector('.ui-prompt-context__divider')).toBeNull()
    expect(el.textContent).toBe('dev@staging:~')
  })

  it('hostStrong marks the host for normal text colour — the composer’s safety question', () => {
    const el = createPromptContext({ host: 'dev@staging', hostStrong: true, path: '~' })
    const host = el.querySelector<HTMLElement>(':scope > [data-part="host"]')
    expect(host?.dataset.emphasis).toBe('strong')
  })

  it('a branch adds "on", the git-branch glyph and the name, after the path', () => {
    const el = createPromptContext({ path: '~/repos/nocx', branch: 'main' })
    const [pathPart, onPart, icon, branchPart] = Array.from(el.children)
    expect(pathPart.getAttribute('data-part')).toBe('path')
    expect(onPart.getAttribute('data-part')).toBe('on')
    expect(onPart.textContent).toBe('on')
    expect(icon.tagName.toLowerCase()).toBe('svg')
    expect(icon.getAttribute('aria-hidden')).toBe('true')
    expect(branchPart.getAttribute('data-part')).toBe('branch')
    expect(branchPart.textContent).toBe('main')
    expect(el.textContent).toBe('~/repos/nocxonmain')
  })

  it('no branch known draws no "on", no glyph and no branch part', () => {
    const el = createPromptContext({ path: '~' })
    expect(el.querySelector('[data-part="on"]')).toBeNull()
    expect(el.querySelector('svg')).toBeNull()
    expect(el.querySelector('[data-part="branch"]')).toBeNull()
  })

  // THE REMOTE HOST IS A PILL, NOT A WORD (nocx-1el2h). The composer is the
  // one surface where a person must not have to read a hostname to know that
  // Enter leaves this machine, so the composer states the place twice: the
  // server glyph inside the pill, and `data-remote` on the line the editor's
  // frame reads for its edge.
  it('the composer wraps the host in a pill with the server glyph inside it', () => {
    const el = createPromptContext(
      { host: 'dev@staging', hostStrong: true, path: '~/repos/nocx' },
      { presentation: 'composer' },
    )
    const host = el.querySelector<HTMLElement>(':scope > [data-part="host"]')
    expect(host?.dataset.variant).toBe('pill')
    // The glyph is INSIDE the host part — the pill wraps the pair, and the
    // composer's own folder icon is the only other direct-child svg.
    expect(host?.querySelector('svg')).not.toBeNull()
    expect(host?.textContent).toBe('dev@staging')
    expect(el.dataset.remote).toBe('true')
    // The colon still sits between the host and the path, with no wrapper.
    expect(el.textContent).toBe('dev@staging:~/repos/nocx')
  })

  it('a local composer, a history block and chrome carry no remote statement', () => {
    expect(createPromptContext({ path: '~' }, { presentation: 'composer' }).dataset.remote).toBe(
      undefined,
    )
    expect(createPromptContext({ host: 'h', path: '~' }).dataset.remote).toBe(undefined)
    expect(
      createPromptContext({ host: 'h', path: '~' }, { presentation: 'chrome' }).dataset.remote,
    ).toBe(undefined)
    // …and the host is only a pill where the question "where does Enter go"
    // is being asked.
    const history = createPromptContext({ host: 'h', path: '~' }, { presentation: 'history' })
    expect(history.querySelector<HTMLElement>(':scope > [data-part="host"]')?.dataset.variant).toBe(
      undefined,
    )
  })

  // ONE PLACE, ONE ICON (nocx-1el2h, low finding 7). The leading folder says
  // "this path is on the machine you are on"; the host's pill carries the
  // server mark for the machine the line actually names. Drawing both put a
  // folder and a server next to each other at the head of one line, and a
  // composer is on exactly one machine.
  it('the composer draws no folder when the line names a host', () => {
    const remote = createPromptContext(
      { host: 'dev@staging', hostStrong: true, path: '~/repos/nocx' },
      { presentation: 'composer' },
    )
    expect(remote.querySelector(':scope > svg')).toBeNull()
    expect(remote.querySelectorAll('svg')).toHaveLength(1)
    expect(remote.querySelector(':scope > [data-part="host"] svg')).not.toBeNull()
  })

  it('a local composer keeps the folder — it is the only place mark the line has', () => {
    const local = createPromptContext({ path: '~/repos/nocx' }, { presentation: 'composer' })
    const folder = local.querySelector(':scope > svg')
    expect(folder).not.toBeNull()
    expect(folder?.getAttribute('aria-hidden')).toBe('true')
    expect(local.querySelectorAll('svg')).toHaveLength(1)
  })

  it('restating in place drops the remote statement with the host', () => {
    const el = createPromptContext({ host: 'dev@staging', path: '~' }, { presentation: 'composer' })
    expect(el.dataset.remote).toBe('true')
    updatePromptContext(el, { path: '~' }, { presentation: 'composer' })
    expect(el.dataset.remote).toBe(undefined)
    // The folder comes back with the host's departure: a local line has no
    // other place mark (one icon, and it is the folder's).
    expect(el.querySelectorAll('svg')).toHaveLength(1)
    expect(el.querySelector(':scope > svg')).not.toBeNull()
  })

  it('dim tone is stated on the root, for the composer while unfocused', () => {
    expect(createPromptContext({ path: '~' }, { tone: 'dim' }).dataset.tone).toBe('dim')
    expect(createPromptContext({ path: '~' }, { tone: 'normal' }).dataset.tone).toBe('normal')
  })

  it('presentation defaults to prompt, and chrome is stated when asked (PaneContext, round 20)', () => {
    expect(createPromptContext({ path: '~' }).dataset.presentation).toBe('prompt')
    expect(
      createPromptContext({ path: '~' }, { presentation: 'prompt' }).dataset.presentation,
    ).toBe('prompt')
    expect(
      createPromptContext({ path: '~' }, { presentation: 'chrome' }).dataset.presentation,
    ).toBe('chrome')
  })
})

describe('updatePromptContext — the same element, restated in place', () => {
  it('preserves the path and host pill on focus changes and refreshes changed facts', () => {
    const facts = { host: 'dev', path: '~', branch: 'main' }
    const el = createPromptContext(facts, { presentation: 'composer' })
    const path = el.querySelector('[data-part="path"]')
    const icon = el.querySelector('svg')
    const watcher = new MutationObserver(() => {})
    watcher.observe(el, { childList: true, subtree: true, attributes: true })
    updatePromptContext(el, { ...facts }, { presentation: 'composer' })
    expect(watcher.takeRecords()).toHaveLength(0)
    watcher.disconnect()
    updatePromptContext(el, facts, { presentation: 'composer', tone: 'dim' })
    expect(el.dataset.tone).toBe('dim')
    expect(el.querySelector('[data-part="path"]')).toBe(path)
    expect(el.querySelector('svg')).toBe(icon)
    facts.branch = 'other'
    updatePromptContext(el, facts, { presentation: 'composer' })
    expect(el.querySelector('[data-part="branch"]')?.textContent).toBe('other')
  })

  it('keeps remote semantics on tone changes and rebuilds when presentation or remaining facts change', () => {
    const facts = { name: 'prod', host: 'dev', hostStrong: true, path: '~', branch: 'main' }
    const el = createPromptContext(facts, { presentation: 'composer' })
    const host = el.querySelector('[data-part="host"]')
    expect(el.dataset.remote).toBe('true')

    updatePromptContext(el, { ...facts }, { presentation: 'composer', tone: 'dim' })
    expect(el.dataset.tone).toBe('dim')
    expect(el.dataset.remote).toBe('true')
    expect(el.querySelector('[data-part="host"]')).toBe(host)

    updatePromptContext(el, { ...facts }, { presentation: 'prompt', tone: 'dim' })
    expect(el.dataset.presentation).toBe('prompt')
    expect(el.dataset.remote).toBeUndefined()
    expect(el.querySelector('[data-part="host"]')).not.toBe(host)

    updatePromptContext(el, { ...facts }, { presentation: 'composer' })
    expect(el.dataset.remote).toBe('true')
    const rebuiltHost = el.querySelector('[data-part="host"]')

    updatePromptContext(el, { ...facts, hostStrong: false }, { presentation: 'composer' })
    expect(el.querySelector('[data-part="host"]')).not.toBe(rebuiltHost)
    expect(el.querySelector('[data-part="host"]')?.getAttribute('data-emphasis')).toBeNull()
  })

  it('replaces every fact and every option, dropping ones no longer given', () => {
    const el = createPromptContext(
      { host: 'dev@staging', hostStrong: true, path: '~/a', branch: 'main' },
      { tone: 'dim' },
    )
    updatePromptContext(el, { path: '/srv/other' }, { tone: 'normal' })
    expect(el.textContent).toBe('/srv/other')
    expect(el.dataset.tone).toBe('normal')
    expect(el.querySelector('[data-part="host"]')).toBeNull()
    expect(el.querySelector('[data-part="branch"]')).toBeNull()
    expect(el.querySelector('svg')).toBeNull()
    expect(el.className).toBe('ui-prompt-context')
  })

  it('restates presentation too, defaulting back to prompt when not given again (round 20)', () => {
    const el = createPromptContext({ path: '~/a' }, { presentation: 'chrome' })
    updatePromptContext(el, { path: '~/b' })
    expect(el.dataset.presentation).toBe('prompt')
  })
})

describe('prompt-context.css — tokens only, mono, one line', () => {
  const css = readFileSync(CSS, 'utf8')

  it('one line, ellipsis, the mono face at the command row’s own size (round 18)', () => {
    const base = ruleFor(css, '.ui-prompt-context')
    expect(base).toContain('font-family: var(--font-family-mono)')
    // --font-size-terminal, not --font-size-sm: the mockups draw the prompt
    // line and the command line as one register (round 18, mockup pass) —
    // --font-size-sm read as "a tiny accent ~" against the terminal's own
    // 14px in the owner's screenshot.
    expect(base).toContain('font-size: var(--font-size-terminal)')
    expect(base).toContain('white-space: nowrap')
    expect(base).toContain('text-overflow: ellipsis')
  })

  it('host is muted, and strong reads at normal text colour', () => {
    expect(ruleFor(css, ".ui-prompt-context__part[data-part='host']")).toContain(
      'color: var(--color-text-muted)',
    )
    expect(
      ruleFor(css, ".ui-prompt-context__part[data-part='host'][data-emphasis='strong']"),
    ).toContain('color: var(--color-text)')
  })

  it('the path and the branch read as muted context', () => {
    expect(ruleFor(css, ".ui-prompt-context__part[data-part='path']")).toContain(
      'color: var(--color-text-muted)',
    )
    expect(ruleFor(css, ".ui-prompt-context__part[data-part='branch']")).toContain(
      'color: var(--color-text-muted)',
    )
  })

  it('the chrome presentation mutes path and branch — PaneContext, spec 2026-09-15 §1.3 (round 20)', () => {
    expect(
      ruleFor(
        css,
        ".ui-prompt-context[data-presentation='chrome'] .ui-prompt-context__part[data-part='path']",
      ),
    ).toContain('color: var(--color-text-muted)')
    expect(
      ruleFor(
        css,
        ".ui-prompt-context[data-presentation='chrome'] .ui-prompt-context__part[data-part='branch']",
      ),
    ).toContain('color: var(--color-text-muted)')
  })

  it('the colon and "on" are muted, like the host', () => {
    expect(ruleFor(css, '.ui-prompt-context__colon')).toContain('color: var(--color-text-muted)')
    expect(ruleFor(css, ".ui-prompt-context__part[data-part='on']")).toContain(
      'color: var(--color-text-muted)',
    )
  })

  it('"on" and the glyph carry their own gaps — the parts are bare adjacent spans with no whitespace text node between them (round 18)', () => {
    // Found by reading a screenshot, not by textContent: with the branch
    // known the rendered line read "~/repoonmain" with no visible space
    // around "on" or the glyph, because DOM-adjacency contributes nothing
    // and no whitespace text node sits between the parts (fill(),
    // prompt-context.ts). A textContent assertion cannot see this — an SVG
    // icon contributes no text either — so this checks the CSS gap exists.
    expect(ruleFor(css, ".ui-prompt-context__part[data-part='on']")).toContain('margin-inline')
    expect(ruleFor(css, '.ui-prompt-context svg')).toContain('margin-right')
  })

  it('the branch glyph is sized off the icon-size token, not a literal', () => {
    expect(ruleFor(css, '.ui-prompt-context svg')).toContain('width: var(--icon-size-sm)')
  })

  // THE CASCADE DEFECT THIS PINNED (nocx-1el2h): the composer's blanket
  // "every part in the same dim ink" rule came after the host rules with the
  // same specificity, so a remote host was repainted `--color-text-dim` and
  // the emphasis never survived. The blanket rule now excludes the host.
  it('the composer’s blanket dim ink does not repaint the host', () => {
    // The old blanket selector — every part in the same ink — is gone. If a
    // future edit restores it the host is silently dim again, and the failure
    // is invisible in jsdom because the cascade does not run.
    expect(() =>
      ruleFor(css, ".ui-prompt-context[data-presentation='composer'] .ui-prompt-context__part"),
    ).toThrow()
    const blanket =
      ".ui-prompt-context[data-presentation='composer'] .ui-prompt-context__part:not([data-part='host'])"
    expect(ruleFor(css, blanket)).toContain('color: var(--color-text-dim)')
  })

  it('the remote pill is a token wash with the host’s own contrast', () => {
    const pill = ruleFor(
      css,
      ".ui-prompt-context[data-presentation='composer'] .ui-prompt-context__part[data-part='host'][data-variant='pill']",
    )
    expect(pill).toContain('color-mix')
    expect(pill).toContain('var(--color-accent)')
    expect(pill).toContain('border-radius: var(--control-radius-sm)')
    expect(pill).toContain('font-weight: 600')
  })

  it('the colon takes no flex gap of its own, and the path reads muted when remote', () => {
    expect(ruleFor(css, ".ui-prompt-context[data-presentation='composer']")).toContain('gap: 0')
    expect(
      ruleFor(
        css,
        ".ui-prompt-context[data-presentation='composer'][data-remote='true'] .ui-prompt-context__part[data-part='path']",
      ),
    ).toContain('color: var(--color-text-muted)')
  })

  it('dim steps the whole line down without a second colour per part', () => {
    expect(ruleFor(css, ".ui-prompt-context[data-tone='dim']")).toContain('opacity')
  })
})
