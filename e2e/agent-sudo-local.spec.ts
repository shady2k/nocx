/**
 * Linux acceptance against the real renderer, coordinator, PTY helper and
 * system sudo. Only the agent model response is scripted.
 *
 * Opt in inside the dedicated test account. The default suite has neither a
 * disposable sudo policy nor a password fixture and must never prompt for a
 * developer credential.
 */
import { expect, test, type Page } from '@playwright/test'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { hostname, tmpdir, userInfo } from 'node:os'
import { join } from 'node:path'
import { FakeOpenAI } from './fake-openai'
import { appReadyForInput, bindEndpoint, ensureAssistantVault, VaultBackend } from './harness'
import { configurePiHome } from './pi-home'
import { readStand } from './stand'

const command = 'sudo id -u'
const question = 'Run the local sudo identity check.'
const requestMethod = 'session.sudoPasswordRequested'
const closedMethod = 'session.sudoPasswordClosed'

interface WireMessage {
  method?: string
  id?: string | number
  params?: {
    command?: string
    source?: string
    attemptId?: string
    host?: string
    requestId?: string
    reason?: string
  }
  result?: { id?: string }
}

function observeSudoPrompt(page: Page): {
  attemptID?: string
  prompt?: { attemptId?: string; host?: string; requestId?: string }
  closed?: { requestId?: string; reason?: string }
} {
  const observed: ReturnType<typeof observeSudoPrompt> = {}
  page.on('websocket', (socket) => {
    let submitID: WireMessage['id']
    socket.on('framesent', ({ payload }) => {
      if (typeof payload !== 'string' || !payload.includes('lifecycle.submitAttempt')) return
      const { method, id, params } = JSON.parse(payload) as WireMessage
      if (
        method === 'lifecycle.submitAttempt' &&
        params?.command === command &&
        params.source === 'assistant'
      ) {
        submitID = id
      }
    })
    socket.on('framereceived', ({ payload }) => {
      if (typeof payload !== 'string') return
      const { method, id, result, params } = JSON.parse(payload) as WireMessage
      if (submitID !== undefined && id === submitID && typeof result?.id === 'string') {
        observed.attemptID = result.id
        submitID = undefined
      }
      if (method === requestMethod) {
        observed.prompt = {
          attemptId: params?.attemptId,
          host: params?.host,
          requestId: params?.requestId,
        }
      }
      if (method === closedMethod) {
        observed.closed = { requestId: params?.requestId, reason: params?.reason }
      }
    })
  })
  return observed
}

// No failure-context fixture here: it can persist backend logs and DOM
// snapshots. Leave trace, video and screenshots off even when the test fails.
test.use({ viewport: { width: 1280, height: 900 }, trace: 'off', video: 'off', screenshot: 'off' })

test('an approved local sudo shows a masked card and Cancel closes it', async ({ page }) => {
  const account = process.env.NOCX_E2E_SUDO_ACCOUNT
  test.skip(!account, 'requires the disposable Linux sudo acceptance account')
  test.setTimeout(180_000)
  const user = userInfo()
  expect(process.platform).toBe('linux')
  expect(user.username).toBe(account)
  expect(user.uid).toBeGreaterThan(0)
  const pi = spawnSync('pi', ['--version'], { stdio: 'ignore' })
  expect(pi.status === 0, 'the test account can run the real pi harness').toBe(true)
  const sudo = spawnSync('/usr/bin/sudo', ['-k', '-n', 'id', '-u'], {
    encoding: 'utf8',
    env: { ...process.env, LC_ALL: 'C' },
  })
  expect(
    sudo.status !== 0 && sudo.stderr.includes('a password is required'),
    'system sudo requires authentication for id -u',
  ).toBe(true)

  const fake = new FakeOpenAI()
  const root = mkdtempSync(join(tmpdir(), 'nocx-e2e-sudo-'))
  const backend = new VaultBackend(readStand().server, { root })
  try {
    await fake.start()
    const endpoint = await backend.start({
      ...configurePiHome(root, fake.baseUrl()),
      SHELL: '/bin/bash',
    })
    const observed = observeSudoPrompt(page)
    await bindEndpoint(page, endpoint, '')
    await page.goto('/')
    const tab = page.locator('.nocx-tab-title').first()
    await expect(tab).not.toHaveText('', { timeout: 15_000 })
    await appReadyForInput(page)
    await ensureAssistantVault(page, endpoint, 'disposable-sudo-test-vault-password')
    await tab.click()
    fake.setScript({
      chunks: ['I will check the local identity.'],
      toolCalls: [{ name: 'session.run', id: 'call_local_sudo', arguments: { command } }],
    })
    fake.setScript({ chunks: ['The check finished.'] })

    const input = page.locator('.pane.active .nocx-editor-input')
    await input.click()
    const indicator = page.locator('.pane.active .ui-mode-indicator:visible')
    if ((await indicator.getAttribute('data-target')) !== 'agent') {
      await page.keyboard.press('ControlOrMeta+Enter')
      await expect(indicator).toHaveAttribute('data-target', 'agent')
    }
    await input.fill(question)
    await page.keyboard.press('Enter')

    const approval = page.getByRole('dialog', { name: 'This action needs your approval' })
    await expect(approval).toContainText(command, { timeout: 60_000 })
    await approval.getByRole('button', { name: 'Allow once' }).click()
    await expect
      .poll(() => Boolean(observed.attemptID), {
        message: 'lifecycle.submitAttempt returned the server attempt ID',
        timeout: 30_000,
      })
      .toBe(true)
    await expect
      .poll(
        () => {
          const prompt = observed.prompt
          return Boolean(
            prompt && prompt.attemptId === observed.attemptID && prompt.host === hostname(),
          )
        },
        {
          message: 'the renderer received a typed sudo request for the server attempt and its host',
          timeout: 15_000,
        },
      )
      .toBe(true)
    const card = page.getByRole('form', { name: 'Sudo password' })
    await expect(card).toContainText(`${account}@${hostname()}`)
    await expect(card.getByLabel('Sudo password')).toHaveAttribute('type', 'password')
    await card.getByRole('button', { name: 'Cancel' }).click()
    await expect(card).toHaveCount(0)
    await expect
      .poll(() => observed.closed)
      .toEqual({
        requestId: observed.prompt?.requestId,
        reason: 'cancelled',
      })
  } finally {
    await page.close()
    backend.stop({ preserveLogs: false })
    await fake.stop()
    rmSync(root, { recursive: true, force: true })
  }
})
