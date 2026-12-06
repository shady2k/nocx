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
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { hostname, tmpdir, userInfo } from 'node:os'
import { join } from 'node:path'
import { FakeOpenAI } from './fake-openai'
import { appReadyForInput, bindEndpoint, ensureAssistantVault, VaultBackend } from './harness'
import { configurePiHome } from './pi-home'
import { readStand } from './stand'
import { rpc } from './sshd-fixture'
import type { LifecycleChanged } from '../frontend/src/generated/lifecycle.changed'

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
  exitCode?: number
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
      if (method === 'lifecycle.changed') {
        const attempt = (params as LifecycleChanged | undefined)?.attempt
        if (attempt && attempt.id === observed.attemptID) observed.exitCode = attempt.exitCode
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

for (const action of ['cancel', 'retry'] as const) {
  test(`an approved local sudo uses its masked card for ${action}`, async ({ page }) => {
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
            message:
              'the renderer received a typed sudo request for the server attempt and its host',
            timeout: 15_000,
          },
        )
        .toBe(true)
      const card = page.getByRole('form', { name: 'Sudo password' })
      await expect(card).toContainText(`${account}@${hostname()}`)
      await expect(card.getByLabel('Sudo password')).toHaveAttribute('type', 'password')
      await expect(card).toContainText(command)
      if (action === 'retry') {
        const passwordFile = process.env.NOCX_E2E_SUDO_PASSWORD_FILE
        if (!passwordFile) throw new Error('the disposable account has no password fixture')
        const password = readFileSync(passwordFile, 'utf8').trimEnd()
        const wrong = `wrong-${password}`
        if (!/^[a-f0-9]{48}$/.test(password)) throw new Error('invalid disposable password fixture')
        const firstRequest = observed.prompt?.requestId
        const field = card.getByLabel('Sudo password')
        const originalMode = await indicator.getAttribute('data-target')
        const enterPassword = async (value: string) => {
          await field.click()
          await page.keyboard.press('ControlOrMeta+Enter')
          await expect(indicator).toHaveAttribute('data-target', originalMode ?? 'agent')
          await expect(field).toBeFocused()
          try {
            await page.keyboard.type(value)
          } catch {
            throw new Error('Chromium could not type into the password field')
          }
          expect((await field.inputValue()) === value, 'the field received every keystroke').toBe(
            true,
          )
          await field.press('Enter')
        }
        await enterPassword(wrong)
        await expect
          .poll(() =>
            Boolean(observed.prompt?.requestId && observed.prompt.requestId !== firstRequest),
          )
          .toBe(true)
        expect(observed.prompt?.attemptId).toBe(observed.attemptID)
        await expect(field).toHaveValue('')
        await enterPassword(password)
        await expect(card).toHaveCount(0)
        await expect.poll(() => observed.exitCode).toBe(0)
        await expect(page.getByText('The check finished.')).toBeVisible()
        const exposed = [
          await page.locator('body').innerText(),
          await input.textContent(),
          JSON.stringify(fake.requests()),
          readFileSync(backend.logFile, 'utf8'),
          readFileSync(backend.helperLogFile, 'utf8'),
        ].some((text) => text?.includes(password))
        expect(
          exposed,
          'the password is absent from renderer output, agent requests and logs',
        ).toBe(false)
        return
      }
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
}

test('the release backend serves a refusal when its local helper cannot install', async ({
  page,
}) => {
  test.skip(!process.env.NOCX_E2E_SUDO_ACCOUNT, 'requires the disposable Linux sudo account')
  const root = mkdtempSync(join(tmpdir(), 'nocx-e2e-sudo-no-helper-'))
  const backend = new VaultBackend(readStand().server, { root })
  try {
    const nocx = join(root, 'home', '.nocx')
    mkdirSync(nocx, { recursive: true })
    writeFileSync(join(nocx, 'helper'), '')
    const endpoint = await backend.start()
    await bindEndpoint(page, endpoint, '')
    await page.goto('/')
    await expect(
      rpc(page, endpoint, 'session.sudoPasswordResolved', {
        requestId: 'aaaaaaaaaaaaaaaaaaaaaaaaaa',
        outcome: 'cancel',
      }),
    ).rejects.toThrow('Sudo password entry is unavailable')
    await expect(rpc(page, endpoint, 'open', { cols: 80, rows: 24 })).rejects.toThrow(
      'Reinstall or update nocx',
    )
  } finally {
    await page.close()
    backend.stop({ preserveLogs: false })
    rmSync(root, { recursive: true, force: true })
  }
})
