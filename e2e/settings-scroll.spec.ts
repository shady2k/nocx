import {
  appReadyForInput,
  openControlPlane,
  promptReady,
  test,
  expect,
  settingsReady,
  switchLanguage,
  type Page,
} from './harness'
import { readStand } from './stand'

// nocx-82l9.2: SettingsContent.mount appended an unclassed <div> into .pane, so
// flex:1 on .ui-page__scroll never received a bounded block size and the pane
// clipped its content instead of scrolling it. WebKit only — it is specifically
// sensitive to a missing min-height:0 in a flex chain.
//
// The probe used to be "scroll the last of a long list of setting rows into
// view". Settings no longer has a long list: it opens on one section at a time,
// and no section that contains rows overflows a short window (measured in WebKit
// scroller). The Backup & Restore section is the one that overflows at
// 1468px, so that is where the chain is now observable. The overflow assertion
// comes first on purpose: if that section ever shrinks, this test must fail
// loudly rather than pass because there was nothing to scroll (nocx-pp3y.1).

const BACKUP_SECTION = '.ui-grouped-nav__item[data-item="backup"]'

async function openOverflowingSection(page: Page): Promise<void> {
  await page.goto('/')
  // WHAT THIS TEST NEEDS IS A WINDOW THAT CAN TAKE A KEYSTROKE, and that is
  // promptReady's statement — the prompt editor owns input. It used to open by
  // waiting for a non-empty tab title, which is the LAST fact of startup: the
  // pane's directory arrives after the shell has run, behind the connection
  // overlay this helper now waits on first. On a loaded webkit worker the title
  // was still empty after ten seconds while the app was perfectly usable, and
  // the settings scroll this spec is about never got a chance (nocx-atpw5.1.27).
  // The title canary lives where a title is what is under test (tab.test.tsx,
  // tab-title.spec.ts).
  await appReadyForInput(page)
  await promptReady(page)
  await page.keyboard.press('Meta+,')
  await settingsReady(page)
  await page.locator(`${BACKUP_SECTION} button`).click()
}

/** The scroller must actually have something to scroll, or the rest proves nothing. */
async function expectOverflow(page: Page): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(() => {
          const sc = document.querySelector<HTMLElement>('.ui-page__scroll')
          if (!sc) return 0
          return sc.scrollHeight - sc.clientHeight
        }),
      { timeout: 5000 },
    )
    .toBeGreaterThan(0)
}

/**
 * Scroll to the bottom and report whether the last section ends inside the PANE.
 *
 * The pane is the boundary that matters and the scroller is not: with the chain
 * unbound the scroller grows to content height, so "the last section fits inside
 * the scroller" is vacuously true precisely when the bug is present. Measured by
 * injecting `min-height: auto` over the chain in WebKit — the scroller-relative
 * comparison returned true, the pane-relative one returned false.
 */
async function lastSectionReachable(page: Page): Promise<boolean> {
  return page.evaluate(() => {
    const sc = document.querySelector<HTMLElement>('.ui-page__scroll')
    const pane = document.querySelector<HTMLElement>('.pane.active')
    if (!sc || !pane) return false
    sc.scrollTop = sc.scrollHeight
    const sections = sc.querySelectorAll<HTMLElement>('.ui-page-section')
    const last = sections[sections.length - 1]
    if (!last) return false
    // 1px of rounding slack — WebKit reports fractional heights here.
    return last.getBoundingClientRect().bottom <= pane.getBoundingClientRect().bottom + 1
  })
}

test.describe('settings scroll — normal', () => {
  test.use({ viewport: { width: 1024, height: 520 } })

  test('scrolls the last section into view in a short window (nocx-82l9.2)', async ({
    page,
    browserName,
  }) => {
    test.skip(browserName !== 'webkit', 'Settings scroll bug is WebKit-only (nocx-82l9.2)')

    await openOverflowingSection(page)
    await expectOverflow(page)

    expect(await lastSectionReachable(page)).toBe(true)
  })
})

