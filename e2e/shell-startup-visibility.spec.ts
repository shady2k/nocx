import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'

import { appReadyForInput, test, expect, openControlPlane, resolveBackend } from './harness'
import { readStand } from './stand'
import { hostKeyFingerprint, recordHostMethod, startSshd, stopSshd } from './sshd-fixture'

const CHECKING = 'Checking this shell…'
const COMMAND = 'sleep 20'

// This is a user's first action in a new remote pane. Submit through the real
// composer while startup is still being checked; waiting for readiness first
// would skip the defect this test guards against.
test('a command submitted during shell startup has a visible running block', async ({ page }) => {
  const remoteHome = mkdtempSync(join(tmpdir(), 'nocx-shell-startup-remote-'))
  const startupRelease = join(remoteHome, '.startup-release')
  writeFileSync(
    join(remoteHome, '.bashrc'),
    'while [ ! -e "$HOME/.startup-release" ]; do sleep 0.05; done\n',
  )
  const fixture = await startSshd({ home: remoteHome, cwd: remoteHome })
  let profileId: string | null = null
  const profileName = `startup-visibility-${Date.now()}`
  try {
    expect(fixture.host).not.toBe('')

    await page.goto('/')
    await appReadyForInput(page)
    const backend = await resolveBackend(page)
    const sshDir = join(readStand().home, '.ssh')
    mkdirSync(sshDir, { recursive: true, mode: 0o700 })
    writeFileSync(join(sshDir, 'known_hosts'), `${fixture.knownHosts}\n`)

    const wire = await openControlPlane(backend.port, backend.token)
    try {
      const profile = (await wire.call('profiles.create', {
        type: 'ssh',
        name: profileName,
        options: {
          host: fixture.host,
          port: fixture.port,
          user: fixture.user,
          keyPath: fixture.userKey,
        },
      })) as { id: string }
      profileId = profile.id
      await recordHostMethod(
        page,
        { port: backend.port, token: backend.token },
        hostKeyFingerprint(fixture.knownHosts),
        'script',
      )
    } finally {
      wire.close()
    }

    await page.keyboard.press('Control+Shift+P')
    const search = page.locator('.quick-connect__search input')
    await expect(page.locator('.quick-connect__item').first()).toContainText('Local shell')
    await search.fill(profileName)
    await expect(page.locator('.quick-connect__item').first()).toContainText(profileName)
    await page.keyboard.press('Enter')

    await expect(page.locator('#pane-2')).toBeVisible()
    const pane = page.locator('#pane-2')
    const checking = pane.getByRole('status', { name: CHECKING })
    const editor = pane.locator('.nocx-editor-input')
    // THE PANE'S OWN ACCOUNT OF WHICH SHELL IT SHOWS (design §5.2): `plain:*`
    // while the attempt is still racing, `integrated:none` after the quiet
    // swap. It is the observable the neighbouring order rows read.
    const head = pane.locator('[data-testid="connection-head"]')
    await editor.focus()
    await editor.fill(COMMAND)
    await expect(editor).toHaveText(COMMAND)
    await expect(checking).toBeVisible({ timeout: 0 })
    await page.keyboard.press('Enter')

    // HELD, NOT SENT. The composer gave the line up and nothing reached the
    // plain shell the pane is showing: no block, no running header. This is
    // the whole boundary the spec exists for — a startup submit is not early
    // input, and the order must not count it as one.
    await expect(editor).toHaveText('')
    await expect(pane.locator('.cmd-block')).toHaveCount(0)
    await expect(pane.locator('.ui-process-bar')).toHaveCount(0)

    // The startup chain may run now. In CI the integrated shell proves its
    // prompt only after the order's pause, so the plain shell is what the pane
    // has; the proved shell replaces it quietly once it is done.
    writeFileSync(startupRelease, '')
    await expect(head).toHaveAttribute('data-attempt', /^plain:/, { timeout: 120_000 })
    await expect(head).toHaveAttribute('data-attempt', 'integrated:none', { timeout: 180_000 })

    // THE LINE IS THE PERSON'S DRAFT AGAIN, in the shell that replaced the one
    // it was held for — never written into either shell on its own.
    await expect(editor).toBeVisible()
    await expect(editor).toHaveText(COMMAND)
    await editor.focus()
    await page.keyboard.press('Enter')

    await expect(pane.locator('.cmd-header[data-variant="running"] .ui-spinner')).toBeVisible()
    await expect(pane.locator('.ui-process-bar')).toHaveCount(0)
    const block = pane.locator('.cmd-block.cmd-block-running').filter({ hasText: COMMAND })
    await expect(block).toBeVisible()
  } finally {
    if (profileId) {
      try {
        const backend = await resolveBackend(page)
        const wire = await openControlPlane(backend.port, backend.token)
        try {
          await wire.call('profiles.delete', { id: profileId })
        } finally {
          wire.close()
        }
      } catch {
        // Preserve the test's failure; cleanup is best-effort.
      }
    }
    // The shared fixture stops the sshd and reaps every shell it started, so
    // the home is quiet before it is removed (nocx-y5jx1.1). Cleanup stays
    // best-effort: a leftover temp dir must not report a failure the test
    // never had.
    try {
      await stopSshd(fixture)
    } catch {
      // Preserve the test's own result; the container's tmp takes the rest.
    }
    try {
      rmSync(remoteHome, { recursive: true, force: true })
    } catch {
      // Left for the container's tmp to take.
    }
  }
})
