import {
  appReadyForInput,
  expectToast,
  openControlPlane,
  recordToasts,
  promptReady,
  test,
  expect,
  settingsReady,
  switchLanguage,
} from './harness'
import { readStand } from './stand'

// Stage 3 close gate (nocx-dej6.3, owner's ru-l10n plan step 10): switching
// ui.language to Русский re-renders the settings surface without a restart —
// the design's story 1. Everything asserted here is a REAL ru string the
// catalogues carry: the search placeholder (settings.search.ph), a rail
// section title (settings.section.* via the Go-minted sectionKey), and the
// reset-to-default title. English fallbacks spell the same controls, so a
// regression that renders English reads as an English-string assertion
// failing, never as a silent pass.
//
// Language is a persisted setting on the shared stand. The harness restores
// English before each test starts, including after a test that left Russian.

test.describe('when the shared stand has Russian saved', () => {
  test.beforeAll(async () => {
    const { port, token } = readStand()
    const wire = await openControlPlane(port, token)
    try {
      await wire.call('settings.set', { key: 'ui.language', value: 'ru' })
    } finally {
      wire.close()
    }
  })

  test('the next test starts in English with just the terminal tab', async ({ page }) => {
    await page.goto('/')
    await appReadyForInput(page)
    const tabs = page.getByRole('tablist', { name: 'Terminal tabs' })
    await expect(tabs.getByRole('button', { name: 'New tab', exact: true })).toBeVisible()
    await expect(tabs.getByRole('tab')).toHaveCount(1)
  })
})

test('switching the language to Russian re-renders settings in Russian', async ({ page }) => {
  await page.goto('/')
  await appReadyForInput(page)
  await promptReady(page)
  await page.keyboard.press('Meta+,')
  await settingsReady(page)
  await expect(page.getByPlaceholder('Search settings…')).toBeVisible()
  await expect(page.getByRole('tablist', { name: 'Terminal tabs' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'New tab', exact: true })).toBeVisible()

  // Open the Interface section where ui.language lives.
  // Generated sections take the Go section name verbatim: the rail item id
  // is the declaration's Section string, capital I and all.
  await page.locator('.ui-grouped-nav__item[data-item="Interface"]').click()

  // The language select: a setting row whose declaration key is ui.language.
  const languageRow = page.locator('[data-key="ui.language"]')
  await expect(languageRow).toBeVisible()

  // The switch, through the harness helper: it waits for the interface to be
  // SPEAKING Russian rather than for the select to have taken the click.
  await switchLanguage(page, 'ru')

  // The surface re-renders in Russian WITHOUT a reload: the search placeholder
  // is the settings chrome the stage translated, and Interface's own group
  // heading ("application" → Приложение) resolves through the catalogue.
  const search = page.getByPlaceholder('Поиск настроек…')
  await expect(page.getByRole('tablist', { name: 'Вкладки терминала' })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Новая вкладка', exact: true })).toBeVisible()
  await expect(page.locator('.ui-grouped-nav__heading').first()).toContainText(
    /Приложение|Ассистент|История|Интерфейс|Терминал/,
  )

  // A ru catalogue value arrived through the wire: the language row's own
  // label resolves from settings.ui.language.label.
  await expect(languageRow).toContainText('Язык')

  // ── The FROZEN SURFACES (nocx-dej6.3.8's review) ──────────────────────
  //
  // Four places held the language the window STARTED in, because their words
  // were resolved once — at module evaluation, at mount, or in a setup-time
  // array — instead of at render. Each is read here while the language is
  // already Russian, which is the state a person who starts in Russian is in
  // and the state no reload can hide.

  // 1. The activity rail's names. They are build-time descriptors, and the
  //    sidebar outlives a language switch (it is remounted per connection,
  //    not per language).
  await expect(page.locator('button[data-view="files"]')).toHaveAttribute('aria-label', 'Файлы')
  // The bell's name carries its UNREAD COUNT when it has one — the rail puts
  // the number in the accessible name so a keyboard user hears it. The stand is
  // shared and other tests leave notifications behind, so the count is not the
  // spec's to predict: what is asserted is the Russian title, and, when a count
  // is there, that the count's own words are Russian too. (Asserting the bare
  // title is what failed #745 in both browsers: «Уведомления — 37
  // непрочитанных» against «Уведомления».)
  await expect(page.locator('button[data-view="notifications"]')).toHaveAttribute(
    'aria-label',
    /^Уведомления( — \d+ непрочитанное| — \d+ непрочитанных)?$/,
  )

  // 2. The notification matrix's headers. They used to be the two halves of
  //    the English cell label, cut on " → "; they are catalogue keys now, so
  //    a column reads Russian and a row does too.
  await search.fill('notifications')
  const matrix = page.locator('.ui-toggle-matrix').first()
  await expect(matrix).toBeVisible({ timeout: 10_000 })
  await expect(matrix.locator('.ui-toggle-matrix__column').first()).toHaveText('Баннер ОС')
  await expect(matrix.locator('.ui-toggle-matrix__row-header').first()).toContainText(
    'Команда завершена',
  )
  await search.fill('')

  // A person can switch back to English without reloading either.
  await switchLanguage(page, 'en')
  await expect(page.locator('button[data-view="files"]')).toHaveAttribute('aria-label', 'Files')
})

test('inline SSH explains the OpenSSH fallback in each language', async ({ page }) => {
  await recordToasts(page)
  await page.goto('/')
  await appReadyForInput(page)
  await promptReady(page)

  const terminalTab = page.locator('.nocx-tab[aria-selected="true"]').first()
  const terminalId = await terminalTab.getAttribute('data-pane-id')
  const editor = page.locator('.pane.active .nocx-editor-input')
  // The proxy exits immediately. This exercises the inline SSH decision and
  // the real toast without opening a remote connection.
  const command = 'ssh -o ProxyCommand=false 127.0.0.1'
  for (const [locale, message] of [
    ['en', 'Running with OpenSSH: The host uses ProxyCommand'],
    ['ru', 'Запуск через OpenSSH: Хост использует ProxyCommand'],
  ] as const) {
    if (locale === 'ru') {
      await switchLanguage(page, locale)
      await page.locator(`.nocx-tab[data-pane-id="${terminalId}"]`).click()
      await promptReady(page)
    }
    await editor.click()
    await editor.pressSequentially(command)
    await editor.press('Enter')
    await expectToast(page, message)
  }
})
