import { appReadyForInput, promptReady, test, expect, settingsReady, type Page } from './harness'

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
 * The bound is asserted from the DOM rather than from the stylesheet here: a
 * person reaches a section by clicking it in the rail, so each click has to
 * leave a content area with real height inside the window.
 */
test.describe('settings at the minimum window size', () => {
  test.use({ viewport: { width: 640, height: 844 } })

  test('the stacked rail is bounded so the content below it keeps the pane', async ({ page }) => {
    await page.goto('/')
    await appReadyForInput(page)
    await promptReady(page)
    await page.keyboard.press('Meta+,')
    await settingsReady(page)

    const layout = await page.evaluate(() => {
      const body = document.querySelector<HTMLElement>('.ui-page__body')!
      const rail = document.querySelector<HTMLElement>('.ui-page__rail')!
      const content = document.querySelector<HTMLElement>('.ui-page__contained, .ui-page__scroll')!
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
  })

  test('all 21 sections open with visible content, by pointer and by keyboard', async ({
    page,
  }) => {
    await page.goto('/')
    await appReadyForInput(page)
    await promptReady(page)
    await page.keyboard.press('Meta+,')
    await settingsReady(page)

    const ids = await page
      .locator('.ui-grouped-nav__item')
      .evaluateAll((els) =>
        els.map((el) => (el as HTMLElement).dataset.item ?? '').filter((id) => id !== ''),
      )
    // 21 is the count the defect was measured at; the assertion is about the
    // rail having grown past what a pane can hold, not about this number.
    expect(ids.length).toBeGreaterThanOrEqual(20)

    /** What the open section rendered, read as the person's browser resolves
     *  it: a content area with height, inside the window, with words in it. */
    async function readContent() {
      return page.evaluate(() => {
        const el = document.querySelector<HTMLElement>('.ui-page__contained, .ui-page__scroll')
        if (!el) return null
        const rect = el.getBoundingClientRect()
        return {
          height: el.clientHeight,
          top: rect.top,
          bottom: rect.bottom,
          painted: (el.textContent ?? '').trim().length,
        }
      })
    }

    for (const id of ids) {
      const item = page.locator(`.ui-grouped-nav__item[data-item="${id}"]`)
      // Playwright scrolls the rail to reach the row, which is itself the
      // reachability claim: a row inside a bounded, scrolling rail.
      await item.click()
      await expect(item.locator('button')).toHaveAttribute('aria-selected', 'true')

      // The assertion is on what the click produced, pending until it lands.
      await expect
        .poll(async () => (await readContent())?.height ?? 0, { timeout: 5_000 })
        .toBeGreaterThan(100)
      await expect
        .poll(async () => (await readContent())?.painted ?? 0, { timeout: 5_000 })
        .toBeGreaterThan(0)

      const content = await readContent()
      expect(content, `section "${id}" opened no content area`).not.toBeNull()
      expect(content!.top, `section "${id}" opened above the window`).toBeGreaterThanOrEqual(0)
      expect(content!.bottom, `section "${id}" runs past the window`).toBeLessThanOrEqual(845)
    }

    // The same section by keyboard: focus its row, press Enter, and it is the
    // one that opens. Tab+Enter is how the acceptance matrix asks for it.
    const last = page.locator(`.ui-grouped-nav__item[data-item="${ids[ids.length - 1]}"]`)
    await last.locator('button').focus()
    await page.keyboard.press('Enter')
    await expect(last.locator('button')).toHaveAttribute('aria-selected', 'true')
  })
})