test.describe('settings scroll — narrow', () => {
  test.use({ viewport: { width: 600, height: 520 } })

  test('scrolls the last section in narrow (stacked, <640px) layout', async ({
    page,
    browserName,
  }) => {
    test.skip(browserName !== 'webkit', 'Settings scroll bug is WebKit-only (nocx-82l9.2)')

    await openOverflowingSection(page)
    await expectOverflow(page)

    expect(await lastSectionReachable(page)).toBe(true)

    // The stacked rail trims its own chrome (base.css owns the narrow
    // breakpoint; the surface must not repaint the kit — rule 3). If the
    // compact padding ever moves back into a surface override, this fails.
    const railPad = await page.evaluate(() => {
      const rail = document.querySelector<HTMLElement>('.ui-page__rail')
      if (!rail) return null
      const cs = getComputedStyle(rail)
      return { top: cs.paddingTop, bottom: cs.paddingBottom }
    })
    expect(railPad).toEqual({ top: '8px', bottom: '8px' })

    // AND THE CONTENT HAS HEIGHT. `lastSectionReachable` measured a 40px
    // scroller — its own 20px padding around a zero-height content box — and
    // passed, which is how a rail that took the whole pane stayed green
    // (nocx-vuhkm). The scroller has to be a real reading area: taller than
    // its own vertical padding, with content inside it.
    const content = await page.evaluate(() => {
      const sc = document.querySelector<HTMLElement>('.ui-page__scroll')!
      const cs = getComputedStyle(sc)
      const padding = parseFloat(cs.paddingTop) + parseFloat(cs.paddingBottom)
      return { height: sc.clientHeight, padding, content: sc.scrollHeight }
    })
    expect(content.height).toBeGreaterThan(content.padding + 50)
    expect(content.content).toBeGreaterThan(content.height)
  })
})

/**
 * THE MINIMUM WINDOW, WHERE THE DEFECT SHOWED (nocx-vuhkm).
 *
 * `uistate.MinWindowWidth`/`MinWindowHeight` are 640/480, so 640×844 is the
 * narrowest desktop window the app allows — and `@media (max-width: 640px)` is
 * inclusive, so it is the narrow layout. Settings had 21 rail rows, the stacked
 * rail measured ~780px, and every section opened onto 0px of content.
 *
 * ── Why both configurations, and why the theme goes through the product ──
 * The acceptance names EN Dark and RU Light because the rail's labels are the
 * one thing a language changes about this layout (Russian is the wider text),
 * and the theme is the other half of the state the person was looking at. Both
 * are set through Settings, not by poking `data-theme`: a spec that arranges
 * its own attribute proves a stylesheet, not the path a person uses.
 *
 * ── Why the opened section is identified by its rendered text ──
 * The review of the first version found the hole: asserting that a shared
 * content container has *some* non-empty text passes on text left over from the
 * previous section, and a keyboard check that focuses a row the previous click
 * already selected passes when Enter does nothing at all. So every section's
 * claim is the rendered text (innerText, which excludes hidden nodes) matching
 * the row's own title, and the keyboard walk starts on a DIFFERENT section and
 * reaches an unselected row with Tab.
 */
const THEME_SELECT = '.ui-settings-row[data-key="ui.theme"] select'
const RAIL_ITEM = '.ui-grouped-nav__item'

/** The rail's titles, in rail order, read from the rows themselves. */
async function railTitles(page: Page): Promise<{ id: string; title: string }[]> {
  return page.locator(RAIL_ITEM).evaluateAll((els) =>
    els
      .map((el) => {
        const row = el as HTMLElement
        const button = row.querySelector('button')
        return {
          id: row.dataset.item ?? '',
          // The count badge is a sibling of the title inside the same button;
          // the title is the button's first text node.
          title: (button?.firstChild?.textContent ?? '').trim(),
        }
      })
      .filter((row) => row.id !== '' && row.title !== ''),
  )
}

