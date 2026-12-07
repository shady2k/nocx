import { expect, test, type Page } from '@playwright/test'
import { spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir, userInfo } from 'node:os'
import { join } from 'node:path'
import type { LifecycleChanged } from '../frontend/src/generated/lifecycle.changed'
import type { SessionsInventoryResult } from '../frontend/src/generated/sessions.inventory'
import { FakeOpenAI } from './fake-openai'
import { bindEndpoint, openControlPlane, promptReady, VaultBackend } from './harness'
import { configurePiHome } from './pi-home'
import { rpc, startSshd, stopSshd } from './sshd-fixture'
import { readStand } from './stand'

const command = 'sudo -A id -u'
const profile = 'Disposable sudo over SSH'

async function openProfile(page: Page): Promise<void> {
  await page.keyboard.press('Control+Shift+P')
  const search = page.locator('.quick-connect__search input')
  await expect(search).toBeVisible()
  await search.fill(profile)
  await expect(page.locator('.quick-connect__item', { hasText: profile })).toBeVisible()
  await page.keyboard.press('Enter')
}

test.use({ viewport: { width: 1280, height: 900 }, trace: 'off', video: 'off', screenshot: 'off' })

for (const source of ['user', 'assistant'] as const) {
  test(`an SSH tab relays a ${source} sudo challenge through its own dialog`, async ({ page }) => {
    const account = process.env.NOCX_E2E_SUDO_ACCOUNT
    const passwordFile = process.env.NOCX_E2E_SUDO_PASSWORD_FILE
    test.skip(!account || !passwordFile, 'requires the disposable Linux sudo fixture')
    test.setTimeout(120_000)
    if (!passwordFile) throw new Error('missing disposable password fixture')
    const user = userInfo()
    expect(process.platform).toBe('linux')
    expect(user.username).toBe(account)
    expect(user.uid).toBeGreaterThan(0)
    const password = readFileSync(passwordFile, 'utf8').trimEnd()
    const login = 'fixture-ssh-login-only'
    expect(/^[a-f0-9]{48}$/.test(password) && password !== login).toBe(true)
    const probe = spawnSync('/usr/bin/sudo', ['-k', '-n', 'id', '-u'], {
      encoding: 'utf8',
      env: { ...process.env, LC_ALL: 'C' },
    })
    expect(probe.status !== 0 && probe.stderr.includes('a password is required')).toBe(true)

    const fake = new FakeOpenAI()
    const root = mkdtempSync(join(tmpdir(), 'nocx-remote-sudo-'))
    const remoteHome = join(root, 'remote')
    mkdirSync(remoteHome, { mode: 0o700 })
    const backend = new VaultBackend(readStand().server, { root })
    const host = await startSshd({ home: remoteHome, cwd: remoteHome, args: ['-password', login] })
    try {
      await fake.start()
      const endpoint = await backend.start({
        ...configurePiHome(root, fake.baseUrl()),
        SHELL: '/bin/bash',
      })
      const ssh = join(backend.isolatedHome, '.ssh')
      mkdirSync(ssh, { recursive: true, mode: 0o700 })
      writeFileSync(join(ssh, 'known_hosts'), `${host.knownHosts}\n`)

      let pending: string | number | undefined
      let attempt: string | undefined
      let invocation: string | undefined
      let exitCode: number | undefined
      // Capture execution metadata only. The password response frame remains private.
      page.on('websocket', (socket) => {
        socket.on('framesent', ({ payload }) => {
          if (typeof payload !== 'string' || !payload.includes('lifecycle.submitAttempt')) return
          const frame = JSON.parse(payload) as {
            method?: string
            id?: number | string
            params?: { command?: string; source?: string }
          }
          if (
            frame.method === 'lifecycle.submitAttempt' &&
            frame.params?.command === command &&
            frame.params.source === source
          ) {
            pending = frame.id
          }
        })
        socket.on('framereceived', ({ payload }) => {
          if (typeof payload !== 'string') return
          const frame = JSON.parse(payload) as {
            method?: string
            id?: number | string
            result?: { id?: string; invocation?: string }
            params?: LifecycleChanged
          }
          if (pending !== undefined && frame.id === pending) {
            invocation = frame.result?.invocation
            attempt = frame.result?.id
            pending = undefined
          }
          const current = frame.params?.attempt
          if (frame.method === 'lifecycle.changed' && current && current.id === attempt) {
            exitCode = current.exitCode
          }
        })
      })

      const passphrase = 'disposable-remote-sudo-vault'
      const wire = await openControlPlane(endpoint.port, endpoint.token)
      try {
        await wire.call('vault.setup', { passphrase })
        const credentials = (await wire.call('secrets.savePassword', {
          password: login,
          name: 'Fixture SSH login',
        })) as { row: string }
        await wire.call('profiles.create', {
          type: 'ssh',
          name: profile,
          options: {
            host: host.host,
            port: host.port,
            user: account,
            auth: 'password',
            passwordSecret: credentials.row,
          },
        })
        await bindEndpoint(page, endpoint, '')
        await page.goto('/')
        await promptReady(page)
      } finally {
        wire.close()
      }

      const pane = page.locator('.pane.active')
      await openProfile(page)
      const consent = page.getByRole('dialog').filter({ hasText: 'Choose how nocx connects' })
      await expect(consent).toBeVisible({ timeout: 30_000 })
      await consent.getByRole('radio', { name: 'Helper' }).click()
      await consent.getByRole('button', { name: 'Continue' }).click()
      await expect(pane.getByTestId('connection-head')).toHaveAttribute('data-helper', 'serving', {
        timeout: 45_000,
      })
      const firstSshSession = await pane.getAttribute('data-session-id')
      expect(firstSshSession).toBeTruthy()
      // The first tab gave deployment consent. Open against the serving
      // helper, and prove this pane's PTY was forked on the host.
      await openProfile(page)
      await expect(pane).not.toHaveAttribute('data-session-id', firstSshSession!)
      await expect(pane).toHaveAttribute('data-session-id', /.+/)
      await promptReady(page)
      const sid = await pane.getAttribute('data-session-id')
      await expect
        .poll(async () => {
          const inventory = await rpc<SessionsInventoryResult>(
            page,
            endpoint,
            'sessions.inventory',
            {},
          )
          return inventory.sessions.some(
            (session) => session.hostSessionId.session === sid && session.launch !== undefined,
          )
        })
        .toBe(true)

      const input = page.locator('.pane.active .nocx-editor-input')
      if (source === 'assistant') {
        fake.setScript({
          chunks: ['I will check the remote identity.'],
          toolCalls: [{ name: 'session.run', id: 'call_remote_sudo', arguments: { command } }],
        })
        fake.setScript({ chunks: ['The remote check finished.'] })
        const indicator = page.locator('.pane.active .ui-mode-indicator:visible')
        if ((await indicator.getAttribute('data-target')) !== 'agent') {
          await page.keyboard.press('ControlOrMeta+Enter')
          await expect(indicator).toHaveAttribute('data-target', 'agent')
        }
        await input.fill('Run the remote sudo identity check.')
        await page.keyboard.press('Enter')
        const approval = page.getByRole('dialog', { name: 'This action needs your approval' })
        await expect(approval).toContainText(command, { timeout: 45_000 })
        await approval.getByRole('button', { name: 'Allow once' }).click()
      } else {
        await input.fill(command)
        await page.keyboard.press('Enter')
      }

      await expect.poll(() => invocation).toBe('protected')
      const card = page.getByRole('form', { name: 'Sudo password' })
      await expect(card).toContainText(command, { timeout: 20_000 })
      await expect(card).toContainText(host.host)
      await expect(card).toContainText('Unverified')
      const label = card.getByLabel('Sudo password')
      await expect(label).toHaveAttribute('type', 'password')
      await label.fill(login)
      await card.getByRole('button', { name: 'Submit' }).click()
      await expect(label).toBeVisible()
      await expect(label).toBeEnabled()
      await expect(label).toHaveValue('')
      await label.fill(password)
      await card.getByRole('button', { name: 'Submit' }).click()
      await expect(card).toHaveCount(0)
      if (source === 'assistant')
        await expect(page.getByText('The remote check finished.')).toBeVisible()
      await expect.poll(() => exitCode).toBe(0)
      expect(Boolean(attempt && pending === undefined)).toBe(true)
      const text = [
        await page.locator('body').innerText(),
        JSON.stringify(fake.requests()),
        readFileSync(backend.logFile, 'utf8'),
      ]
      expect(text.some((value) => value.includes(password))).toBe(false)
    } finally {
      backend.stop({ preserveLogs: false })
      await stopSshd(host)
      await fake.stop()
      rmSync(root, { recursive: true, force: true })
    }
  })
}
