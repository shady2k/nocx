import { expect, type Locator, type Page } from '@playwright/test'
import { spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir, userInfo } from 'node:os'
import { join } from 'node:path'
import type { LifecycleChanged } from '../frontend/src/generated/lifecycle.changed'
import type { SessionsInventoryResult } from '../frontend/src/generated/sessions.inventory'
import type { SshdFixture } from './sshd-fixture'
import { FakeOpenAI } from './fake-openai'
import {
  standalone as test,
  bindEndpoint,
  openControlPlane,
  promptReady,
  VaultBackend,
  type BackendEndpoint,
} from './harness'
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

// ── the disposable fixture ────────────────────────────────────────────
//
// One account whose login and sudo passwords differ, a real sshd in front of
// it, and a Vault that may or may not hold a sudo password for the route.
// Everything below is what a person reaches: a profile, a command and a card.

interface SudoFixture {
  account: string
  password: string
  login: string
  host: SshdFixture
  endpoint: BackendEndpoint
  backend: VaultBackend
  fake: FakeOpenAI
  root: string
  pane: Locator
  input: Locator
  exitCode: () => number | undefined
  invocation: () => string | undefined
}

function requireSudoFixture(): { account: string; passwordFile: string } {
  const account = process.env.NOCX_E2E_SUDO_ACCOUNT
  const passwordFile = process.env.NOCX_E2E_SUDO_PASSWORD_FILE
  test.skip(!account || !passwordFile, 'requires the disposable Linux sudo fixture')
  if (!account || !passwordFile) throw new Error('missing disposable sudo fixture')
  return { account, passwordFile }
}