/** What the open section renders, as the person's browser resolves it. */
async function readContent(page: Page) {
  return page.evaluate(() => {
    const el = document.querySelector<HTMLElement>('.ui-page__contained, .ui-page__scroll')
    if (!el) return null
    const rect = el.getBoundingClientRect()
    return {
      height: el.clientHeight,
      top: rect.top,
      bottom: rect.bottom,
      // innerText is the RENDERED text: a hidden section, or the rail itself,
      // contributes nothing here.
      text: el.innerText.replace(/\s+/g, ' ').trim(),
    }
  })
}

/** Set the theme through the product's own Interface row and wait for the
 *  round trip (select → RPC → notifier → refetch → data-theme). */
async function chooseTheme(page: Page, theme: string): Promise<void> {
  const current = await page.evaluate(() => document.documentElement.getAttribute('data-theme'))
  if (current === theme) return
  await page.locator(`${RAIL_ITEM}[data-item="Interface"] button`).click()
  await expect(page.locator(THEME_SELECT)).toBeVisible({ timeout: 10_000 })
  await page.selectOption(THEME_SELECT, theme)
  await expect
    .poll(() => page.evaluate(() => document.documentElement.getAttribute('data-theme')), {
      timeout: 5_000,
    })
    .toBe(theme)
}

/** The theme outlives the page, and the suite shares one stand: leave the next
 *  spec the state it expects even when this one failed halfway.
 *
 *  Through the control plane, not the page: a reset has to work on a page that
 *  is gone or wedged, and driving it through a Settings row made the reset
 *  fail for the same reason the test did — which is how one red test becomes
 *  two. `resetStand` resets the language and the rest of the shared state the
 *  same way. */
async function restoreTheme(): Promise<void> {
  const stand = readStand()
  const wire = await openControlPlane(stand.port, stand.token)
  try {
    await wire.call('settings.set', { key: 'ui.theme', value: 'tokyo-night' })
  } finally {
    wire.close()
  }
}

const MATRIX = [
  { label: 'EN Dark', locale: 'en' as const, theme: 'tokyo-night' },
  { label: 'RU Light', locale: 'ru' as const, theme: 'light' },
]

