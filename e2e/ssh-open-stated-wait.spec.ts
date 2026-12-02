/**
 * e2e: a slow SSH open states the wait and destination in the pane, offers
 * Cancel, and draws no cursor until the pane has a grid (nocx-q9od5).
 *
 * Helper installation now runs in the background (C9), so slowing an SFTP
 * upload no longer holds a pane open. Instead, hold a real SSH handshake on
 * the wire until the person cancels. A separate, healthy open proves that a
 * live pane still draws its cursor and records its first prompt.
 */
import path from 'node:path'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'

import { startFaultProxy, type FaultProxy } from './fault-proxy'
import {
  appReadyForInput,
  expect,
  promptReady,
  resolveBackend,
  test,
  type BackendEndpoint,
  type Page,
} from './harness'
import {
  acceptedConnections,
  hostKeyFingerprint,
  recordHostMethod,
  rpc,
  startSshd,
  stopSshd,
  type SshdFixture,
} from './sshd-fixture'
import { readStand } from './stand'
import { traceIdForTest } from './trace-context.mts'

const TAB = '.nocx-tab'
const OPENING = 'Opening your terminal'
const CURSOR = '.pane.active .term-grid-cursor'

function seedKnownHost(fixture: SshdFixture): void {
  const sshDir = path.join(readStand().home, '.ssh')
  mkdirSync(sshDir, { recursive: true, mode: 0o700 })
  writeFileSync(path.join(sshDir, 'known_hosts'), `${fixture.knownHosts}\n`)
}

async function openProfile(page: Page, name: string): Promise<void> {
  await page.keyboard.press('Control+Shift+P')
  const search = page.locator('.quick-connect__search input')
  await expect(search).toBeVisible({ timeout: 10_000 })
  await search.fill(name)
  await expect(page.locator('.quick-connect__item', { hasText: name })).toBeVisible({
    timeout: 10_000,
  })
  await page.keyboard.press('Enter')
}

function finishedOpens(lines: string[]): Map<string, string> {
  const byRequest = new Map<string, string>()
  for (const line of lines) {
    const request = /request=([^ ]+)/.exec(line)?.[1]
    const duration = /duration=([^ ]+)/.exec(line)?.[1]
    if (request !== undefined && duration !== undefined) byRequest.set(request, duration)
  }
  return byRequest
}

