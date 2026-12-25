import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'

import { appReadyForInput, expect, resolveBackend, type Page } from './harness'
import { startFaultProxy, type FaultProxy } from './fault-proxy'
import {
  hostKeyFingerprint,
  recordHostMethod,
  rpc,
  startSshd,
  stopSshd,
  type SshdFixture,
} from './sshd-fixture'
import { readStand } from './stand'

export const TAB = '.nocx-tab'
export const EDITOR = '.pane.active .nocx-editor-input'
export const HEAD = '.pane.active [data-testid="connection-head"]'
export const QUICK_CONNECT = '.quick-connect__search input'
export const PANE = '.pane.active'

export function knownHostsFor(fixture: SshdFixture, port: number): string {
  const rest = fixture.knownHosts.slice(fixture.knownHosts.indexOf(' ') + 1)
  return `[127.0.0.1]:${port} ${rest}`
}

export function trustHostKey(line: string, home = readStand().home): void {
  const sshDir = path.join(home, '.ssh')
  mkdirSync(sshDir, { recursive: true, mode: 0o700 })
  writeFileSync(path.join(sshDir, 'known_hosts'), line + '\n')
}

export interface Wired {
  fixture: SshdFixture
  proxy: FaultProxy
  profileId: string
  profileName: string
}

interface WireOptions {
  /** A directory whose `cue` file rotates the fixture's host key (Q8/C3). */
  hostKeyCue?: string
  fixtureArgs?: string[]
  clientHome?: string
}

export async function wire(page: Page, home: string, opts: WireOptions = {}): Promise<Wired> {
  const fixture = await startSshd({
    home,
    cwd: home,
    args: [
      ...(opts.fixtureArgs ?? []),
      ...(opts.hostKeyCue === undefined ? [] : ['-host-key-cue', opts.hostKeyCue]),
    ],
  })
  const proxy = await startFaultProxy(fixture.host, fixture.port)
  trustHostKey(knownHostsFor(fixture, proxy.port), opts.clientHome)

  await page.goto('/')
  await appReadyForInput(page)
  await expect(page.locator(TAB)).toHaveCount(1)

  const profileName = `e2e-foundation-${Date.now()}`
  const profileId = await seedScriptProfile(page, fixture, proxy.port, profileName)
  return { fixture, proxy, profileId, profileName }
}

export async function seedScriptProfile(
  page: Page,
  fixture: SshdFixture,
  port: number,
  name: string,
  keepaliveInterval = 2000,
): Promise<string> {
  const endpoint = await resolveBackend(page)
  const created = await rpc<{ id: string }>(page, endpoint, 'profiles.create', {
    type: 'ssh',
    name,
    options: {
      host: fixture.host,
      port,
      user: 'e2e',
      keyPath: fixture.userKey,
      keepaliveInterval,
    },
  })
  // The method is the HOST's (ADR-727g63tr decision 1): recorded for the
  // machine this profile reaches, not carried on the profile.
  await recordHostMethod(page, endpoint, hostKeyFingerprint(fixture.knownHosts), 'script')
  return created.id
}

export async function unwire(page: Page, w: Wired | null): Promise<void> {
  if (!w) return
  try {
    const endpoint = await resolveBackend(page)
    await rpc(page, endpoint, 'profiles.delete', { id: w.profileId })
  } catch {
    // A cleanup that throws would replace the real failure with its own.
  }
  await w.proxy.close()
  await stopSshd(w.fixture)
}

/** Put the profile in the palette and press Enter, WITHOUT waiting for a
 *  shell: the wait is the thing the Q1 test is about. */
export async function startConnection(page: Page, profileName: string): Promise<void> {
  await page.keyboard.press('Control+Shift+P')
  const search = page.locator(QUICK_CONNECT)
  await expect(search).toBeVisible()
  await search.fill(profileName)
  const savedRow = page.locator('.quick-connect__item:not(.quick-connect__item--system)', {
    hasText: profileName,
  })
  await expect(savedRow).toBeVisible({ timeout: 10_000 })
  await expect(savedRow).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('Enter')
}

/**
 * Type one line at the prompt and wait for its OUTPUT on the screen.
 *
 * The marker is split across the shell's own string concatenation, so the pty's
 * echo of the typed line cannot be mistaken for the program's answer — the same
 * trick e2e/auto-reconnect-readopt.spec.ts uses, and for the same reason.
 *
 * It deliberately does NOT wait for a command block. A block is the shell
 * integration's answer, and integration arriving late is a different defect from
 * the connection's — a spec about a connection that WORKS must not fail because
 * an unrelated stage of the open is slow.
 */
export async function runAtPrompt(page: Page, marker: string, deadline?: number): Promise<void> {
  const left = (fallback: number): number =>
    deadline === undefined ? fallback : Math.max(1, deadline - performance.now())
  const editor = page.locator(EDITOR)
  await expect(editor).toBeVisible({ timeout: left(30_000) })
  const actionTimeout = (): { timeout?: number } =>
    deadline === undefined ? {} : { timeout: left(5_000) }
  await editor.click(actionTimeout())
  await editor.pressSequentially(`echo "NOCX""${marker}"`, actionTimeout())
  await editor.press('Enter', actionTimeout())
  // Check the active pane rather than only `.terminal-live-grid`: in Helper
  // mode, fast-completing commands seal into a `.cmd-block` and the live grid
  // clears before the assertion polls. Because the typed line splits the marker
  // across quotes (`"NOCX""${marker}"`), neither the composer nor echoed input
  // contains the concatenated `NOCX${marker}`.
  await expect(page.locator(PANE)).toContainText(`NOCX${marker}`, { timeout: left(45_000) })
}
