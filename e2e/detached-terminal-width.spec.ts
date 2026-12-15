import { existsSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { expect } from '@playwright/test'
import {
  bindEndpoint,
  endDaemonsUnder,
  openControlPlane,
  promptReady,
  standalone as test,
  VaultBackend,
} from './harness'
import { readStand } from './stand'

test.use({ viewport: { width: 1850, height: 1020 }, deviceScaleFactor: 2 })

test('output written with the window closed keeps the wide terminal rows', async ({ page }) => {
  const root = mkdtempSync(join(tmpdir(), 'nocx-detached-width-'))
  const backend = new VaultBackend(readStand().server, { root })
  const size = join(root, 'size')
  const print = join(root, 'print')
  const printed = join(root, 'printed')
  const release = join(root, 'release')
  const script = join(root, 'probe.sh')
  const line = 'DETACHED-OUTPUT-' + '0123456789'.repeat(13)
  const grid = page.locator('.pane.active .term-grid')
  const cols = (file: string) => Number(readFileSync(file, 'utf8').trim().split(/\s+/)[1])

  writeFileSync(
    script,
    [
      'while :; do',
      `  stty size > '${size}.next' && mv '${size}.next' '${size}'`,
      `  if [ -f '${print}' ]; then`,
      `    rm -f '${print}'`,
      `    stty size > '${printed}.next'`,
      `    printf '%s\\n' '${line}'`,
      '    i=0; while [ "$i" -lt 60 ]; do printf "detached filler %s\\n" "$i"; i=$((i+1)); done',
      `    mv '${printed}.next' '${printed}'`,
      '  fi',
      `  [ ! -f '${release}' ] || exit 0`,
      '  sleep 0.1',
      'done',
    ].join('\n'),
  )

  try {
    const endpoint = await backend.start()
    await bindEndpoint(page, endpoint)
    await page.goto('/')
    await promptReady(page)
    await page.keyboard.press('Meta+,')
    await page.locator('.ui-grouped-nav__item[data-item="Interface"] button').click()
    await page.locator('[data-key="tab.placement"] select').selectOption('vertical')
    await page.keyboard.press('Meta+w')
    await expect(page.locator('#vertical-tabstrip')).toHaveClass(/tabstrip-vertical/)
    await promptReady(page)
    const pane = page.locator('.pane.active')
    const sid = await pane.getAttribute('data-session-id')
    expect(sid).toBeTruthy()

    await page.keyboard.type(`sh '${script}'`)
    await page.keyboard.press('Enter')
    let wideCols = 0
    await expect
      .poll(async () => {
        wideCols = existsSync(size) ? cols(size) : 0
        return (
          wideCols > line.length && Number(await grid.getAttribute('aria-colcount')) === wideCols
        )
      })
      .toBe(true)

    await page.goto('about:blank')
    const control = await openControlPlane(endpoint.port, endpoint.token)
    try {
      await expect
        .poll(async () => {
          const result = (await control.call('sessions.live', {})) as {
            sessions: { sessionId: string; attached: boolean }[]
          }
          return result.sessions.find((session) => session.sessionId === sid)?.attached
        })
        .toBe(false)
    } finally {
      control.close()
    }

    const restarted = await backend.restart()
    writeFileSync(print, '')
    await expect.poll(() => existsSync(printed)).toBe(true)
    const detachedCols = cols(printed)

    await bindEndpoint(page, restarted)
    await page.goto('/')
    await expect(pane).toHaveAttribute('data-session-id', sid!)
    await expect(grid).toHaveAttribute('aria-colcount', String(wideCols))
    await expect.poll(() => cols(size)).toBe(wideCols)
    expect(detachedCols, 'PTY columns while the window was closed').toBe(wideCols)

    writeFileSync(release, '')
    await expect(
      pane.locator('.cmd-output .term-line, .cmd-output .term-grid-row').filter({ hasText: line }),
    ).toBeVisible()
  } finally {
    backend.stop()
    await endDaemonsUnder(backend.isolatedHome)
  }
})
