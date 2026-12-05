/**
 * ALX-2833 probe: the rows a block header paints never sit on one line.
 *
 * PROBE-ONLY. This file exists to answer one question for ALX-2833 — whether
 * the header overlap the owner photographed (a block's meta line and its
 * command line drawn on top of each other) is measurable on the stock team
 * macOS runner at the revision the signed nightly was built from. It lives on
 * a `ci-probe/` branch and is never merged; the measurement it makes is the
 * one a real spec would keep if the defect is ever confirmed as a layout bug
 * rather than an engine one.
 *
 * WHAT IT DOES NOT DO. It drives the headless stand (cmd/nocx-server plus
 * vite), not the signed `.app`. A hosted macOS runner cannot script the
 * Wails window: macOS grants no Accessibility permission to a runner, which
 * is why nightly.yml's prove-macos drives the bundle's own updater instead of
 * its UI. Playwright's WebKit project is the closest engine available, and
 * this probe runs in both projects so the comparison is explicit.
 *
 * THE ASSERTION is the symptom and nothing more: among the header's own
 * text-bearing boxes, no two overlap by more than a sub-pixel in both axes
 * while they share horizontal space. A row that is clipped to nothing is
 * caught separately, because it would otherwise pass the overlap check by
 * being invisible.
 */
import { mkdirSync, mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import type { Page } from '@playwright/test'
import { test, expect, promptReady, resolveBackend } from './harness'
import { hostKeyFingerprint, recordHostMethod, startSshd, rpc } from './sshd-fixture'
import { readStand } from './stand'

const ARTIFACTS = path.resolve(__dirname, '..', 'alx2833-artifacts')
const ROW = 'HDR-A'
const COMMAND = `printf '${ROW}\\n'; sleep 300`

/** The owner's own window, and one narrow enough to wrap a header. */
const SIZES = [
  { name: 'wide', width: 1440, height: 900 },
  { name: 'narrow', width: 900, height: 640 },
]

interface TextBox {
  text: string
  left: number
  top: number
  right: number
  bottom: number
  height: number
}

interface HeaderRead {
  header: TextBox
  rows: TextBox[]
  command: string
  meta: TextBox | null
}

/** Read the painted text boxes of the running block's header. */
async function readHeader(page: Page): Promise<HeaderRead | null> {
  return page.evaluate(() => {
    const round = (v: number): number => Math.round(v * 100) / 100
    const box = (el: Element): TextBox => {
      const r = el.getBoundingClientRect()
      return {
        text: (el.textContent ?? '').replace(/\s+/g, ' ').trim(),
        left: round(r.left),
        top: round(r.top),
        right: round(r.right),
        bottom: round(r.bottom),
        height: round(r.height),
      }
    }
    const pane = document.querySelector<HTMLElement>('.pane.active')
    if (!pane) return null
    const block =
      pane.querySelector<HTMLElement>('.cmd-block.cmd-block-running') ??
      [...pane.querySelectorAll<HTMLElement>('.scrollback-inner > .cmd-block')].find(
        (candidate) => !candidate.classList.contains('cmd-block-running'),
      ) ??
      null
    const header = block?.querySelector<HTMLElement>(':scope > .cmd-header') ?? null
    if (!header) return null
    const rows = [...header.querySelectorAll<HTMLElement>('*')]
      .filter((el) => {
        // Only the elements that paint the text themselves: a wrapper inherits
        // its children's box and would report the same overlap twice.
        const own = [...el.childNodes].some(
          (n) => n.nodeType === 3 && (n.textContent ?? '').trim() !== '',
        )
        if (!own) return false
        const style = getComputedStyle(el)
        const r = el.getBoundingClientRect()
        return (
          r.width > 0 && r.height > 0 && style.visibility !== 'hidden' && style.display !== 'none'
        )
      })
      .map(box)
    const meta = header.querySelector<HTMLElement>('.cmd-header-meta')
    return {
      header: box(header),
      rows,
      command: header.querySelector<HTMLElement>('.cmd-header-text')?.textContent?.trim() ?? '',
      meta: meta ? box(meta) : null,
    }
  })
}

test('an ssh block header paints its rows apart, wide and narrow', async ({ page }) => {
  test.setTimeout(300_000)
  mkdirSync(ARTIFACTS, { recursive: true })
  const remoteHome = mkdtempSync(path.join(tmpdir(), 'alx2833-remote-'))
  const remoteCwd = mkdtempSync(path.join(tmpdir(), 'alx2833-cwd-'))
  const fixture = await startSshd({ home: remoteHome, cwd: remoteCwd })
  let createdId: string | null = null
  try {
    const sshDir = path.join(readStand().home, '.ssh')
    mkdirSync(sshDir, { recursive: true, mode: 0o700 })
    writeFileSync(path.join(sshDir, 'known_hosts'), `${fixture.knownHosts}\n`)
    await page.setViewportSize({ width: SIZES[0].width, height: SIZES[0].height })
    await page.goto('/')
    await promptReady(page)
    const info = await resolveBackend(page)
    const profileName = `alx-2833-header-${Date.now()}`
    const created = await rpc<{ id: string }>(page, info, 'profiles.create', {
      type: 'ssh',
      name: profileName,
      options: {
        host: fixture.host,
        port: fixture.port,
        user: fixture.user,
        keyPath: fixture.userKey,
      },
    })
    createdId = created.id
    // Script integration: the pane gets blocks, and no connect-time dialog is
    // asked because the method for this host is answered here.
    await recordHostMethod(page, info, hostKeyFingerprint(fixture.knownHosts), 'script')
    await page.keyboard.press('Control+Shift+P')
    const search = page.locator('.quick-connect__search input')
    await expect(search).toBeVisible({ timeout: 30_000 })
    await search.fill(profileName)
    await expect(page.locator('.quick-connect__item', { hasText: profileName })).toBeVisible({
      timeout: 30_000,
    })
    await page.keyboard.press('Enter')
    await expect(page.locator('.pane.active .nocx-editor-input')).toBeVisible({ timeout: 180_000 })

    await page.keyboard.type(COMMAND)
    await page.keyboard.press('Enter')
    await expect(page.locator('.pane.active .terminal-live-grid')).toContainText(ROW, {
      timeout: 60_000,
    })

    for (const size of SIZES) {
      await page.setViewportSize({ width: size.width, height: size.height })
      const read = await readHeader(page)
      expect(read, `${size.name}: the running block has a header`).not.toBeNull()
      const said = `${size.name} ${size.width}x${size.height}: ${JSON.stringify(read!.rows)}`
      expect(read!.command, `${said} -- the header has its command text`).not.toBe('')
      expect(
        read!.header.right - read!.header.left,
        `${said} -- the header has the pane's width, not the previous one`,
      ).toBeGreaterThan(size.width * 0.5)
      // A row clipped to nothing would pass the overlap check by being
      // invisible, so the header must paint at least its command row and its
      // status row, and the command row must be the command.
      expect(read!.rows.length, `${said} -- the header paints at least two rows`).toBeGreaterThan(1)
      expect(read!.command, `${said} -- the header states the command`).toContain('printf')
      const painted = read!.rows.filter((row) => row.height > 8).length
      expect(painted, `${said} -- the header's rows have height`).toBeGreaterThan(1)
      if (read!.meta && read!.meta.text !== '') {
        expect(read!.meta.height, `${said} -- the meta row is painted at all`).toBeGreaterThan(8)
      }
      await page.screenshot({
        path: path.join(ARTIFACTS, `${size.name}-${size.width}x${size.height}.png`),
      })
      await page
        .locator('.pane.active .cmd-block-running > .cmd-header')
        .first()
        .screenshot({
          path: path.join(ARTIFACTS, `header-${size.name}-${size.width}x${size.height}.png`),
        })

      const overlaps: string[] = []
      for (let i = 0; i < read!.rows.length; i += 1) {
        for (let j = i + 1; j < read!.rows.length; j += 1) {
          const a = read!.rows[i]
          const b = read!.rows[j]
          const across = Math.min(a.right, b.right) - Math.max(a.left, b.left)
          const down = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top)
          if (across > 1 && down > 1)
            overlaps.push(`${JSON.stringify(a.text)} × ${JSON.stringify(b.text)}`)
        }
      }
      expect(overlaps, `${said} -- two header rows are painted on one line`).toEqual([])
    }

    await page.setViewportSize({ width: SIZES[0].width, height: SIZES[0].height })
    await page.keyboard.press('Control+C')
    await promptReady(page)
  } finally {
    try {
      const info = await resolveBackend(page)
      if (createdId !== null) await rpc(page, info, 'profiles.delete', { id: createdId })
    } catch {
      // A cleanup that throws would replace the real failure with its own.
    }
    fixture.proc.kill('SIGKILL')
  }
})