async function startSudoFixture(page: Page, savedSudoPassword?: string): Promise<SudoFixture> {
  const { account, passwordFile } = requireSudoFixture()
  test.setTimeout(120_000)
  const user = userInfo()
  expect(process.platform).toBe('linux')
  expect(user.username).toBe(account)
  expect(user.uid).toBeGreaterThan(0)
  const password = readFileSync(passwordFile, 'utf8').trimEnd()
  const login = 'fixture-ssh-login-only'
  // The two secrets must not be interchangeable, or none of this proves
  // anything: sudo has to authenticate with its own password.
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
  const fixture: SudoFixture = {
    account,
    password,
    login,
    host,
    endpoint: undefined as unknown as BackendEndpoint,
    backend,
    fake,
    root,
    pane: page.locator('.pane.active'),
    input: page.locator('.pane.active .nocx-editor-input'),
    exitCode: () => undefined,
    invocation: () => undefined,
  }
  try {
    await fake.start()
    const endpoint = await backend.start({
      ...configurePiHome(root, fake.baseUrl()),
      SHELL: '/bin/bash',
    })
    fixture.endpoint = endpoint
    const ssh = join(backend.isolatedHome, '.ssh')
    mkdirSync(ssh, { recursive: true, mode: 0o700 })
    writeFileSync(join(ssh, 'known_hosts'), `${host.knownHosts}\n`)

    let pending: string | number | undefined
    let attempt: string | undefined
    let invocation: string | undefined
    let exitCode: number | undefined
    fixture.invocation = () => invocation
    fixture.exitCode = () => exitCode
    // Capture execution metadata only. The password response frame remains private.
    page.on('websocket', (socket) => {
      socket.on('framesent', ({ payload }) => {
        if (typeof payload !== 'string' || !payload.includes('lifecycle.submitAttempt')) return
        const frame = JSON.parse(payload) as {
          method?: string
          id?: number | string
          params?: { command?: string; source?: string }
        }
        if (frame.method === 'lifecycle.submitAttempt' && frame.params?.command === command) {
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
      if (savedSudoPassword !== undefined) {
        await wire.call('vault.createSecret', {
          name: 'Fixture sudo',
          kind: 'sudo-password',
          sudoBinding: { host: host.host, port: host.port, account },
          value: savedSudoPassword,
        })
      }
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

    await openProfile(page)
    const consent = page.getByRole('dialog').filter({ hasText: 'Choose how nocx connects' })
    await expect(consent).toBeVisible({ timeout: 30_000 })
    await consent.getByRole('radio', { name: 'Helper' }).click()
    await consent.getByRole('button', { name: 'Continue' }).click()
    await expect(fixture.pane.getByTestId('connection-head')).toHaveAttribute(
      'data-helper',
      'serving',
      {
        timeout: 45_000,
      },
    )
    const firstSshSession = await fixture.pane.getAttribute('data-session-id')
    expect(firstSshSession).toBeTruthy()
    // The first tab gave deployment consent. Open against the serving
    // helper, and prove this pane's PTY was forked on the host.
    await openProfile(page)
    await expect(fixture.pane).not.toHaveAttribute('data-session-id', firstSshSession!)
    await expect(fixture.pane).toHaveAttribute('data-session-id', /.+/)
    await promptReady(page)
    const sid = await fixture.pane.getAttribute('data-session-id')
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
    return fixture
  } catch (err) {
    await stopSudoFixture(fixture)
    throw err
  }
}

async function stopSudoFixture(fixture: SudoFixture): Promise<void> {
  fixture.backend.stop({ preserveLogs: false })
  await stopSshd(fixture.host)
  await fixture.fake.stop()
  rmSync(fixture.root, { recursive: true, force: true })
}

// What the whole spec is about: the secret never leaves the dialog. Body,
// model traffic and the backend log are all checked, because any of them would
// put it somewhere a person (or a model) reads.
async function expectSecretNowhere(
  page: Page,
  fixture: SudoFixture,
  secret: string,
): Promise<void> {
  const text = [
    await page.locator('body').innerText(),
    JSON.stringify(fixture.fake.requests()),
    readFileSync(fixture.backend.logFile, 'utf8'),
  ]
  expect(text.some((value) => value.includes(secret))).toBe(false)
}

for (const source of ['user', 'assistant'] as const) {
  test(`an SSH tab relays a ${source} sudo challenge through its own dialog`, async ({ page }) => {
    const fixture = await startSudoFixture(page)
    try {
      if (source === 'assistant') {
        fixture.fake.setScript({
          chunks: ['I will check the remote identity.'],
          toolCalls: [{ name: 'session.run', id: 'call_remote_sudo', arguments: { command } }],
        })
        fixture.fake.setScript({ chunks: ['The remote check finished.'] })
        const indicator = page.locator('.pane.active .ui-mode-indicator:visible')
        if ((await indicator.getAttribute('data-target')) !== 'agent') {
          await page.keyboard.press('ControlOrMeta+Enter')
          await expect(indicator).toHaveAttribute('data-target', 'agent')
        }
        await fixture.input.fill('Run the remote sudo identity check.')
        await page.keyboard.press('Enter')
        const approval = page.getByRole('dialog', { name: 'This action needs your approval' })
        await expect(approval).toContainText(command, { timeout: 45_000 })
        await approval.getByRole('button', { name: 'Allow once' }).click()
      } else {
        await fixture.input.fill(command)
        await page.keyboard.press('Enter')
      }

      await expect.poll(() => fixture.invocation()).toBe('protected')
      const card = page.getByRole('form', { name: 'Sudo password' })
      await expect(card).toContainText(command, { timeout: 20_000 })
      await expect(card).toContainText(fixture.host.host)
      await expect(card).toContainText('Unverified')
      // No stored sudo password for this route: nothing to confirm.
      await expect(card.getByRole('button', { name: 'Use saved password' })).toHaveCount(0)
      const label = card.getByLabel('Sudo password')
      await expect(label).toHaveAttribute('type', 'password')
      await label.fill(fixture.login)
      await card.getByRole('button', { name: 'Submit' }).click()
      await expect(label).toBeVisible()
      await expect(label).toBeEnabled()
      await expect(label).toHaveValue('')
      await label.fill(fixture.password)
      await card.getByRole('button', { name: 'Submit' }).click()
      await expect(card).toHaveCount(0)
      if (source === 'assistant')
        await expect(page.getByText('The remote check finished.')).toBeVisible()
      await expect.poll(() => fixture.exitCode()).toBe(0)
      const body = await page.locator('body').innerText()
      expect(body.includes(fixture.password)).toBe(false)
      expect(JSON.stringify(fixture.fake.requests()).includes(fixture.password)).toBe(false)
      expect(readFileSync(fixture.backend.logFile, 'utf8').includes(fixture.password)).toBe(false)
    } finally {
      await stopSudoFixture(fixture)
    }
  })
}

// The owner's second branch: a saved sudo password turns the dialog into a
// confirmation that names the command and the stored account. Confirming it
// completes sudo without the secret ever reaching the renderer.
test('a saved sudo password is confirmed with the command and runs sudo', async ({ page }) => {
  const { account, passwordFile } = requireSudoFixture()
  const password = readFileSync(passwordFile, 'utf8').trimEnd()
  const fixture = await startSudoFixture(page, password)
  try {
    await fixture.input.fill(command)
    await page.keyboard.press('Enter')
    await expect.poll(() => fixture.invocation()).toBe('protected')
    const card = page.getByRole('form', { name: 'Sudo password' })
    await expect(card).toContainText(command, { timeout: 20_000 })
    await expect(card).toContainText(fixture.host.host)
    await expect(card).toContainText(`${account}@${fixture.host.host}:${fixture.host.port}`)
    // A confirmation, not a substitution: no field until the person asks.
    await expect(card.locator('input[type="password"]')).toHaveCount(0)
    await card.getByRole('button', { name: 'Use saved password' }).click()
    await expect(card).toHaveCount(0)
    await expect.poll(() => fixture.exitCode()).toBe(0)
    await expectSecretNowhere(page, fixture, password)
  } finally {
    await stopSudoFixture(fixture)
  }
})

// The owner's third branch: a stored password sudo refuses—a changed secret,
// or a policy that authenticates another account—comes back as a manual field
// on the SAME attempt, and the wrong secret is not offered again.
test('a refused saved sudo password falls back to manual entry on the same attempt', async ({
  page,
}) => {
  const fixture = await startSudoFixture(page, 'fixture-sudo-refused-secret')
  try {
    await fixture.input.fill(command)
    await page.keyboard.press('Enter')
    await expect.poll(() => fixture.invocation()).toBe('protected')
    const card = page.getByRole('form', { name: 'Sudo password' })
    await expect(card).toContainText(command, { timeout: 20_000 })
    await card.getByRole('button', { name: 'Use saved password' }).click()
    // sudo asks again: the dialog asks for the password itself and does not
    // repeat the stored offer.
    await expect(card.locator('input[type="password"]')).toBeVisible({ timeout: 20_000 })
    await expect(card.getByRole('button', { name: 'Use saved password' })).toHaveCount(0)
    await card.getByLabel('Sudo password').fill(fixture.password)
    await card.getByRole('button', { name: 'Submit' }).click()
    await expect(card).toHaveCount(0)
    await expect.poll(() => fixture.exitCode()).toBe(0)
    await expectSecretNowhere(page, fixture, fixture.password)
    await expectSecretNowhere(page, fixture, 'fixture-sudo-refused-secret')
  } finally {
    await stopSudoFixture(fixture)
  }
})
