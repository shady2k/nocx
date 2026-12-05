import { mkdirSync, mkdtempSync, realpathSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import type { Page } from '@playwright/test'
import { FakeOpenAI } from './fake-openai'
import {
  answerPermission,
  appReadyForInput,
  bindEndpoint,
  ensureAssistantVault,
  expect,
  promptReady,
  settingsReady,
  standalone as test,
  VaultBackend,
} from './harness'
import { configurePiHome } from './pi-home'
import { hostKeyFingerprint, recordHostMethod, rpc, startSshd } from './sshd-fixture'
import { readStand } from './stand'

const effects = [
  'observe',
  'mutate-reversible',
  'mutate-destructive',
  'cross-boundary',
  'delegate',
] as const

async function ask(page: Page, question: string): Promise<void> {
  const input = page.locator('.pane.active .nocx-editor-input')
  await input.click()
  const indicator = page.locator('.pane.active .ui-mode-indicator:visible')
  if ((await indicator.getAttribute('data-target')) !== 'agent') {
    await page.keyboard.press('ControlOrMeta+Enter')
    await expect(indicator).toHaveAttribute('data-target', 'agent')
  }
  await input.fill(question)
  await page.keyboard.press('Enter')
}

test('measures the overlapping headers of an Ask and its nested SSH command', async ({
  page,
}, testInfo) => {
  const method = 'script' as const
  test.setTimeout(240_000)
  const root = mkdtempSync(join(tmpdir(), 'aw-'))
  const remoteHome = realpathSync(mkdtempSync(join(tmpdir(), 'ar-')))
  const fake = new FakeOpenAI()
  const backend = new VaultBackend(readStand().server, { root })
  const host = await startSshd({ home: remoteHome, cwd: remoteHome })
  try {
    const endpoint = await backend.start(configurePiHome(root, await fake.start()))
    const sshDir = join(backend.isolatedHome, '.ssh')
    mkdirSync(sshDir, { mode: 0o700, recursive: true })
    writeFileSync(join(sshDir, 'known_hosts'), host.knownHosts + '\n')
    await bindEndpoint(page, endpoint)
    await page.goto('/')
    await appReadyForInput(page)
    await ensureAssistantVault(page, endpoint, 'disposable-alx2833-passphrase')
    await page.locator('.nocx-tab-title').first().click()
    await page.keyboard.press('Meta+,')
    await settingsReady(page)
    await page.locator('.ui-grouped-nav__item[data-item="policy"]').click()
    for (const effect of effects) await answerPermission(page, effect, 'Allowed')
    await page.locator('.nocx-tab-title').first().click()

    const profileName = `Disposable SSH agent proof (${method})`
    await rpc(page, endpoint, 'profiles.create', {
      type: 'ssh',
      name: profileName,
      options: { host: host.host, port: host.port, user: host.user, keyPath: host.userKey },
    })
    await recordHostMethod(page, endpoint, hostKeyFingerprint(host.knownHosts), method)
    await page.keyboard.press('Control+Shift+P')
    const search = page.locator('.quick-connect__search input')
    await expect(search).toBeVisible()
    await search.fill(profileName)
    await expect(page.locator('.quick-connect__item', { hasText: profileName })).toBeVisible()
    await page.keyboard.press('Enter')
    await expect(
      page.getByRole('tab', { selected: true }).filter({ hasText: profileName }),
    ).toBeVisible({
      timeout: 45_000,
    })
    await promptReady(page)
    await expect(
      page.locator('.pane.active').getByRole('status', { name: 'Checking this shell…' }),
    ).toHaveCount(0, { timeout: 30_000 })

    const turn = page.locator('.pane.active .cmd-block[data-block-kind="ask"]')
    const confirm = `Confirm the remote agent for ${method}`
    fake.setScript({ chunks: ['Remote agent ready.'] })
    await ask(page, confirm)
    await expect(turn.filter({ hasText: confirm })).toHaveAttribute('data-outcome', 'success', {
      timeout: 30_000,
    })

    const question = 'Show the output from the remote command'
    const marker = 'ALX2833-REMOTE-HEADER'
    const command = `printf '${marker}\\n'`
    fake.setScript({
      chunks: [],
      toolCalls: [{ name: 'session.run', id: 'call_command', arguments: { command } }],
    })
    const answer = Array.from({ length: 28 }, (_, i) => `Remote output detail ${i + 1}.`).join(
      '\n\n',
    )
    fake.setScript({ chunks: [answer] })
    await ask(page, question)
    const result = turn.filter({ hasText: question })
    await expect(result).toHaveAttribute('data-outcome', 'success', { timeout: 60_000 })
    const commandBlock = result.locator('.cmd-block[data-block-kind="command"]')
    await expect(commandBlock.locator('.cmd-output')).toContainText(marker)
    const askText = result.locator(':scope > .cmd-header > .cmd-header-text')
    await expect(askText).toHaveText(question)
    await expect(
      commandBlock.locator(':scope > .cmd-header > .cmd-header-meta .ui-prompt-context'),
    ).toBeVisible()

    for (const [width, height] of [
      [1440, 900],
      [900, 640],
    ]) {
      await page.setViewportSize({ width, height })
      const resultGeometry = await askText.evaluate((text) => {
        const ask = text.closest('.cmd-block[data-block-kind="ask"]')!
        const area = ask.closest<HTMLElement>('.scrollback-area')!
        const header = text.closest('.cmd-header')!
        const context = ask.querySelector(
          '.cmd-block[data-block-kind="command"] > .cmd-header > .cmd-header-meta .ui-prompt-context',
        )!
        function ink(element: Element) {
          const range = document.createRange()
          range.selectNodeContents(element)
          return [...range.getClientRects()].filter((rect) => rect.width > 1 && rect.height > 1)
        }
        function overlap(a: DOMRect, b: DOMRect, viewport: DOMRect) {
          const x =
            Math.min(a.right, b.right, viewport.right) - Math.max(a.left, b.left, viewport.left)
          const y =
            Math.min(a.bottom, b.bottom, viewport.bottom) - Math.max(a.top, b.top, viewport.top)
          return { x, y }
        }
        const viewport = area.getBoundingClientRect()
        const limit = area.scrollHeight - area.clientHeight
        area.scrollTop = 0
        const from = Math.max(0, Math.floor(ask.getBoundingClientRect().top - viewport.top))
        const until = Math.min(limit, from + 2 * header.getBoundingClientRect().height)
        let best: {
          first: ReturnType<DOMRect['toJSON']>
          second: ReturnType<DOMRect['toJSON']>
          intersection: { x: number; y: number }
          scrollTop: number
          pinned: string
        } | null = null
        for (let offset = from; offset <= until; offset += 1) {
          area.scrollTop = offset
          for (const first of ink(text)) {
            for (const second of ink(context)) {
              const intersection = overlap(first, second, viewport)
              if (intersection.x > 2 && intersection.y > (best?.intersection.y ?? 5)) {
                best = {
                  first: first.toJSON(),
                  second: second.toJSON(),
                  intersection,
                  scrollTop: area.scrollTop,
                  pinned: getComputedStyle(header).position,
                }
              }
            }
          }
        }
        if (best) area.scrollTop = best.scrollTop
        return best
      })
      console.log(JSON.stringify({ viewport: `${width}x${height}`, resultGeometry }))
      const artifacts = 'alx2833-artifacts'
      mkdirSync(artifacts, { recursive: true })
      await page.screenshot({
        path: join(artifacts, `agent-header-ssh-${testInfo.project.name}-${width}x${height}.png`),
      })
      expect(resultGeometry, `historical overlap reproduction at ${width}x${height}`).not.toBeNull()
    }
  } finally {
    host.proc.kill('SIGTERM')
    backend.stop()
    await fake.stop()
  }
})
