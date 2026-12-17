import { appendFileSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import type { Page } from '@playwright/test'
import {
  VaultBackend,
  bindResolvableEndpoint,
  endDaemonsUnder,
  expect,
  openControlPlane,
  promptReady,
  settingsReady,
  standalone as test,
  switchLanguage,
} from './harness'
import { readStand } from './stand'

const key = 'terminal.completionMode'
const pane = (page: Page) => page.locator('.pane.active')
const editor = (page: Page) => pane(page).locator('.nocx-editor-input')
const grid = (page: Page) => pane(page).getByRole('grid', { name: 'Terminal output' })
const completion = (page: Page) =>
  page.locator('.ui-floating-panel[data-variant="completion"]').filter({ visible: true })
const draft = 'cat ~/nocx-completion-'
const shellPrefix = 'cat ~/nocx-completion-fi'
const nativePrompt = 'nocx-fixture-prompt>'

async function terminalSettings(page: Page) {
  await page.keyboard.press('Meta+,')
  await settingsReady(page)
  await page.locator('.ui-grouped-nav__item[data-item="Terminal"]').click()
  const row = page.locator(`[data-key="${key}"]`)
  await expect(row).toBeVisible()
  return row
}

async function openLocalTab(page: Page) {
  await page.keyboard.press('Control+Shift+P')
  await expect(page.locator('.quick-connect__item').first()).toContainText('Local shell')
  await page.keyboard.press('Enter')
}

async function closeSettings(page: Page) {
  await page
    .getByRole('tab', { name: /\bSettings Close tab$/ })
    .getByRole('button', { name: 'Close tab', exact: true })
    .click()
}

async function focusSession(page: Page, sessionId: string) {
  const tabId = await page
    .locator(`.pane[data-session-id="${sessionId}"]`)
    .getAttribute('aria-labelledby')
  await page.locator(`[id="${tabId}"]`).click()
}

test('the completion choice applies to new shells and survives a restart', async ({ page }) => {
  test.setTimeout(120_000)
  const root = mkdtempSync(join(tmpdir(), 'nocx-completion-mode-'))
  const backend = new VaultBackend(readStand().server, { root })
  try {
    let endpoint = await backend.start()
    const home = backend.isolatedHome
    appendFileSync(join(home, '.bashrc'), `\nPS1='${nativePrompt} '\n`)
    appendFileSync(join(home, '.zshrc'), `\nPROMPT='${nativePrompt} '\n`)
    const fishConfig = join(home, '.config', 'fish')
    mkdirSync(fishConfig, { recursive: true })
    appendFileSync(
      join(fishConfig, 'config.fish'),
      `\nfunction fish_prompt\n  printf '%s ' '${nativePrompt}'\nend\n`,
    )
    writeFileSync(join(home, 'nocx-completion-fixture.txt'), 'SHELL_COMPLETION_REACHED_THE_FILE\n')
    writeFileSync(join(home, 'nocx-completion-other.txt'), '')
    await bindResolvableEndpoint(page, async () => ({
      ok: true,
      host: '127.0.0.1',
      ...endpoint,
      kind: '',
      message: '',
      remedy: '',
    }))
    let disconnect: (() => Promise<void>) | undefined
    const reattached = new Set<string>()
    await page.routeWebSocket('**/session*', (socket) => {
      const server = socket.connectToServer()
      disconnect = () => socket.close({ code: 1012, reason: 'test reconnect' })
      const attaching = new Map<number, string>()
      socket.onMessage((message) => {
        if (typeof message === 'string') {
          const { id, method, params } = JSON.parse(message)
          if (method === 'attach') attaching.set(id, params.sessionId)
        }
        server.send(message)
      })
      server.onMessage((message) => {
        if (typeof message === 'string') {
          const { id, result } = JSON.parse(message)
          const sessionId = attaching.get(id)
          if (sessionId !== undefined) {
            attaching.delete(id)
            if (result) reattached.add(sessionId)
          }
        }
        socket.send(message)
      })
    })
    await page.goto('/')
    await promptReady(page)
    const firstSession = (await pane(page).getAttribute('data-session-id'))!
    await page.keyboard.type(draft)
    await expect(editor(page)).toContainText(draft)
    await page.keyboard.press('Tab')
    await expect(completion(page)).toContainText('nocx-completion-fixture.txt')
    await page.keyboard.press('Escape')

    const row = await terminalSettings(page)
    await expect(row).toContainText(
      'Applies to new sessions. In Shell mode, your shell edits the command line and handles Tab.',
    )
    const select = row.getByRole('combobox')
    await expect(select).toHaveValue('nocx')
    await select.selectOption('shell')
    const savedMode = async () => {
      const wire = await openControlPlane(endpoint.port, endpoint.token)
      try {
        const snapshot = (await wire.call('settings.getSnapshot', {})) as {
          values: Record<string, unknown>
        }
        return snapshot.values[key]
      } finally {
        wire.close()
      }
    }
    await expect.poll(savedMode).toBe('shell')
    await switchLanguage(page, 'ru')
    await page.locator('.ui-grouped-nav__item[data-item="Terminal"]').click()
    await expect(row).toContainText(
      'Действует в новых сессиях. В режиме „Оболочка“ строку редактирует и Tab обрабатывает сама оболочка.',
    )
    await expect(select.locator('option[value="shell"]')).toHaveText('Оболочка')
    await switchLanguage(page, 'en')
    await closeSettings(page)
    await promptReady(page)
    await expect(editor(page)).toContainText(draft)

    reattached.delete(firstSession)
    await disconnect!()
    await expect.poll(() => reattached.has(firstSession)).toBe(true)
    await expect(pane(page)).toHaveAttribute('data-session-id', firstSession)
    await promptReady(page)
    await expect(editor(page)).toContainText(draft)
    await page.keyboard.press('Tab')
    await expect(completion(page)).toContainText('nocx-completion-fixture.txt')
    await page.keyboard.press('Escape')

    await openLocalTab(page)
    await expect(page.locator('.nocx-tab')).toHaveCount(2)
    await expect(pane(page)).not.toHaveAttribute('data-session-id', firstSession)
    await expect(pane(page)).toHaveAttribute('data-session-id', /\S+/)
    const shellSession = (await pane(page).getAttribute('data-session-id'))!
    await expect(pane(page).locator('.ui-terminal-input')).toBeFocused()
    await expect(editor(page)).toBeHidden()
    await expect(grid(page)).toContainText(nativePrompt)
    await page.keyboard.type(shellPrefix)
    await expect(grid(page)).toContainText(shellPrefix)
    await page.keyboard.press('Tab')
    await expect(grid(page)).toContainText('nocx-completion-fixture.txt')
    await expect(completion(page)).toHaveCount(0)
    await page.keyboard.press('Enter')
    await expect(grid(page)).toContainText('SHELL_COMPLETION_REACHED_THE_FILE')

    await page.keyboard.type(
      `sh -c 'printf "\\033[?1049h\\033[HTUI_%s\\n" READY; read key; printf "\\033[?1049lTUI_KEY_%s\\n" "$key"'`,
    )
    await page.keyboard.press('Enter')
    await expect(grid(page)).toContainText('TUI_READY')
    await page.keyboard.type('q')
    await page.keyboard.press('Enter')
    await expect(grid(page)).toContainText('TUI_KEY_q')

    endpoint = await backend.restart()
    await page.reload()
    await expect(pane(page)).toHaveAttribute('data-session-id', shellSession, { timeout: 30_000 })
    await expect(pane(page).locator('.ui-terminal-input')).toBeFocused()
    await expect(editor(page)).toBeHidden()
    await expect.poll(savedMode).toBe('shell')
    await focusSession(page, firstSession)
    await expect(pane(page)).toHaveAttribute('data-session-id', firstSession)
    await promptReady(page)

    await terminalSettings(page)
    await select.selectOption('nocx')
    await expect.poll(savedMode).toBe('nocx')
    await closeSettings(page)
    await openLocalTab(page)
    await expect(page.locator('.nocx-tab')).toHaveCount(3)
    await expect(pane(page)).not.toHaveAttribute('data-session-id', firstSession)
    await expect(pane(page)).not.toHaveAttribute('data-session-id', shellSession)
    await promptReady(page)
    await expect(pane(page)).toHaveAttribute('data-session-id', /\S+/)
    await expect(editor(page)).toBeEmpty()
    await page.keyboard.type(draft)
    await expect(editor(page)).toContainText(draft)
    await page.keyboard.press('Tab')
    await expect(completion(page)).toContainText('nocx-completion-fixture.txt')
    await page.keyboard.press('Escape')
    await focusSession(page, shellSession)
    await expect(pane(page)).toHaveAttribute('data-session-id', shellSession)
    await expect(pane(page).locator('.ui-terminal-input')).toBeFocused()
    await expect(editor(page)).toBeHidden()
  } finally {
    backend.stop()
    if (backend.helperLogFile) await endDaemonsUnder(backend.isolatedHome)
    rmSync(root, { recursive: true, force: true })
  }
})
