/**
 * The command-completion preference is gone.
 *
 * A profile that still carries the old `terminal.completionMode: "shell"` key
 * must load without error and launch new shells in the nocx editor, changing
 * another setting and restarting must not resurrect or migrate that key, and
 * the emergency native-input chord still hands the keyboard to the shell.
 */
import { mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import type { Page } from '@playwright/test'
import {
  VaultBackend,
  appReadyForInput,
  bindResolvableEndpoint,
  documentDir,
  endDaemonsUnder,
  expect,
  openControlPlane,
  promptReady,
  settingsReady,
  standalone as test,
  switchLanguage,
} from './harness'
import { readStand } from './stand'

const pane = (page: Page) => page.locator('.pane.active')
const editor = (page: Page) => pane(page).locator('.nocx-editor-input')
const grid = (page: Page) => pane(page).getByRole('grid', { name: 'Terminal output' })
const completion = (page: Page) =>
  page.locator('.ui-floating-panel[data-variant="completion"]').filter({ visible: true })
const draft = 'cat ~/nocx-completion-'
const oldKey = 'terminal.completionMode'

async function openTerminalSettings(page: Page) {
  await page.locator('.ui-grouped-nav__item[data-item="Terminal"]').click()
  await expect(page.locator('.ui-settings-row[data-key="terminal.scrollbackLines"]')).toBeVisible()
}

async function closeSettings(page: Page) {
  await page
    .getByRole('tab', { name: /\bSettings Close tab$/ })
    .getByRole('button', { name: 'Close tab', exact: true })
    .click()
}

async function openLocalTab(page: Page) {
  await page.keyboard.press('Control+Shift+P')
  await expect(page.locator('.quick-connect__item').first()).toContainText('Local shell')
  await page.keyboard.press('Enter')
}

async function settledHome(page: Page, home: string) {
  await expect(pane(page).locator('.nocx-editor-context .ui-prompt-context')).toHaveAttribute(
    'title',
    home,
  )
}

async function snapshotValues(port: number, token: string) {
  const wire = await openControlPlane(port, token)
  try {
    const snapshot = (await wire.call('settings.getSnapshot', {})) as {
      values: Record<string, unknown>
    }
    return snapshot.values
  } finally {
    wire.close()
  }
}

function savedValues(home: string): Record<string, unknown> {
  const doc = JSON.parse(readFileSync(join(documentDir(home), 'settings.json'), 'utf8')) as {
    values?: Record<string, unknown>
  }
  return doc.values ?? {}
}

test('the removed completion setting is absent, old profiles launch in nocx mode, and the native chord escapes', async ({
  page,
}) => {
  test.setTimeout(120_000)
  const root = mkdtempSync(join(tmpdir(), 'nocx-completion-mode-'))
  const home = join(root, 'home')
  mkdirSync(home, { recursive: true, mode: 0o700 })
  const settingsDir = documentDir(realpathSync.native(home))
  mkdirSync(settingsDir, { recursive: true })
  writeFileSync(
    join(settingsDir, 'settings.json'),
    JSON.stringify({
      schemaVersion: 1,
      values: { [oldKey]: 'shell' },
      secretRefs: {},
    }),
  )
  const backend = new VaultBackend(readStand().server, { root })
  try {
    let endpoint = await backend.start()
    writeFileSync(join(backend.isolatedHome, 'nocx-completion-fixture.txt'), 'fixture\n')
    writeFileSync(join(backend.isolatedHome, 'nocx-completion-other.txt'), '')
    await bindResolvableEndpoint(page, async () => ({
      ok: true,
      host: '127.0.0.1',
      ...endpoint,
      kind: '',
      message: '',
      remedy: '',
    }))

    await page.goto('/')
    await promptReady(page)
    await settledHome(page, backend.isolatedHome)

    // The stale saved value does not move the new shell off the nocx editor.
    await expect(editor(page)).toBeVisible()
    await page.keyboard.type(draft)
    await expect(editor(page)).toContainText(draft)
    await page.keyboard.press('Tab')
    await expect(completion(page)).toContainText('nocx-completion-fixture.txt')
    await page.keyboard.press('Escape')

    // The emergency chord still latches native input.
    await page.keyboard.press('ControlOrMeta+Shift+.')
    await expect(editor(page)).toBeHidden()
    await expect(pane(page).locator('.ui-terminal-input')).toBeFocused()
    await page.keyboard.type("printf '%s_%s_%s\\n' NATIVE ESCAPE OK")
    await expect(grid(page)).not.toContainText('NATIVE_ESCAPE_OK')
    await page.keyboard.press('Enter')
    await expect(grid(page)).toContainText('NATIVE_ESCAPE_OK')

    // The setting is gone from Settings in both languages.
    await page.keyboard.press('Meta+,')
    await settingsReady(page)
    await openTerminalSettings(page)
    await expect(page.locator(`[data-key="${oldKey}"]`)).toHaveCount(0)
    await switchLanguage(page, 'ru')
    await openTerminalSettings(page)
    await expect(page.locator(`[data-key="${oldKey}"]`)).toHaveCount(0)
    await switchLanguage(page, 'en')

    // Changing another setting persists without carrying the stale key along.
    await page.locator('.ui-grouped-nav__item[data-item="Interface"]').click()
    const theme = page.locator('.ui-settings-row[data-key="ui.theme"] select')
    await expect(theme).toBeVisible()
    await theme.selectOption('light')
    await expect
      .poll(async () => (await snapshotValues(endpoint.port, endpoint.token))['ui.theme'])
      .toBe('light')
    await expect
      .poll(async () => (await snapshotValues(endpoint.port, endpoint.token))[oldKey])
      .toBeUndefined()
    await expect.poll(() => savedValues(backend.isolatedHome)['ui.theme']).toBe('light')
    await expect.poll(() => savedValues(backend.isolatedHome)[oldKey]).toBeUndefined()
    await closeSettings(page)
    await appReadyForInput(page)

    // Restart: the changed setting survives and a fresh local shell still opens
    // in the nocx editor rather than the old shell mode.
    endpoint = await backend.restart()
    const values = await snapshotValues(endpoint.port, endpoint.token)
    expect(values['ui.theme']).toBe('light')
    expect(values[oldKey]).toBeUndefined()
    expect(savedValues(backend.isolatedHome)['ui.theme']).toBe('light')
    expect(savedValues(backend.isolatedHome)[oldKey]).toBeUndefined()
    await page.reload()
    await appReadyForInput(page)
    await openLocalTab(page)
    await promptReady(page)
    await settledHome(page, backend.isolatedHome)
    await expect(editor(page)).toBeVisible()
    await expect(editor(page)).toBeEmpty()
    await page.keyboard.type(draft)
    await expect(editor(page)).toContainText(draft)
    await page.keyboard.press('Tab')
    await expect(completion(page)).toContainText('nocx-completion-fixture.txt')
  } finally {
    backend.stop()
    if (backend.helperLogFile) await endDaemonsUnder(backend.isolatedHome)
    rmSync(root, { recursive: true, force: true })
  }
})
