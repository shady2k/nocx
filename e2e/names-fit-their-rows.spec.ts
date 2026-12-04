import {
  appReadyForInput,
  expect,
  promptReady,
  settingsReady,
  switchLanguage,
  test,
  type Page,
} from './harness'

/**
 * A name a person reads to choose something fits where it is drawn, in either
 * language, at the window the app opens at (nocx-r9adx).
 *
 * Russian is longer than English in exactly the places this app draws a name in
 * a column: the settings rail cut «Доступ к инструментам» and «Распознавание
 * экрана» at the row's edge, the connection editor's rail cut
 * «Аутентификация» inside the word, and the authentication method control
 * broke «Интерактивная аутентификация» across both of its words. English fitted
 * in all three places, which is why a green suite and an EN review never
 * reported it.
 *
 * WHAT IS ASSERTED IS THE FACE, not the stylesheet: every word of every name is
 * one unbroken box inside the control that owns it. A word split across two
 * line boxes is the mid-word break; a word whose box reaches past the row's
 * padding edge is the clipping. jsdom has no layout, so this runs in the real
 * browser at the reported size — 1024×768, the default window the release was
 * tested in.
 *
 * The controls stay OPERABLE too: a name that is readable but no longer a
 * button is not a fix, so both surfaces are clicked and their result read back.
 */
test.use({ viewport: { width: 1024, height: 768 } })

interface WordBox {
  word: string
  left: number
  right: number
  lines: number
}

/** Every word of the element's own text, as the browser laid it out. */
async function wordsOf(locator: ReturnType<Page['locator']>): Promise<WordBox[]> {
  return locator.evaluate((el) => {
    const words: WordBox[] = []
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT)
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const text = node.textContent ?? ''
      const re = /\S+/g
      let match: RegExpExecArray | null
      while ((match = re.exec(text))) {
        const range = document.createRange()
        range.setStart(node, match.index)
        range.setEnd(node, match.index + match[0].length)
        const box = range.getBoundingClientRect()
        words.push({
          word: match[0],
          left: box.left,
          right: box.right,
          lines: range.getClientRects().length,
        })
      }
    }
    return words
  })
}

/**
 * The name is drawn WHOLLY inside its control, and no word is split.
 *
 * The boundary is the control's CONTENT box — inside its border and its own
 * padding, not merely inside its border box. The padding is the space that
 * separates one control's text from the next control's box, so text drawn in
 * it is text whose pixels a neighbour can claim, which is what happened when a
 * squeezed segment centred its label over its own padding (nocx-r9adx's
 * review). A control with no horizontal padding has a content box equal to its
 * border box, so this is the same assertion for a row that was never at risk;
 * a label that reaches past the content box is one the next ancestor's
 * clipping decides whether to cut — which is exactly how the rail cut
 * «Доступ к инструментам» without any element of its own saying so.
 */
async function expectNameFits(locator: ReturnType<Page['locator']>, where: string) {
  const box = await locator.evaluate((el) => {
    const rect = el.getBoundingClientRect()
    const style = getComputedStyle(el)
    const px = (value: string) => Number.parseFloat(value) || 0
    return {
      left: rect.left + px(style.borderLeftWidth) + px(style.paddingLeft),
      right: rect.right - px(style.borderRightWidth) - px(style.paddingRight),
    }
  })
  const words = await wordsOf(locator)
  expect(words.length, `${where}: no text to measure`).toBeGreaterThan(0)
  for (const word of words) {
    expect(word.lines, `${where}: «${word.word}» breaks inside the word`).toBe(1)
    expect(word.left, `${where}: «${word.word}» starts outside its control`).toBeGreaterThanOrEqual(
      box.left - 1,
    )
    expect(word.right, `${where}: «${word.word}» is cut at the control's edge`).toBeLessThanOrEqual(
      box.right + 1,
    )
  }
}

async function expectEveryRailRowFits(page: Page, where: string) {
  const rows = page.locator('.ui-grouped-nav__item > .ui-button')
  const count = await rows.count()
  expect(count, `${where}: settings rail is empty`).toBeGreaterThan(0)
  for (let i = 0; i < count; i++) {
    const row = rows.nth(i)
    // A row's own words AND its count badge are its content.
    const name = (await row.innerText()).split('\n')[0]
    await expectNameFits(row, `${where}: rail row «${name}»`)
  }
}