for (const { label, locale, theme } of MATRIX) {
  test.describe(`settings at the minimum window size — ${label}`, () => {
    test.use({ viewport: { width: 640, height: 844 } })

    test.afterEach(async () => {
      await restoreTheme()
    })

    test('the stacked rail is bounded so the content below it keeps the pane', async ({ page }) => {
      await page.goto('/')
      await appReadyForInput(page)
      await promptReady(page)
      await page.keyboard.press('Meta+,')
      await settingsReady(page)
      await chooseTheme(page, theme)
      await switchLanguage(page, locale)

      const layout = await page.evaluate(() => {
        const body = document.querySelector<HTMLElement>('.ui-page__body')!
        const rail = document.querySelector<HTMLElement>('.ui-page__rail')!
        const content = document.querySelector<HTMLElement>(
          '.ui-page__contained, .ui-page__scroll',
        )!
        const railRect = rail.getBoundingClientRect()
        const contentRect = content.getBoundingClientRect()
        return {
          railOverflowY: getComputedStyle(rail).overflowY,
          railHeight: rail.clientHeight,
          railList: rail.scrollHeight,
          bodyHeight: body.clientHeight,
          railBottom: railRect.bottom,
          contentTop: contentRect.top,
          contentHeight: content.clientHeight,
          windowHeight: window.innerHeight,
          horizontalOverflow: document.documentElement.scrollWidth - window.innerWidth,
        }
      })

      // The rail is bounded to a share of the body and scrolls its own list...
      expect(layout.railHeight).toBeLessThanOrEqual(layout.bodyHeight * 0.6)
      expect(layout.railOverflowY).toBe('auto')
      expect(layout.railList).toBeGreaterThan(layout.railHeight)
      // ...the content begins where the rail ends...
      expect(layout.railBottom).toBeLessThanOrEqual(layout.contentTop + 1)
      // ...and it is a real area inside the window, not 0px pushed off the edge.
      expect(layout.contentHeight).toBeGreaterThan(100)
      expect(layout.contentTop + layout.contentHeight).toBeLessThanOrEqual(layout.windowHeight + 1)
      // Nothing hangs off the side either way.
      expect(layout.horizontalOverflow).toBeLessThanOrEqual(0)
    })

    test('every section opens with its own content, by pointer and by Tab+Enter', async ({
      page,
    }) => {
      // 21 sections, each reached and read: the default 30s is the budget for a
      // test that interacts once, and this one interacts 21 times. The number
      // is a count of round trips, not a timing assumption — no assertion in
      // the loop waits on a duration, they wait on what each click produced.
      test.setTimeout(180_000)
      await page.goto('/')
      await appReadyForInput(page)
      await promptReady(page)
      await page.keyboard.press('Meta+,')
      await settingsReady(page)
      await chooseTheme(page, theme)
      await switchLanguage(page, locale)

      const rows = await railTitles(page)
      // 21 is the count the defect was measured at; the assertion is about the
      // rail having grown past what a pane can hold, not about this number.
      expect(rows.length).toBeGreaterThanOrEqual(20)

      // Every section must show its OWN body. Two sections rendering the same
      // rendered text would mean the click changed nothing but the rail, which
      // is exactly the 0px defect wearing a green test: `.ui-page__contained`
      // carries the previous page's words just as well as the next one's.
      const seen = new Map<string, string>()

      for (const { id, title } of rows) {
        const item = page.locator(`${RAIL_ITEM}[data-item="${id}"]`)
        // Playwright scrolls the rail to reach the row, which is itself the
        // reachability claim: a row inside a bounded, scrolling rail.
        await item.locator('button').click()
        await expect(item.locator('button')).toHaveAttribute('aria-selected', 'true')

        // The assertion is on what the click produced, pending until it lands.
        await expect
          .poll(async () => (await readContent(page))?.height ?? 0, { timeout: 5_000 })
          .toBeGreaterThan(100)
        await expect
          .poll(async () => (await readContent(page))?.text.length ?? 0, { timeout: 5_000 })
          .toBeGreaterThan(0)

        const content = await readContent(page)
        expect(content, `section "${id}" opened no content area`).not.toBeNull()
        expect(content!.top, `section "${id}" opened above the window`).toBeGreaterThanOrEqual(0)
        expect(content!.bottom, `section "${id}" runs past the window`).toBeLessThanOrEqual(845)

        // The rendered body is THIS section's: a page whose body repeats an
        // earlier one is a click that did not change what is on screen.
        const repeated = seen.get(content!.text)
        expect(
          repeated,
          `section "${id}" shows the same body as "${repeated ?? ''}" (row "${title}")`,
        ).toBeUndefined()
        seen.set(content!.text, id)
      }
      // 21 sections, 21 different bodies on screen.
      expect(seen.size).toBe(rows.length)
    })

    test('a section is opened from the keyboard, from another section', async ({ page }) => {
      // Setting the theme and the language are two product round trips before
      // the key walk starts; the default 30s covers neither on a loaded box.
      test.setTimeout(90_000)
      await page.goto('/')
      await appReadyForInput(page)
      await promptReady(page)
      await page.keyboard.press('Meta+,')
      await settingsReady(page)
      await chooseTheme(page, theme)
      await switchLanguage(page, locale)

      const rows = await railTitles(page)
      expect(rows.length).toBeGreaterThanOrEqual(20)
      const from = rows[0]
      const target = rows[rows.length - 1]

      // Start on a DIFFERENT section: the target must be unselected, or
      // "Enter selected it" would be satisfied by the previous click.
      await page.locator(`${RAIL_ITEM}[data-item="${from.id}"] button`).click()
      await expect(page.locator(`${RAIL_ITEM}[data-item="${from.id}"] button`)).toHaveAttribute(
        'aria-selected',
        'true',
      )
      await expect(
        page.locator(`${RAIL_ITEM}[data-item="${target.id}"] button`),
      ).not.toHaveAttribute('aria-selected', 'true')
      const before = await readContent(page)
      expect(before?.text.length ?? 0).toBeGreaterThan(0)

      // Tab, not `.focus()`: the acceptance asks for the key a person presses.
      // The row buttons are consecutive in the tab order, so walking forward
      // from the first one reaches the last.
      await page.locator(`${RAIL_ITEM}[data-item="${from.id}"] button`).focus()
      const focusedId = async (): Promise<string | null> =>
        page.evaluate(
          () =>
            (document.activeElement as HTMLElement | null)
              ?.closest('.ui-grouped-nav__item')
              ?.getAttribute('data-item') ?? null,
        )
      let reached = false
      for (let presses = 0; presses < rows.length + 5 && !reached; presses++) {
        await page.keyboard.press('Tab')
        reached = (await focusedId()) === target.id
      }
      expect(reached, `Tab never reached the row "${target.id}"`).toBe(true)

      await page.keyboard.press('Enter')
      await expect(page.locator(`${RAIL_ITEM}[data-item="${target.id}"] button`)).toHaveAttribute(
        'aria-selected',
        'true',
      )
      // The opened section is a DIFFERENT one: its body is not the body we
      // came from, and the rail says the target row is the selected one.
      await expect
        .poll(
          async () => {
            const content = await readContent(page)
            return content !== null && content.text.length > 0 && content.text !== before?.text
          },
          { timeout: 5_000 },
        )
        .toBe(true)
      const after = await readContent(page)
      expect(after?.text, `Enter left the "${from.title}" body on screen`).not.toBe(before?.text)
      expect(after?.height ?? 0).toBeGreaterThan(100)
    })
  })
}

