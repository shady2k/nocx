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
 * The control's own border box is the boundary a person can see: the text is
 * this control's content, and a label that reaches past it is one the next
 * ancestor's clipping decides whether to cut — which is exactly how the rail
 * cut «Доступ к инструментам» without any element of its own saying so.
 */
async function expectNameFits(locator: ReturnType<Page['locator']>, where: string) {
  const box = await locator.evaluate((el) => {
    const rect = el.getBoundingClientRect()
    return { left: rect.left, right: rect.right }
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