/** Open Connections → a new connection → the Authentication tab. */
async function openAuthenticationStep(page: Page, labels: { newConnection: string; next: string }) {
  await page.locator('.ui-grouped-nav__item[data-item="connections"]').click()
  const newConnection = page
    .getByRole('button', { name: labels.newConnection, exact: true })
    .first()
  await expect(newConnection).toBeVisible({ timeout: 10_000 })
  await newConnection.click()
  const editor = page.getByRole('dialog')
  await expect(editor).toBeVisible({ timeout: 10_000 })
  await editor.locator('#quick-connect-input').fill('deploy@example.test:2222')
  await editor.getByRole('button', { name: labels.next, exact: true }).click()
  return editor
}

test('Russian names fit their rows at 1024×768, and the controls still work', async ({ page }) => {
  await page.goto('/')
  await appReadyForInput(page)
  await promptReady(page)
  await page.keyboard.press('Meta+,')
  await settingsReady(page)
  await switchLanguage(page, 'ru')

  // 1. Every settings-rail name, at the width the rail actually has.
  await expectEveryRailRowFits(page, 'ru')

  // 2. The two rows the release report named open their pages — the name is a
  //    navigation control, not decoration.
  const toolAccess = page.locator('.ui-grouped-nav__item[data-item="agent-access"] > .ui-button')
  await expect(toolAccess).toContainText('Доступ к инструментам')
  await toolAccess.click()
  await expect(page.getByRole('heading', { name: 'Доступ к инструментам' })).toBeVisible({
    timeout: 10_000,
  })
  // The SELECTED row is the one with a weight bump, so it is the widest a
  // name gets: measured again now, not only before the click.
  await expectNameFits(toolAccess, 'ru: selected settings rail row «Доступ к инструментам»')

  const screenDetection = page.locator(
    '.ui-grouped-nav__item[data-item="screen-detection"] > .ui-button',
  )
  await expect(screenDetection).toContainText('Распознавание экрана')
  await screenDetection.click()
  // Screen detection is a page of tabs and states its own name in the rail
  // rather than in a heading.
  await expect(page.getByRole('tablist', { name: 'Разделы распознавания экрана' })).toBeVisible({
    timeout: 10_000,
  })
  await expectNameFits(screenDetection, 'ru: selected settings rail row «Распознавание экрана»')

  // 3. The connection editor's section rail: one word, one line.
  const editor = await openAuthenticationStep(page, {
    newConnection: '+ Новое подключение',
    next: 'Далее',
  })
  const authTab = editor.getByRole('tab', { name: 'Аутентификация', exact: true })
  await expect(authTab).toBeVisible({ timeout: 10_000 })
  await expectNameFits(authTab, 'ru: connection editor rail «Аутентификация»')

  // 4. The authentication method options: readable, whole words, and each one
  //    still answers a click.
  await authTab.click()
  const options = editor.locator('.ui-segmented-control__option')
  await expect(options).toHaveCount(5)
  for (let i = 0; i < 5; i++) {
    const option = options.nth(i)
    await expectNameFits(option, `ru: authentication option «${await option.innerText()}»`)
  }
  const keyboard = editor.locator('.ui-segmented-control__option').last()
  await expect(keyboard).toContainText('Интерактивная аутентификация')
  await keyboard.click()
  await expect(keyboard).toHaveAttribute('aria-checked', 'true')
})

test('the same names fit in English, at the same window', async ({ page }) => {
  await page.goto('/')
  await appReadyForInput(page)
  await promptReady(page)
  await page.keyboard.press('Meta+,')
  await settingsReady(page)

  await expectEveryRailRowFits(page, 'en')

  const editor = await openAuthenticationStep(page, {
    newConnection: '+ New connection',
    next: 'Next',
  })
  const authTab = editor.getByRole('tab', { name: 'Authentication', exact: true })
  await expect(authTab).toBeVisible({ timeout: 10_000 })
  await expectNameFits(authTab, 'en: connection editor rail «Authentication»')

  await authTab.click()
  const options = editor.locator('.ui-segmented-control__option')
  await expect(options).toHaveCount(5)
  for (let i = 0; i < 5; i++) {
    const option = options.nth(i)
    await expectNameFits(option, `en: authentication option «${await option.innerText()}»`)
  }
  await expect(options.last()).toContainText('Keyboard Interactive')
  await options.last().click()
  await expect(options.last()).toHaveAttribute('aria-checked', 'true')
})

