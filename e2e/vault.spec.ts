/**
 * e2e: Vault full-path coverage.
 *
 * Drives the real frontend against cmd/nocx-server, walking the exact path a
 * user walks — no mocked components, no unit-test stubs. Each case owns a
 * clean XDG directory so every run begins uninitialised.
 *
 * Cases 1 and 2 verify vault persistence across a backend restart. The
 * Wails shim resolves the current launch's endpoint after each reload.
 *
 * Case 3 uses an isolated Linux Secret Service and skips on hosts without
 * its tools.
 */
import { expect, type Page } from '@playwright/test'
import { spawn, spawnSync } from 'node:child_process'
import { createInterface } from 'node:readline'
import { generateKeyPairSync } from 'node:crypto'
import { mkdtempSync, mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import {
  standalone as base,
  VaultBackend,
  appReadyForInput,
  bindEndpoint,
  bindResolvableEndpoint,
  openControlPlane,
  settingsReady,
  setUpVaultThroughTheSheet,
  type BackendEndpoint,
  type DisposableRoot,
} from './harness'
import { traceparentForTest } from './trace-context.mts'
import { readStand } from './stand'
import { startSshd, stopSshd, authenticatedConnectionsForUser } from './sshd-fixture'
import { observeControlPlane } from './control-plane'
import { addSecretFromLock, pressLock } from './secret-field'
import type { SSHProfile } from '../frontend/src/profiles'

/** The stand is started by the worker fixture after test collection. */
const serverBin = () => readStand().server

async function bindVaultRestart(
  page: Page,
  currentEndpoint: () => BackendEndpoint | Promise<BackendEndpoint>,
): Promise<void> {
  const traceparent = traceparentForTest(base.info().testId)
  await bindResolvableEndpoint(page, async () => ({
    ok: true,
    host: '127.0.0.1',
    ...(await currentEndpoint()),
    kind: '',
    message: '',
    remedy: '',
    traceparent,
  }))
}

// Two distinct ports so restart never conflicts with the first instance's
// TIME_WAIT. Both are outside the ranges used by `wails dev` (34115), the
// e2e suite default (9876), `dev-web.sh` (9880/5180), and `npm run dev` (5173).

// ── Helpers ────────────────────────────────────────────────────────────────

interface XdgDirsResult {
  root: string
  data: string
  config: string
  cache: string
}

/** Create a temp directory with data/config/cache subdirs for one test case. */
function createXdgDirs(): XdgDirsResult {
  const root = mkdtempSync(join(tmpdir(), 'nocx-vault-'))
  for (const d of ['data', 'config', 'cache'] as const)
    mkdirSync(join(root, d), { recursive: true })
  return {
    root,
    data: join(root, 'data'),
    config: join(root, 'config'),
    cache: join(root, 'cache'),
  }
}

function asDisposableRoot(r: XdgDirsResult): DisposableRoot {
  return { root: r.root }
}

/**
 * The unlock sheet, identified by the action every one of its tabs carries.
 *
 * Not by its title: it reads "Unlock the vault to open this connection", naming
 * the reason it is asking, and a filter on "Unlock Vault" matched nothing. Not
 * by #vault-unlock-passphrase either: that field belongs to ONE tab, so a
 * "the sheet closed" assertion written against it also passes when the user has
 * merely switched to Recovery code — true for the wrong reason.
 */
function unlockSheet(page: Page) {
  return page
    .getByRole('dialog')
    .filter({ has: page.getByRole('button', { name: 'Unlock', exact: true }) })
}

const test = base

// ── Case 1: No keyring — full round trip ──────────────────────────────────

test.describe('Vault — no keyring, full round trip', () => {
  test.use({ viewport: { width: 1280, height: 900 } })

  let backend: VaultBackend
  let xdg: XdgDirsResult

  test.beforeAll(() => {
    xdg = createXdgDirs()
    // `true` = no Secret Service for this backend, regardless of the session
    // the suite runs in. These two cases are ABOUT the passphrase path.
    backend = new VaultBackend(serverBin(), asDisposableRoot(xdg))
  })

  test.afterAll(() => {
    backend?.stop()
  })

  test('saves password, sets up vault, persists across restart, unlocks with passphrase, connects', async ({
    page,
  }) => {
    // ── Phase 1: first backend ──────────────────────────────────────────
    // Load the renderer while the backend starts. The shim waits for discovery
    // before returning an endpoint to the renderer's first connection attempt.
    let endpoint: BackendEndpoint | Promise<BackendEndpoint> = backend.start()
    await Promise.all([
      endpoint,
      bindVaultRestart(page, () => endpoint).then(() =>
        page.goto('/', { waitUntil: 'domcontentloaded' }),
      ),
    ])
    // Wait for the app to load and show the initial tab.
    await expect(page.locator('.nocx-tab-title').first()).not.toHaveText('', { timeout: 10_000 })
    await appReadyForInput(page)

    // Open Settings via keyboard shortcut.
    await page.keyboard.press('Meta+,')
    await settingsReady(page)

    // Click "Connections" in the left rail.
    await page.locator('.ui-grouped-nav__item[data-item="connections"]').click()
    await expect(page.locator('.cm-root')).toBeVisible({ timeout: 5000 })
    await expect(
      page.locator('[role="toolbar"]').getByRole('button', { name: '+ New connection' }),
    ).toBeVisible()

    // Click "+ New connection". This opens a quick-connect dialog asking for
    // a host or connection string.
    await page.locator('[role="toolbar"]').getByRole('button', { name: '+ New connection' }).click()
    await expect(page.getByRole('dialog').filter({ hasText: 'New Connection' })).toBeVisible({
      timeout: 5000,
    })

    // Enter a connection string (just "localhost") and click "Next" to open
    // the full profile form.
    await page.getByRole('dialog').getByLabel('Host or connection string').fill('localhost')
    await page.getByRole('dialog').getByRole('button', { name: 'Next', exact: true }).click()
    await expect(page.locator('.cm-form')).toBeAttached({ timeout: 5000 })

    // Fill in the profile form (Name, Host) on the General tab.
    await page.locator('#profile-name').fill('Vault Test')
    await page.locator('#profile-host').fill('localhost')

    // Switch to the Authentication tab for user + password fields.
    await page.locator('.cm-form').getByRole('tab', { name: 'Authentication' }).click()
    await page.locator('#profile-auth-user').fill('vault-test-user')

    // Set auth mode to 'password' using the radiogroup's accessible label.
    await page
      .getByRole('radiogroup', { name: 'Authentication method' })
      .getByRole('radio', { name: 'Password' })
      .click()

    // Verify the radio is checked and the password action appeared.
    await expect(
      page
        .getByRole('radiogroup', { name: 'Authentication method' })
        .getByRole('radio', { name: 'Password' }),
    ).toHaveAttribute('aria-checked', 'true', { timeout: 3000 })

    // ── Phase 2: the lock, and the vault setup it raises ────────────────
    // There is no "Set Password" button any more (nocx-3o0ed.4): the password
    // is ONE field, and the door onto the vault is the lock on it. Pressing
    // the lock is an explicit request (ui/secret-picker.ts), so an
    // uninitialized vault answers with the real setup surface rather than an
    // offer row — which is why the SETUP now comes before the password
    // dialog, and not after it as it did when "Set Password" opened the
    // PasswordEditor first and the mint discovered the missing vault.
    //
    // Identified by what it CONTAINS, not by its text. The connection form is
    // itself a role="dialog" and the setup sheet opens inside it, so both
    // `hasText` and `has:` match the ancestor as well as the sheet — a
    // descendant's text and contents are the ancestor's too. The overlay is
    // the sheet's own container and nothing wraps it.
    const pwField = page.locator('#profile-auth-password')
    await expect(pwField).toBeVisible({ timeout: 3000 })
    await pressLock(pwField)

    const setupDialog = page
      .locator('.ui-prompt-overlay')
      .filter({ has: page.locator('#vault-setup-passphrase') })
    await expect(setupDialog).toBeVisible({ timeout: 10_000 })

    // From the passphrase to the sheet closing, ONE owner answers the sheet:
    // setUpVaultThroughTheSheet presses and then looks, so both of this file's
    // CI failures of 2026-10-21 are survivable there — the press the sheet
    // never heard (job 119215257557: no vault.setup ever left, snapshot still
    // on step 1 with both buttons live) and the answer that legitimately
    // outlived a blind budget (job 119202248263: vault.setup worked 12.78 s
    // against this file's private 10 s wait; 0.14–0.59 s is typical on the
    // same runner). What THIS spec still owns is the lock: an uninitialized
    // vault must answer it with the sheet, asserted above — and the helper
    // hands back the code block it waited for, the thing under test.
    const code = await setUpVaultThroughTheSheet(page, 'my-master-passphrase-42')
    expect(code.length).toBeGreaterThan(10)

    // ── Phase 2b: the password itself ───────────────────────────────────
    // The setup sheet took the surface, so the panel closed with it and the
    // person presses the lock again — this time onto an OPEN vault, which
    // answers with its list. The vault is empty, so the row left to take is
    // the create row, and on a connection's password field a new secret IS a
    // password: it raises the same generator dialog "Set Password" used to,
    // and what it makes is minted and bound by the same call.
    await addSecretFromLock(page, pwField)

    // The PasswordEditor's OWN field, by id. A bare
    // `[role="dialog"] input[type="password"]` used to be unique and stopped
    // being so: the vault setup sheet holds two password fields of its own,
    // so a bare selector resolved to those instead — and on webkit, which
    // gets there faster, it resolved to both and failed strict mode.
    const pwInput = page.locator('#password-value')
    await expect(pwInput).toBeVisible({ timeout: 3000 })
    await pwInput.fill('test-password-123')
    // Click the dialog's primary action button to confirm password.
    await page.getByRole('button', { name: 'OK' }).click()
    // Wait for the PasswordEditor to close.
    await expect(pwInput).not.toBeVisible({ timeout: 3000 })

    // The mint bound the row: the field holds the reference now, which is the
    // binding this phase exists to make and the state Phase 3 reloads. This
    // assertion is new — the old flow had nothing on screen to check it by,
    // and read the binding only from the restart that followed.
    await expect(pwField).toHaveValue(/^\{\{secret:.+\}\}$/, { timeout: 10_000 })

    // Back in the connection form, which never closed: save it.
    await page.getByRole('button', { name: 'Create Connection', exact: true }).click()

    // Verify the profile appears in the connection list (evidence the save
    // went through).
    await expect(page.locator('.ui-collection-row').filter({ hasText: 'Vault Test' })).toBeVisible({
      timeout: 10_000,
    })

    // ── Phase 3: restart backend ────────────────────────────────────────
    endpoint = await backend.restart()
    await page.reload({ waitUntil: 'domcontentloaded' })

    // Wait for app to reinitialize.
    await expect(page.locator('.nocx-tab-title').first()).not.toHaveText('', { timeout: 10_000 })
    await appReadyForInput(page)

    // Re-open Settings and navigate back to Connections.
    await page.keyboard.press('Meta+,')
    await settingsReady(page)
    await page.locator('.ui-grouped-nav__item[data-item="connections"]').click()
    await expect(page.locator('.cm-root')).toBeVisible({ timeout: 5000 })

    // The saved profile should be in the list.
    await expect(page.locator('.ui-collection-row').filter({ hasText: 'Vault Test' })).toBeVisible({
      timeout: 10_000,
    })

    // Capture tab count before Connect.
    const tabsBeforeConnect = await page.locator('.nocx-tab-title').count()

    // Click the row-level "Connect" button (ariaLabel="Connect to Vault Test").
    await page.getByRole('button', { name: 'Connect to Vault Test' }).click()

    // The UnlockDialog should appear (vault is sealed).
    // Identified by the field it holds, not by a title. The sheet reads
    // "Unlock the vault to open this connection" — it names the reason it is
    // asking, which is the point of it — so a filter on the words "Unlock
    // Vault" matched nothing and the test blamed the dialog for not appearing.
    const unlockDialog = unlockSheet(page)
    await expect(unlockDialog).toBeVisible({ timeout: 10_000 })

    // ── Phase 5: unlock with passphrase ─────────────────────────────────
    await page.getByRole('dialog').getByRole('button', { name: 'Passphrase', exact: true }).click()
    await page.locator('#vault-unlock-passphrase').fill('my-master-passphrase-42')
    await page.getByRole('dialog').getByRole('button', { name: 'Unlock', exact: true }).click()

    // Dialog closes after successful unseal.
    await expect(unlockDialog).not.toBeVisible({ timeout: 10_000 })

    // ── Phase 6: deferred Connect runs after unlock → new SSH tab ───────
    // ensureBeforeSave stored the pending action when Connect was clicked;
    // unlocking the vault fires it, creating a terminal tab.
    await expect(page.locator('.nocx-tab-title')).toHaveCount(tabsBeforeConnect + 1, {
      timeout: 15_000,
    })
    // Verify the new tab is not Settings.
    await expect(page.locator('.nocx-tab-title').last()).not.toHaveText('Settings')
  })
})

test('a new SSH connection follows its group login and Vault password after rotation', async ({
  page,
}) => {
  const dirs = createXdgDirs()
  const backend = new VaultBackend(serverBin(), asDisposableRoot(dirs))
  const endpoint = await backend.start()
  const wire = await openControlPlane(endpoint.port, endpoint.token)
  const fixture = await startSshd({
    home: dirs.cache,
    cwd: dirs.cache,
    args: ['-password', 'fixture-second'],
  })
  try {
    const ssh = join(backend.isolatedHome, '.ssh')
    mkdirSync(ssh, { recursive: true, mode: 0o700 })
    writeFileSync(join(ssh, 'known_hosts'), `${fixture.knownHosts}\n`)
    await wire.call('vault.setup', { passphrase: 'group-fixture-vault' })
    const save = async (name: string) =>
      (
        (await wire.call('secrets.savePassword', {
          name,
          password: `fixture-${name}`,
        })) as { row: string }
      ).row
    const group = {
      id: 'g-prod',
      name: 'Production',
      defaults: {
        user: 'deploy',
        auth: 'password',
        passwordSecret: await save('first'),
      },
    }
    await wire.call('groups.create', group)
    await wire.call('groups.create', { id: 'g-leaf', name: 'Leaf', parentGroupId: group.id })
    await bindEndpoint(page, endpoint)
    await page.goto('/')
    await appReadyForInput(page)
    await page.keyboard.press('Meta+,')
    await settingsReady(page)
    await page.locator('.ui-grouped-nav__item[data-item="connections"]').click()
    await page.locator('[role="toolbar"]').getByRole('button', { name: '+ New connection' }).click()
    await page.locator('#quick-connect-input').fill(`${fixture.host}:${fixture.port}`)
    await page.getByRole('button', { name: 'Next', exact: true }).click()
    await page.locator('.cm-form').getByRole('combobox', { name: 'Group' }).selectOption('g-leaf')
    await page.locator('.cm-form').getByRole('tab', { name: 'Authentication' }).click()
    await expect(page.locator('#profile-auth-user')).toHaveValue('deploy')
    await page.getByRole('button', { name: 'Create Connection', exact: true }).click()
    await expect(page.locator('.cm-form')).not.toBeVisible()
    const profiles = (await wire.call('profiles.list', {})) as SSHProfile[]
    const profile = profiles.find((p) => p.options.host === fixture.host)!
    for (const key of ['user', 'auth', 'passwordSecret'])
      expect(profile.options).not.toHaveProperty(key)
    const check = async () => {
      const result = await wire.call('profiles.effective', { ids: [profile.id] })
      expect(result).toMatchObject({
        profiles: [
          {
            fields: {
              user: { value: group.defaults.user },
              auth: { value: 'password' },
              passwordSecret: {
                value: group.defaults.passwordSecret,
                source: { kind: 'group', id: group.id },
              },
            },
          },
        ],
      })
    }
    await check()
    const oldRow = group.defaults.passwordSecret
    group.defaults.user = fixture.user
    group.defaults.passwordSecret = await save('second')
    await wire.call('groups.apply', [group])
    await check()
    expect(await wire.call('secrets.usage', { row: oldRow })).toMatchObject({ profiles: [] })
    expect(await wire.call('secrets.usage', { row: group.defaults.passwordSecret })).toMatchObject({
      profiles: [{ profileId: profile.id, source: 'group', groupId: group.id }],
    })
    expect(await wire.call('connections.test', { profileId: profile.id })).toMatchObject({
      outcome: 'accepted',
    })
    await expect.poll(() => authenticatedConnectionsForUser(fixture, fixture.user)).toBe(1)
    await page.locator('.ui-grouped-nav__item[data-item="secrets"]').click()
    await page.getByRole('button', { name: 'Delete second', exact: true }).click()
    await expect(
      page
        .getByRole('dialog')
        .filter({ has: page.getByRole('button', { name: 'Delete secret', exact: true }) }),
    ).toContainText(profile.name)
  } finally {
    wire.close()
    backend.stop()
    await stopSshd(fixture)
  }
})

test('duplicates Vault-bound SSH profiles after unlock and keeps the original bindings', async ({
  page,
}) => {
  const backend = new VaultBackend(serverBin(), asDisposableRoot(createXdgDirs()))
  const endpoint = await backend.start()
  const wire = await openControlPlane(endpoint.port, endpoint.token)
  try {
    const vaultPassphrase = 'vault-for-duplicate-test'
    const keyPassphrase = 'test-key-passphrase'
    const { privateKey } = generateKeyPairSync('rsa', {
      modulusLength: 2048,
      privateKeyEncoding: {
        type: 'pkcs1',
        format: 'pem',
        cipher: 'aes-256-cbc',
        passphrase: keyPassphrase,
      },
      publicKeyEncoding: { type: 'spki', format: 'pem' },
    })
    await wire.call('vault.setup', { passphrase: vaultPassphrase })
    const password = (await wire.call('secrets.savePassword', {
      name: 'Duplicate fixture password',
      password: 'fixture-login-password',
    })) as { row: string }
    const key = (await wire.call('secrets.saveKeyMaterial', {
      name: 'Duplicate fixture key',
      keyText: privateKey,
    })) as { row: string }
    const passphrase = (await wire.call('secrets.saveKeyPassphrase', {
      name: 'Duplicate fixture key passphrase',
      keyRow: key.row,
      passphrase: keyPassphrase,
    })) as { row: string }
    const bindings = {
      passwordSecret: password.row,
      keySecret: key.row,
      keyPassphraseSecret: passphrase.row,
    }
    const sourceName = '🧪'.repeat(200)
    const firstCopyName = `${'🧪'.repeat(196)} (2)`
    const renamedCopy = 'x'.repeat(200)
    const renamedStem = 'x'.repeat(196)
    const source = (await wire.call('profiles.create', {
      type: 'ssh',
      name: sourceName,
      options: {
        host: 'clone.example',
        user: 'tester',
        auth: 'publicKey',
        helperConsent: 'granted',
        ...bindings,
      },
    })) as SSHProfile
    await wire.call('vault.seal', {})

    let inventoryRequests = 0
    observeControlPlane(page, ({ direction, message }) => {
      if (direction === 'sent' && message.method === 'vault.inventory') inventoryRequests++
    })
    await bindEndpoint(page, endpoint)
    await page.goto('/')
    await appReadyForInput(page)
    await page.keyboard.press('Meta+,')
    await settingsReady(page)
    await page.locator('.ui-grouped-nav__item[data-item="connections"]').click()
    await page.getByRole('button', { name: `Duplicate ${sourceName}`, exact: true }).click()

    const unlock = page.getByRole('dialog', { name: /^Unlock the vault/ })
    const name = page.locator('#profile-name')
    const create = page.getByRole('button', { name: 'Create Connection', exact: true })
    await expect(unlock).toBeVisible()
    await unlock.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(name).toHaveValue(firstCopyName)
    await page.getByRole('checkbox', { name: 'Add more' }).check()

    await create.click()
    await expect(unlock).toBeVisible()
    const listProfiles = async () => (await wire.call('profiles.list', {})) as SSHProfile[]
    expect((await listProfiles()).map((profile) => profile.id)).toEqual([source.id])
    await unlock.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(unlock).not.toBeVisible()
    await expect(name).toHaveValue(firstCopyName)
    expect((await listProfiles()).map((profile) => profile.id)).toEqual([source.id])

    await create.click()
    await expect(unlock).toBeVisible()
    await unlock.getByRole('button', { name: 'Passphrase', exact: true }).click()
    await page.locator('#vault-unlock-passphrase').fill(vaultPassphrase)
    await unlock.getByRole('button', { name: 'Unlock', exact: true }).click()

    await expect(name).toHaveValue(`${'🧪'.repeat(196)} (3)`)
    const tooLong = 'x'.repeat(201)
    await name.fill(tooLong)
    await create.click()
    await expect(page.getByText(/Could not save the connection:/)).toBeVisible()
    await expect(name).toHaveValue(tooLong)
    expect(await listProfiles()).toHaveLength(2)

    await name.fill(renamedCopy)
    await create.click()
    await expect(name).toHaveValue(`${renamedStem} (2)`)
    await create.click()
    await expect(name).toHaveValue(`${renamedStem} (3)`)
    await page.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(name).toHaveCount(0)

    const profiles = await listProfiles()
    expect(profiles).toHaveLength(4)
    expect(new Set(profiles.map((profile) => profile.id)).size).toBe(4)
    expect(profiles.find((profile) => profile.id === source.id)).toEqual(source)
    const copies = profiles.filter((profile) => profile.id !== source.id)
    expect(new Set(copies.map((copy) => copy.name))).toEqual(
      new Set([firstCopyName, renamedCopy, `${renamedStem} (2)`]),
    )
    // The only inventory calls are for the pickers in the four open editors.
    await expect.poll(() => inventoryRequests).toBe(4)
    for (const copy of copies) {
      expect(copy.options).toMatchObject(bindings)
      expect(copy.options).not.toHaveProperty('port')
      expect(copy.options).not.toHaveProperty('helperConsent')
    }
  } finally {
    wire.close()
    backend.stop()
  }
})

// ── Case 2: recovery code unseal ──────────────────────────────────────────

test.describe('Vault — recovery code unseal', () => {
  test.use({ viewport: { width: 1280, height: 900 } })
  let backend: VaultBackend
  let xdg: XdgDirsResult

  test.beforeAll(() => {
    xdg = createXdgDirs()
    // `true` = no Secret Service for this backend, regardless of the session
    // the suite runs in. These two cases are ABOUT the passphrase path.
    backend = new VaultBackend(serverBin(), asDisposableRoot(xdg))
  })

  test.afterAll(() => {
    backend?.stop()
  })

  test('unseals with recovery code after restart', async ({ page }) => {
    // ── Phase 1: first backend ──────────────────────────────────────────
    let endpoint: BackendEndpoint | Promise<BackendEndpoint> = backend.start()
    await Promise.all([endpoint, bindVaultRestart(page, () => endpoint).then(() => page.goto('/'))])
    await expect(page.locator('.nocx-tab-title').first()).not.toHaveText('', { timeout: 10_000 })
    await appReadyForInput(page)

    // Open Settings, Connections, create profile with password (same as case 1).
    await page.keyboard.press('Meta+,')
    await settingsReady(page)
    await page.locator('.ui-grouped-nav__item[data-item="connections"]').click()
    await expect(page.locator('.cm-root')).toBeVisible({ timeout: 5000 })
    await page.locator('[role="toolbar"]').getByRole('button', { name: '+ New connection' }).click()
    await expect(page.getByRole('dialog').filter({ hasText: 'New Connection' })).toBeVisible({
      timeout: 5000,
    })
    await page.getByRole('dialog').getByLabel('Host or connection string').fill('localhost')
    await page.getByRole('dialog').getByRole('button', { name: 'Next', exact: true }).click()
    await expect(page.locator('.cm-form')).toBeAttached({ timeout: 5000 })

    // Fill in Name, Host on the General tab, then switch to Authentication.
    await page.locator('#profile-name').fill('Recovery Test')
    await page.locator('#profile-host').fill('localhost')
    await page.locator('.cm-form').getByRole('tab', { name: 'Authentication' }).click()
    await page.locator('#profile-auth-user').fill('recovery-user')
    await page
      .getByRole('radiogroup', { name: 'Authentication method' })
      .getByRole('radio', { name: 'Password' })
      .click()

    // The lock is the door onto the vault (nocx-3o0ed.4), and pressing it is
    // an explicit request — so an uninitialized vault answers with the setup
    // sheet FIRST, and the password dialog comes after it. Case 1 says the
    // same thing at length.
    const pwField = page.locator('#profile-auth-password')
    await expect(pwField).toBeVisible({ timeout: 3000 })
    await pressLock(pwField)

    const setupDialog = page
      .locator('.ui-prompt-overlay')
      .filter({ has: page.locator('#vault-setup-passphrase') })
    await expect(setupDialog).toBeVisible({ timeout: 10_000 })

    // One owner from here to the sheet closing (case 1 says why at length);
    // the code comes back because Phase 3 unseals with it after the restart.
    const recoveryCode = await setUpVaultThroughTheSheet(page, 'recovery-passphrase-99')
    expect(recoveryCode.length).toBeGreaterThan(10)

    // Now the password: the lock again, onto an open and empty vault, whose
    // create row raises the generator and whose result is minted and bound.
    await addSecretFromLock(page, pwField)
    const pwInput = page.locator('#password-value')
    await expect(pwInput).toBeVisible({ timeout: 3000 })
    await pwInput.fill('test-password-456')
    await page.getByRole('button', { name: 'OK' }).click()
    await expect(pwInput).not.toBeVisible({ timeout: 3000 })
    await expect(pwField).toHaveValue(/^\{\{secret:.+\}\}$/, { timeout: 10_000 })

    // Save the connection.
    await page.getByRole('button', { name: 'Create Connection', exact: true }).click()

    // Verify the profile appears in the connection list.
    await expect(
      page.locator('.ui-collection-row').filter({ hasText: 'Recovery Test' }),
    ).toBeVisible({
      timeout: 10_000,
    })

    // ── Phase 2: restart ────────────────────────────────────────────────
    endpoint = await backend.restart()
    await page.reload()

    await expect(page.locator('.nocx-tab-title').first()).not.toHaveText('', { timeout: 10_000 })
    await appReadyForInput(page)

    // Navigate back to Settings → Connections.
    await page.keyboard.press('Meta+,')
    await settingsReady(page)
    await page.locator('.ui-grouped-nav__item[data-item="connections"]').click()
    await expect(page.locator('.cm-root')).toBeVisible({ timeout: 5000 })

    // Verify the profile is in the list (persisted across restart).
    await expect(
      page.locator('.ui-collection-row').filter({ hasText: 'Recovery Test' }),
    ).toBeVisible({
      timeout: 10_000,
    })

    // Capture tab count before Connect.
    const tabsBeforeConnect = await page.locator('.nocx-tab-title').count()

    // Click the row-level Connect button.
    await page.getByRole('button', { name: 'Connect to Recovery Test' }).click()

    // Identified by the field it holds, not by a title. The sheet reads
    // "Unlock the vault to open this connection" — it names the reason it is
    // asking, which is the point of it — so a filter on the words "Unlock
    // Vault" matched nothing and the test blamed the dialog for not appearing.
    const unlockDialog = unlockSheet(page)
    await expect(unlockDialog).toBeVisible({ timeout: 10_000 })

    // ── Phase 3: unlock with recovery code ──────────────────────────────
    await page
      .getByRole('dialog')
      .getByRole('button', { name: 'Recovery code', exact: true })
      .click()
    await page.locator('#vault-unlock-recovery').fill(recoveryCode)
    await page.getByRole('dialog').getByRole('button', { name: 'Unlock', exact: true }).click()

    await expect(unlockDialog).not.toBeVisible({ timeout: 10_000 })

    // Deferred Connect runs after unlock → new SSH tab.
    await expect(page.locator('.nocx-tab-title')).toHaveCount(tabsBeforeConnect + 1, {
      timeout: 15_000,
    })
    await expect(page.locator('.nocx-tab-title').last()).not.toHaveText('Settings')
  })
})

// ── Case 3: a reachable keyring changes nothing ───────────────────────────

test.describe('Vault — a reachable keyring still asks for a passphrase', () => {
  test.use({ viewport: { width: 1280, height: 900 } })
  // This case INVERTED on 2026-08-29 and its build is the reason to keep it.
  // It used to assert that a machine with a working Secret Service was set up
  // with no sheet at all: `vault.setup({})` put the root key in the keystore
  // and minted no recovery code. ADR-0050 step 1 removed that mode, so what
  // this case now proves is the epic's happy path — that the machine which
  // used to be set up behind the person's back is asked, like every other,
  // and leaves with a recovery code.
  test('vault setup asks for a passphrase even where gnome-keyring is reachable', async ({
    page,
  }) => {
    const missingTools = ['dbus-run-session', 'gnome-keyring-daemon', 'dbus-send'].filter(
      (command) => spawnSync('sh', ['-c', 'command -v "$1"', 'sh', command]).status !== 0,
    )
    test.skip(
      process.platform !== 'linux' || missingTools.length > 0,
      'requires Linux Secret Service tools',
    )

    const xdg = createXdgDirs()
    const backend = new VaultBackend(readStand().serverLoginSession, asDisposableRoot(xdg))
    // HOME alone cannot isolate a Secret Service. Own the bus and the keyring
    // in a child session, and give only the login-session build its address.
    const runtimeDir = join(xdg.root, 'run')
    mkdirSync(runtimeDir, { mode: 0o700 })
    const serviceHome = join(xdg.root, 'keyring')
    mkdirSync(serviceHome)
    const service = spawn(
      'dbus-run-session',
      [
        '--',
        'bash',
        '-eu',
        '-c',
        `
      gnome-keyring-daemon --foreground --unlock --components=secrets \
        < <(printf '%s' nocx-ci) >&2 &
      keyring_pid=$!
      trap 'kill "$keyring_pid" 2>/dev/null || true; wait "$keyring_pid" || true' EXIT
      for ((attempt=0; attempt<50; attempt++)); do
        if dbus-send --session --dest=org.freedesktop.DBus --print-reply --reply-timeout=250 \
          /org/freedesktop/DBus org.freedesktop.DBus.NameHasOwner string:org.freedesktop.secrets \
          | grep -q 'boolean true' && \
          dbus-send --session --dest=org.freedesktop.secrets --type=method_call \
          --print-reply --reply-timeout=250 /org/freedesktop/secrets org.freedesktop.DBus.Peer.Ping >/dev/null 2>&1; then
          printf '%s\n' "$DBUS_SESSION_BUS_ADDRESS"
          read -r || true
          exit 0
        fi
        kill -0 "$keyring_pid"
        sleep 0.1
      done
      exit 1
    `,
      ],
      {
        env: {
          PATH: process.env.PATH,
          HOME: serviceHome,
          XDG_RUNTIME_DIR: runtimeDir,
          XDG_CONFIG_HOME: serviceHome,
          XDG_DATA_HOME: serviceHome,
          XDG_CACHE_HOME: serviceHome,
        },
        stdio: ['pipe', 'pipe', 'pipe'],
      },
    )
    let serviceLog = ''
    service.stderr.on('data', (chunk: Buffer) => {
      serviceLog += chunk.toString()
    })
    const closed = new Promise<void>((resolve) => service.once('close', () => resolve()))
    // The shell prints the address only after the real service answers.
    const lines = createInterface({ input: service.stdout })
    try {
      const address = await new Promise<string>((resolve, reject) => {
        service.once('error', reject)
        lines.once('line', resolve)
        void closed.then(() => reject(new Error(`Secret Service failed to start:\n${serviceLog}`)))
      })
      const ep = await backend.start({ DBUS_SESSION_BUS_ADDRESS: address })
      await bindEndpoint(page, ep)

      await page.goto('/')
      await expect(page.locator('.nocx-tab-title').first()).not.toHaveText('', { timeout: 10_000 })
      await appReadyForInput(page)

      // Open Settings → Connections → create connection with password.
      await page.keyboard.press('Meta+,')
      await settingsReady(page)
      await page.locator('.ui-grouped-nav__item[data-item="connections"]').click()
      await expect(page.locator('.cm-root')).toBeVisible({ timeout: 5000 })
      await page
        .locator('[role="toolbar"]')
        .getByRole('button', { name: '+ New connection' })
        .click()
      await expect(page.getByRole('dialog').filter({ hasText: 'New Connection' })).toBeVisible({
        timeout: 5000,
      })
      await page.getByRole('dialog').getByLabel('Host or connection string').fill('localhost')
      await page.getByRole('dialog').getByRole('button', { name: 'Next', exact: true }).click()
      await expect(page.locator('.cm-form')).toBeAttached({ timeout: 5000 })
      await page.locator('#profile-name').fill('Keyring Test')
      await page.locator('#profile-host').fill('localhost')
      await page.locator('.cm-form').getByRole('tab', { name: 'Authentication' }).click()
      await page.locator('#profile-auth-user').fill('keyring-user')
      await page
        .getByRole('radiogroup', { name: 'Authentication method' })
        .getByRole('radio', { name: 'Password' })
        .click()

      // THE SHEET, on the one machine that used to be exempt from it. The
      // lock is an explicit request onto an uninitialized vault, and there is
      // now exactly one answer to that on every machine: ask for a
      // passphrase (createVaultSecretSource.requestSetup). Cases 1 and 2
      // reach this same sheet with no Secret Service at all; this case has a
      // working one, and that is precisely why it is worth running.
      const pwField = page.locator('#profile-auth-password')
      await expect(pwField).toBeVisible({ timeout: 3000 })
      await pressLock(pwField)

      const setupDialog = page
        .locator('.ui-prompt-overlay')
        .filter({ has: page.locator('#vault-setup-passphrase') })
      await expect(setupDialog).toBeVisible({ timeout: 10_000 })

      // AND A RECOVERY CODE COMES BACK. This is the assertion the epic is
      // closed by: the silent path minted none, so the person who lost that
      // keychain item had lost the vault with no second way in. Its presence
      // here is the difference, not the sheet — and the journey to it is the
      // one owner's (case 1 says why).
      const recoveryCode = await setUpVaultThroughTheSheet(page, 'keyring-master-passphrase-7')
      expect(recoveryCode.length).toBeGreaterThan(10)

      // The sheet took the surface, so the panel closed with it: the person
      // presses the lock again, this time onto an OPEN vault.
      await addSecretFromLock(page, pwField)
      const pwInput = page.locator('#password-value')
      await expect(pwInput).toBeVisible({ timeout: 3000 })
      await pwInput.fill('keyring-password-789')
      await page.getByRole('button', { name: 'OK' }).click()
      await expect(pwInput).not.toBeVisible({ timeout: 3000 })
      await expect(pwField).toHaveValue(/^\{\{secret:.+\}\}$/, { timeout: 10_000 })

      // The vault is open and holds the secret, so the save completes with no
      // further asking: the connection list shows the profile.
      await page.getByRole('button', { name: 'Create Connection', exact: true }).click()

      await expect(
        page.locator('.ui-collection-row').filter({ hasText: 'Keyring Test' }),
      ).toBeVisible({
        timeout: 10_000,
      })

      // Answered once, not once per save. The sheet is gone and stays gone.
      await expect(page.getByRole('dialog').filter({ hasText: 'Set Up Vault' })).not.toBeVisible({
        timeout: 3000,
      })
      await expect(page.getByRole('dialog').filter({ hasText: 'Unlock Vault' })).not.toBeVisible({
        timeout: 3000,
      })
    } finally {
      try {
        backend.stop()
      } finally {
        lines.close()
        service.stdin.end()
        await closed
      }
    }
  })
})