test('a slow open states its wait in the pane, cancels, and draws no cursor without a grid', async ({
  page,
}, info) => {
  test.setTimeout(420_000)

  const scratch = mkdtempSync(path.join(readStand().home, 'nocx-open-wait-'))
  const remoteHome = path.join(scratch, 'home')
  const remoteCwd = path.join(scratch, 'cwd')
  mkdirSync(remoteHome, { recursive: true, mode: 0o700 })
  mkdirSync(remoteCwd, { recursive: true, mode: 0o700 })
  let fixture: SshdFixture | null = null
  let proxy: FaultProxy | null = null
  let second: SshdFixture | null = null
  let profileId: string | null = null
  let secondProfileId: string | null = null
  let thirdProfileId: string | null = null
  let endpoint: BackendEndpoint | null = null
  const profileName = `e2e-open-wait-${Date.now()}`

  try {
    const slowHost = await startSshd({ home: remoteHome, cwd: remoteCwd })
    fixture = slowHost
    proxy = await startFaultProxy(slowHost.host, slowHost.port)
    proxy.blackhole()

    await page.goto('/')
    await expect(page.locator(TAB)).toHaveCount(1, { timeout: 15_000 })
    await appReadyForInput(page)
    const backend = await resolveBackend(page)
    endpoint = backend
    const trace = traceIdForTest(info.testId)
    const readOpens = async (): Promise<string[]> => {
      const { text } = await rpc<{ text: string }>(page, backend, 'app.diagnostics', {})
      return text.split('\n').filter((line) => line.includes(`] ssh trace=${trace} `))
    }

    const created = await rpc<{ id?: string }>(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: profileName,
      options: {
        host: slowHost.host,
        port: proxy.port,
        user: slowHost.user,
        keyPath: slowHost.userKey,
      },
    })
    profileId = created.id ?? null
    expect(profileId).not.toBeNull()

    await openProfile(page, profileName)
    const card = page.locator('.pane.active').getByTestId('pane-opening')
    await expect(card).toBeVisible({ timeout: 3_000 })
    await expect(card).toContainText(OPENING)
    await expect(card).toContainText(`${slowHost.user}@${slowHost.host}`)

    // The far side accepted the TCP dial but its SSH banner cannot reach the
    // client. The card and hidden cursor must still be true during that wait.
    await expect.poll(() => acceptedConnections(slowHost)).toBeGreaterThan(0)
    await expect(card).toBeVisible()
    await expect(page.locator(CURSOR)).toBeHidden()
    await expect
      .poll(async () => (await readOpens()).find((line) => line.trimStart().startsWith('pending ')))
      .toBeDefined()

    await card.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(card).toHaveCount(0, { timeout: 60_000 })
    await expect(page.locator(TAB)).toHaveCount(1, { timeout: 60_000 })
    await expect(page.locator('[data-testid="pane-start-error"]')).toHaveCount(0)
    // The same backend stopped waiting while the fault is still in place.
    await expect
      .poll(async () => (await readOpens()).find((line) => line.trimStart().startsWith('recent ')))
      .toContain('outcome=failed')

    // A healthy host puts the cursor back, fully inside the pane, and the
    // open's diagnostic record names its first prompt.
    const fastHome = path.join(scratch, 'home2')
    const fastCwd = path.join(scratch, 'cwd2')
    mkdirSync(fastHome, { recursive: true, mode: 0o700 })
    mkdirSync(fastCwd, { recursive: true, mode: 0o700 })
    second = await startSshd({ home: fastHome, cwd: fastCwd })
    seedKnownHost(second)
    const secondName = `${profileName}-full`
    const secondProfile = await rpc<{ id?: string }>(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: secondName,
      options: {
        host: second.host,
        port: second.port,
        user: second.user,
        keyPath: second.userKey,
      },
    })
    secondProfileId = secondProfile.id ?? null
    // Script is an ANSWER — the host answered, so this open needs no
    // connect-time ask and is the one a person gets without answering
    // anything. The answer is the HOST's (ADR-727g63tr decision 1).
    await recordHostMethod(page, endpoint, hostKeyFingerprint(second.knownHosts), 'script')
    await openProfile(page, secondName)
    await expect(page.locator(TAB)).toHaveCount(2, { timeout: 120_000 })
    await promptReady(page)
    const cursor = page.locator(CURSOR)
    await expect(cursor).toBeVisible({ timeout: 60_000 })
    await expect
      .poll(() =>
        page.evaluate(() => {
          const pane = document.querySelector<HTMLElement>('.pane.active')
          const caret = document.querySelector<HTMLElement>('.pane.active .term-grid-cursor')
          if (pane === null || caret === null) return false
          const p = pane.getBoundingClientRect()
          const c = caret.getBoundingClientRect()
          return c.width > 0 && c.height > 0 && c.top >= p.top && c.bottom <= p.bottom
        }),
      )
      .toBe(true)

    const withFirstPrompt = async (): Promise<Map<string, string>> =>
      finishedOpens((await readOpens()).filter((line) => line.includes('first_prompt=')))
    await expect.poll(async () => (await withFirstPrompt()).size).toBe(1)
    const before = await withFirstPrompt()

    // A later open is the clock (nocx-evj4b.1.7). A different user gives the
    // third profile a new connection, and its first-prompt record proves
    // the process moved on without a fixed sleep or a late failed-open record.
    const thirdName = `${profileName}-later`
    const thirdProfile = await rpc<{ id?: string }>(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: thirdName,
      options: {
        host: second.host,
        port: second.port,
        user: 'e2e-later',
        keyPath: second.userKey,
      },
    })
    thirdProfileId = thirdProfile.id ?? null
    await openProfile(page, thirdName)
    await expect(page.locator(TAB)).toHaveCount(3)
    await promptReady(page)
    await expect.poll(async () => (await withFirstPrompt()).size).toBe(2)
    const after = await withFirstPrompt()
    for (const [request, duration] of before) expect(after.get(request), request).toBe(duration)
  } finally {
    if (proxy !== null) await proxy.close()
    if (fixture !== null) await stopSshd(fixture)
    for (const id of [profileId, secondProfileId, thirdProfileId]) {
      if (endpoint !== null && id !== null) {
        await rpc(page, endpoint, 'profiles.delete', { id }).catch(() => {})
      }
    }
    if (second !== null) await stopSshd(second)
    rmSync(scratch, { recursive: true, force: true })
  }
})