/**
 * The other end of the same contract: the SMALLEST window the app opens
 * (640×480, `uistate.MinWindowWidth`/`MinWindowHeight`).
 *
 * A name that is drawn outside its own control is a name that lies about what
 * it does. At 1024×768 the labels fit and this could not happen; at 640 the
 * dialog is narrower than the five Russian method names need, and a segment
 * that shrinks below its own label spills the text into the neighbour's hit
 * area — measured on the review of nocx-r9adx: the segment was 40.4 px wide
 * and «Пароль» occupied 47 px, so its right 3.3 px sat over «Открытый ключ» and
 * clicking there chose the public-key method.
 *
 * So the assertion is the one a person's finger makes: take the RIGHT EDGE of
 * the password label's own text — not a point chosen from the segment — click
 * it, and require the password option to be the one selected. The neighbour
 * must not be. The name must also still be wholly inside its own option, which
 * is what makes the click and the label agree at every point between them.
 */
test.describe('at the narrowest window the app opens', () => {
  /** The last line box of an option's label: where its text really ends. */
  async function labelEdge(locator: ReturnType<Page['locator']>) {
    return locator.evaluate((el) => {
      const label = el.querySelector('.ui-segmented-control__label') ?? el
      const range = document.createRange()
      range.selectNodeContents(label)
      const rects = Array.from(range.getClientRects()).filter((r) => r.width > 0 && r.height > 0)
      if (rects.length === 0) return null
      // The rightmost line box is the one the eye reads as the label's edge.
      const last = rects.reduce((a, b) => (b.right > a.right ? b : a))
      return { x: last.right, y: last.top + last.height / 2 }
    })
  }

  test('a click on the edge of the password label chooses the password', async ({ page }) => {
    await page.goto('/')
    await appReadyForInput(page)
    await promptReady(page)
    await page.keyboard.press('Meta+,')
    await settingsReady(page)
    await switchLanguage(page, 'ru')

    // Opened at the default window, then shrunk to the app's minimum: a person
    // resizes this window while a dialog is up, and the dialog has to survive
    // it. Going through the settings rail at 640×480 would test the narrow
    // rail's own scrolling instead, which is a different surface's contract.
    const editor = await openAuthenticationStep(page, {
      newConnection: '+ Новое подключение',
      next: 'Далее',
    })
    const authTab = editor.getByRole('tab', { name: 'Аутентификация', exact: true })
    await expect(authTab).toBeVisible({ timeout: 10_000 })
    await authTab.click()

    await page.setViewportSize({ width: 640, height: 480 })
    // The resize is applied by the browser's own layout pass; wait for the
    // dialog to be narrower than the shrink before measuring, so the numbers
    // below come from the 640 layout and not from a frame in between.
    await expect
      .poll(async () => (await editor.boundingBox())?.width ?? 0, { timeout: 5_000 })
      .toBeLessThanOrEqual(640)

    const options = editor.locator('.ui-segmented-control__option')
    await expect(options).toHaveCount(5)
    for (let i = 0; i < 5; i++) {
      const option = options.nth(i)
      await expectNameFits(
        option,
        `ru at 640×480: authentication option «${await option.innerText()}»`,
      )
    }

    // AUTH_MODES order: Auto, Password, Public Key, Agent, Keyboard Interactive.
    // Named by its label, not by its position, so a reorder is a failure here
    // rather than a different test.
    const password = options.filter({ hasText: /^(Пароль|Password)$/ })
    const publicKey = options.filter({ hasText: /^(Открытый ключ|Public Key)$/ })
    await expect(password).toHaveCount(1)
    await expect(publicKey).toHaveCount(1)

    const edge = await labelEdge(password)
    expect(edge, 'ru at 640×480: the password label has no text to click').not.toBeNull()

    // One pixel inside the text, at its vertical middle: the last column of
    // pixels a person can see as «Пароль».
    const x = edge!.x - 1
    const y = edge!.y
    const owner = await page.evaluate(
      ({ x, y }) => {
        const hit = document.elementFromPoint(x, y)
        const option = hit?.closest('.ui-segmented-control__option')
        return option?.textContent?.trim() ?? null
      },
      { x, y },
    )
    expect(owner, `the point ${x},${y} on the password label's edge belongs to «${owner}»`).toMatch(
      /^(Пароль|Password)/,
    )

    await page.mouse.click(x, y)
    await expect(password).toHaveAttribute('aria-checked', 'true')
    await expect(publicKey).toHaveAttribute('aria-checked', 'false')
  })
})