/**
 * THE WIDE LAYOUT IS NOT THIS FIX'S SUBJECT, and that is exactly why it is
 * measured: the narrow rule and the surface's width now share one property,
 * and the change that bounds the stacked rail must leave the side-by-side
 * layout alone — rail on the left at its declared 200–260px, content to the
 * right of it, the two the same height, one vertical scroll.
 */
test.describe('settings at a wide window are unchanged', () => {
  test.use({ viewport: { width: 1320, height: 800 } })

  test('rail left, content right, one row, no horizontal overflow', async ({ page }) => {
    await page.goto('/')
    await appReadyForInput(page)
    await promptReady(page)
    await page.keyboard.press('Meta+,')
    await settingsReady(page)

    const layout = await page.evaluate(() => {
      const rail = document.querySelector<HTMLElement>('.ui-page__rail')!
      const content = document.querySelector<HTMLElement>('.ui-page__contained, .ui-page__scroll')!
      const railRect = rail.getBoundingClientRect()
      const contentRect = content.getBoundingClientRect()
      return {
        railWidth: railRect.width,
        railRight: railRect.right,
        contentLeft: contentRect.left,
        railTop: railRect.top,
        contentTop: contentRect.top,
        contentHeight: content.clientHeight,
        railFlexDirection: getComputedStyle(document.querySelector('.ui-page__body')!)
          .flexDirection,
        pageScrollers: document.querySelectorAll('.ui-page__scroll').length,
        horizontalOverflow: document.documentElement.scrollWidth - window.innerWidth,
      }
    })

    expect(layout.railFlexDirection).toBe('row')
    // Rail on the left, content to the right of it...
    expect(layout.railRight).toBeLessThanOrEqual(layout.contentLeft + 1)
    expect(layout.railWidth).toBeGreaterThanOrEqual(200)
    expect(layout.railWidth).toBeLessThanOrEqual(260)
    // ...in one row, not stacked: both start at the same y.
    expect(Math.abs(layout.railTop - layout.contentTop)).toBeLessThanOrEqual(1)
    expect(layout.contentHeight).toBeGreaterThan(400)
    // One page scroller, not two: the narrow fix did not hand the wide layout
    // a second vertical scroll owner.
    expect(layout.pageScrollers).toBeLessThanOrEqual(1)
    expect(layout.horizontalOverflow).toBeLessThanOrEqual(0)
  })
})
