// @vitest-environment jsdom
/**
 * Behavior tests for ConnectionsView — the user-facing list of SSH profiles.
 *
 * These tests cover what a user would notice breaking: filtering, live state,
 * probe (Test) outcome display, bound-secret display, the dialog editor, and
 * group-tree rendering. Internal refactors (save route, field revert, form
 * validation) are tested in connections.test.tsx.
 */
import { describe, it, expect, vi, afterEach } from 'vitest'
import { Show } from 'solid-js'
import { cleanup, render, fireEvent, within } from '@solidjs/testing-library'
import { ConnectionsView } from './connections'
import { ProfileClient } from './profiles'
import { createVaultState, UnlockDialog, type VaultController } from './vault'
import type { VaultClient, InventoryEntry } from './vault-client'
import type { DialogClient } from './dialog-client'
import { Dispatcher, RpcError } from './dispatcher'
import { fixedEndpoint } from './endpoint'
import { log } from './log'
import { setActiveLocale } from './i18n/locale-model'
import { clearToasts, toasts } from './ui'
import type {
  SSHProfile,
  ProfileGroup,
  EffectiveProfileDTO,
  SessionStatus,
  ConnectionTestResult,
  GroupImpactResponse,
  AuthMode,
  SSHAliasEntry,
} from './profiles'
import {
  bindSecretByTyping,
  bindSecretFromLock,
  pressLock,
  takePanelRow,
} from './secret-field-test-helpers'

const MOCK_PROFILES: SSHProfile[] = [
  {
    id: 'ssh:p1',
    type: 'ssh',
    name: 'prod-web',
    options: {
      host: 'web.example.com',
      port: 22,
      user: 'deploy',
      keepaliveInterval: 0,
      readyTimeout: 0,
      agentForward: false,
      canBeJumpServer: false,
    },
  },
  {
    id: 'ssh:p2',
    type: 'ssh',
    name: 'prod-db',
    group: 'group:prod',
    options: {
      host: 'db.example.com',
      port: 5432,
      user: 'admin',
      keepaliveInterval: 0,
      readyTimeout: 0,
      agentForward: false,
      canBeJumpServer: false,
    },
  },
  {
    id: 'ssh:p3',
    type: 'ssh',
    name: 'staging-web',
    options: {
      host: 'staging.example.com',
      port: 22,
      user: 'dev',
      keepaliveInterval: 0,
      readyTimeout: 0,
      agentForward: false,
      canBeJumpServer: false,
    },
  },
]

const MOCK_GROUPS: ProfileGroup[] = [{ id: 'group:prod', name: 'Production' }]

const MOCK_SECRET_ROWS: InventoryEntry[] = [
  {
    id: 'secrow:prod-key',
    name: 'Key for prod-web',
    kind: 'private-key',
    provider: 'test',
    ownerId: '',
    usedBy: 0,
    reachable: true,
  },
  {
    id: 'secrow:prod-pass',
    name: 'Password for prod-web',
    kind: 'password',
    provider: 'test',
    ownerId: '',
    usedBy: 0,
    reachable: true,
  },
]

const MOCK_EFFECTIVE_CRED: EffectiveProfileDTO = {
  id: 'ssh:p1',
  fields: {
    passwordSecret: {
      value: 'secrow:prod-pass',
      source: { kind: 'profile', id: 'ssh:p1', label: 'prod-web' },
    },
  },
}

const MOCK_SESSION_STATUSES: Record<string, SessionStatus> = {
  'ssh:p1': { live: true, lastUsed: '2026-07-28T12:00:00Z' },
  'ssh:p2': { live: false },
  'ssh:p3': { live: false },
}

// ── Mock helpers ────────────────────────────────────────────────────────

function createMockClient(overrides?: {
  profiles?: SSHProfile[]
  groups?: ProfileGroup[]
  secretRows?: InventoryEntry[]
  sessionStatuses?: Record<string, SessionStatus>
  effectiveProfiles?: EffectiveProfileDTO[]
  connectionTestResult?: ConnectionTestResult
  /** The live ~/.ssh/config aliases the editor checks a new host against. */
  aliases?: SSHAliasEntry[]
}) {
  const pc = new ProfileClient(new Dispatcher(fixedEndpoint(9876)))

  vi.spyOn(pc, 'listProfiles').mockResolvedValue(overrides?.profiles ?? [])
  vi.spyOn(pc, 'listGroups').mockResolvedValue(overrides?.groups ?? [])
  vi.spyOn(pc, 'sessionStatus').mockResolvedValue({ statuses: overrides?.sessionStatuses ?? {} })
  vi.spyOn(pc, 'loadEffective').mockResolvedValue({ profiles: overrides?.effectiveProfiles ?? [] })
  vi.spyOn(pc, 'previewDraft').mockResolvedValue({})
  const connectionTest = vi
    .spyOn(pc, 'connectionTest')
    .mockResolvedValue(overrides?.connectionTestResult ?? { outcome: 'accepted' })
  const trustHostKey = vi.spyOn(pc, 'trustHostKey').mockResolvedValue({ fingerprint: 'SHA256:abc' })
  // The host record: a saved connection has no method of its own, so the
  // editor asks the HOST through the backend (ADR-727g63tr decision 1). Every
  // mount stubs both calls; a test that is about either overrides it. The
  // default read answers a host whose key is known and whose method nobody
  // answered — the state a test that does not care about the field starts in.
  const hostMode = vi
    .spyOn(pc, 'hostMode')
    .mockImplementation((profileId) =>
      Promise.resolve({ profileId, mode: 'auto', hostKnown: true }),
    )
  const setHostMode = vi
    .spyOn(pc, 'setHostMode')
    .mockImplementation((profileId, mode) => Promise.resolve({ profileId, mode }))
  // The alias provider is read once per mount for the editor's "this shadows
  // an alias" hint; a test that is about that hint overrides it.
  const listSSHAliases = vi
    .spyOn(pc, 'listSSHAliases')
    .mockResolvedValue({ aliases: overrides?.aliases ?? [], unavailable: null })
  return { client: pc, connectionTest, trustHostKey, hostMode, setHostMode, listSSHAliases }
}

function mount(
  overrides?: Parameters<typeof createMockClient>[0] & {
    onConnect?: () => void
    onNavigateToSecrets?: () => void
    openFileDialog?: () => Promise<{ path: string }>
    /** Vault controller wired like main.tsx wires it, with the dialog shown
     *  beside the surface. Absent → ConnectionsView runs without a vault. */
    vaultController?: VaultController
    vaultClient?: VaultClient
    /** The far helper axis's "Host settings" request, as main.tsx forwards it
     *  (nocx-oalo1.6.3c-1). */
    editProfileRequest?: { id: string; seq: number } | null
  },
) {
  const { client, connectionTest, trustHostKey, hostMode, setHostMode } =
    createMockClient(overrides)
  const vaultController = overrides?.vaultController
  const vaultClient =
    overrides?.vaultClient ??
    ({
      inventory: () => ({ entries: overrides?.secretRows ?? [] }),
    } as unknown as VaultClient)
  const dialogClient = overrides?.openFileDialog
    ? ({ openFileDialog: overrides.openFileDialog } as unknown as DialogClient)
    : undefined
  const container = document.body.appendChild(document.createElement('div'))
  // The picker panel behind every password field's lock. Structurally what
  // main.tsx's createVaultSecretSource returns; the surface substitutes its
  // own `list` and `requestCreate` over it (connections.tsx), which is exactly
  // what these tests exercise.
  const openSecretCreate = vi.fn()
  const secretSource = {
    status: () =>
      Promise.resolve({ state: vaultController?.status()?.state ?? ('unsealed' as const) }),
    list: () =>
      Promise.resolve((overrides?.secretRows ?? []).map((r) => ({ id: r.id, name: r.name }))),
    requestUnseal: () => Promise.resolve(),
    requestSetup: () => Promise.resolve(true),
    requestCreate: (name: string, value?: string) => {
      openSecretCreate(name, value)
      return Promise.resolve(undefined)
    },
  }
  render(
    () => (
      <>
        <ConnectionsView
          client={client}
          dialogClient={dialogClient}
          vaultController={vaultController}
          vaultClient={vaultClient}
          secretSource={secretSource}
          onConnect={overrides?.onConnect}
          onNavigateToSecrets={overrides?.onNavigateToSecrets}
          editProfileRequest={overrides?.editProfileRequest}
        />
        <Show when={vaultController && vaultClient}>
          <UnlockDialog
            open={vaultController!.showUnlock()}
            onClose={() => vaultController!.closeUnlock()}
            onUnsealed={() => vaultController!.onUnsealDone()}
            vaultClient={vaultClient}
            vaultStatus={vaultController!.status()}
            reason={vaultController!.unlockReason()}
          />
        </Show>
      </>
    ),
    { container },
  )
  return {
    container,
    client,
    connectionTest,
    trustHostKey,
    hostMode,
    setHostMode,
    openSecretCreate,
  }
}

afterEach(() => {
  setActiveLocale('en')
  clearToasts()
  vi.clearAllMocks()
  cleanup()
})

// ── Helper: wait for profiles to render ──────────────────────────────

async function waitForProfiles(container: HTMLElement, count: number) {
  await vi.waitFor(() => {
    expect(container.querySelectorAll('.ui-record-row__title').length).toBe(count)
  })
}

// ── Filter narrows the list ───────────────────────────────────────────

describe('filter', () => {
  it('updates nested groups, rows and counts as the user types and clears the filter', async () => {
    const { container } = mount({
      groups: [...MOCK_GROUPS, { id: 'group:db', name: 'Databases', parentGroupId: 'group:prod' }],
      profiles: [
        { ...MOCK_PROFILES[0], group: 'group:prod' },
        { ...MOCK_PROFILES[1], group: 'group:db' },
        MOCK_PROFILES[2],
      ],
    })
    await waitForProfiles(container, 3)
    const input = container.querySelector<HTMLInputElement>(
      'input[aria-label="Filter connections"]',
    )!
    const filter = (value: string) => fireEvent.input(input, { target: { value } })
    const names = () =>
      Array.from(container.querySelectorAll('.ui-record-row__title'), (el) => el.textContent)
    const headings = () =>
      Array.from(container.querySelectorAll('.cm-group-header'), groupHeadingText)

    input.focus()
    filter('WEB')
    await vi.waitFor(() => expect(names()).toEqual(['prod-web', 'staging-web']))
    expect(headings()).toEqual(['Production', 'Ungrouped'])
    expect(container.querySelector('.cm-group-count')?.textContent).toBe('(1)')
    filter(' admin ')
    await vi.waitFor(() => expect(names()).toEqual(['prod-db']))
    expect(headings()).toEqual(['Production', 'Databases'])
    filter('missing')
    await vi.waitFor(() => expect(names()).toEqual([]))
    expect(headings()).toEqual([])
    expect(container.textContent).toContain('Nothing matches this filter')
    filter('')
    await vi.waitFor(() => expect(names()).toEqual(['prod-web', 'prod-db', 'staging-web']))
    expect(container.querySelector('.cm-group-count')?.textContent).toBe('(2)')
    expect(document.activeElement).toBe(input)
  })

  it('shows all profiles when search is empty', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES })
    await waitForProfiles(container, 3)
  })

  it('narrows the list when search query matches a subset', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES })
    await waitForProfiles(container, 3)

    const input = container.querySelector<HTMLInputElement>(
      'input[aria-label="Filter connections"]',
    )
    expect(input).toBeTruthy()
    input!.value = 'staging'
    input!.dispatchEvent(new Event('input', { bubbles: true }))

    await vi.waitFor(() => {
      const names = container.querySelectorAll('.ui-record-row__title')
      expect(names.length).toBe(1)
      expect(names[0].textContent).toBe('staging-web')
    })
  })

  it('matches against host and user in addition to name', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES })
    await waitForProfiles(container, 3)

    const input = container.querySelector<HTMLInputElement>(
      'input[aria-label="Filter connections"]',
    )
    expect(input).toBeTruthy()
    input!.value = 'db.example'
    input!.dispatchEvent(new Event('input', { bubbles: true }))

    await vi.waitFor(() => {
      const names = container.querySelectorAll('.ui-record-row__title')
      expect(names.length).toBe(1)
      expect(names[0].textContent).toBe('prod-db')
    })
  })

  it('filtering by partial name shows multiple matching profiles', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES })
    await waitForProfiles(container, 3)

    const input = container.querySelector<HTMLInputElement>(
      'input[aria-label="Filter connections"]',
    )
    expect(input).toBeTruthy()
    input!.value = 'prod'
    input!.dispatchEvent(new Event('input', { bubbles: true }))

    await vi.waitFor(() => {
      const names = container.querySelectorAll('.ui-record-row__title')
      expect(names.length).toBe(2)
      expect(names[0].textContent).toBe('prod-web')
      expect(names[1].textContent).toBe('prod-db')
    })
  })
})

// ── Live session state ───────────────────────────────────────────────

describe('session state', () => {
  it('marks one profile live and others disconnected from sessionStatus', async () => {
    const { container } = mount({
      profiles: MOCK_PROFILES.slice(0, 2),
      sessionStatuses: MOCK_SESSION_STATUSES,
    })

    await waitForProfiles(container, 2)

    const items = container.querySelectorAll('.ui-collection-row')
    // The session state is the kit's StatusDot + text (nocx-pp3y.3): the
    // dot carries the tone, the text beside it the sentence.
    const liveState = items[0].querySelector('.ui-record-row__status')
    expect(liveState).toBeTruthy()
    expect(liveState!.textContent).toContain('Connected')
    expect(items[0].querySelector('.ui-status-dot')?.getAttribute('data-tone')).toBe('ok')

    const offlineState = items[1].querySelector('.ui-record-row__status')
    expect(offlineState).toBeTruthy()
    expect(offlineState!.textContent).toContain('Disconnected')
    expect(items[1].querySelector('.ui-status-dot')?.getAttribute('data-tone')).toBe('neutral')
  })

  it('shows last-used date when present', async () => {
    const { container } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      sessionStatuses: MOCK_SESSION_STATUSES,
    })

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__status')?.textContent).toContain('last used')
    })
  })
})

// ── Test action (distinct from Connect) ─────────────────────────────

describe('Test action', () => {
  it('calls connectionTest and reports the typed outcome in a toast', async () => {
    const onConnect = vi.fn()
    const { container, connectionTest } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      onConnect,
      connectionTestResult: { outcome: 'rejected', detail: 'Password authentication failed' },
    })

    await waitForProfiles(container, 1)

    const testBtn = container.querySelector('[aria-label^="Test connection"]')
    expect(testBtn, 'Test button not found').toBeTruthy()
    ;(testBtn! as HTMLElement).click()

    await vi.waitFor(() => {
      expect(toasts()).toHaveLength(1)
      expect(toasts()[0].message).toContain('Password authentication failed')
      expect(toasts()[0].level).toBe('warning')
    })

    expect(onConnect).not.toHaveBeenCalled()

    expect(connectionTest).toHaveBeenCalledWith('ssh:p1')
  })

  it('displays accepted outcome as success', async () => {
    const { container } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      connectionTestResult: { outcome: 'accepted', detail: 'Connection successful' },
    })

    await waitForProfiles(container, 1)

    const testBtn = container.querySelector('[aria-label^="Test connection"]')
    expect(testBtn, 'Test button not found').toBeTruthy()
    ;(testBtn! as HTMLElement).click()

    await vi.waitFor(() => {
      expect(toasts()).toHaveLength(1)
      expect(toasts()[0].message).toContain('Connection successful')
      expect(toasts()[0].level).toBe('success')
    })
  })
})

// ── Host key accept (nocx-ved0) ────────────────────────────────────────
// From the state a user is actually in — a host that is not in known_hosts —
// the accept control exists, activating it reaches the client method, and the
// next probe succeeds. The changed-key case is a different question: it must
// name both fingerprints, never be the default action, and declining writes
// nothing at all.

const UNKNOWN_KEY_RESULT: ConnectionTestResult = {
  outcome: 'host-key-unknown',
  detail: 'unknown host key for host.example.com:22: ssh-ed25519 SHA256:abc',
  hostKey: {
    host: 'host.example.com:22',
    knownHostsHost: 'nocx-v1-route:22',
    changed: false,
    algorithm: 'ssh-ed25519',
    fingerprint: 'SHA256:abc',
    key: 'a2V5',
  },
}

const CHANGED_KEY_RESULT: ConnectionTestResult = {
  outcome: 'host-key-changed',
  detail: 'host key mismatch for host.example.com:22: got SHA256:new, expected SHA256:stored',
  hostKey: {
    host: 'host.example.com:22',
    knownHostsHost: 'nocx-v1-route:22',
    changed: true,
    algorithm: 'ssh-ed25519',
    fingerprint: 'SHA256:new',
    storedFingerprint: 'SHA256:stored',
    key: 'bmV3',
  },
}

function clickTest(container: HTMLElement) {
  const testBtn = container.querySelector('[aria-label^="Test connection"]')
  expect(testBtn, 'Test button not found').toBeTruthy()
  ;(testBtn! as HTMLElement).click()
}

describe('host key accept', () => {
  it('unknown host key: accept control reaches trustHostKey and the next probe succeeds', async () => {
    const { container, connectionTest, trustHostKey } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      connectionTestResult: UNKNOWN_KEY_RESULT,
    })
    connectionTest
      .mockResolvedValueOnce(UNKNOWN_KEY_RESULT)
      .mockResolvedValueOnce({ outcome: 'accepted', detail: 'Connection successful' })

    await waitForProfiles(container, 1)
    clickTest(container)

    // The accept dialog shows the offered fingerprint — the user must be able
    // to read it before deciding.
    await vi.waitFor(() => {
      expect(container.textContent).toContain('SHA256:abc')
    })
    // The routine accept is the primary action, and its words never say
    // "changed" — this is first contact, not a warning.
    expect(container.textContent).toContain('Unknown host key')
    expect(container.textContent).not.toContain('changed')

    clickButtonByText(container, 'Trust host key')

    await vi.waitFor(() => {
      expect(trustHostKey).toHaveBeenCalledWith('nocx-v1-route:22', 'a2V5')
    })
    // The next probe runs and succeeds.
    await vi.waitFor(() => {
      expect(connectionTest).toHaveBeenCalledTimes(2)
    })
    await vi.waitFor(() => {
      expect(
        toasts().some((t) => t.level === 'success' && t.message.includes('Connection successful')),
      ).toBe(true)
    })
  })

  it('unknown host key: declining writes nothing at all', async () => {
    const { container, connectionTest, trustHostKey } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      connectionTestResult: UNKNOWN_KEY_RESULT,
    })
    await waitForProfiles(container, 1)
    clickTest(container)

    await vi.waitFor(() => {
      expect(container.textContent).toContain('SHA256:abc')
    })
    clickButtonByText(container, 'Cancel')

    expect(trustHostKey).not.toHaveBeenCalled()
    expect(connectionTest).toHaveBeenCalledTimes(1)
  })
  it('changed key: names both fingerprints, is never the default action, and declining writes nothing', async () => {
    const { container, connectionTest, trustHostKey } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      connectionTestResult: CHANGED_KEY_RESULT,
    })
    await waitForProfiles(container, 1)
    clickTest(container)

    // Both fingerprints are on screen — the user cannot judge a changed key
    // without the stored one to compare it against.
    await vi.waitFor(() => {
      expect(container.textContent).toContain('SHA256:new')
      expect(container.textContent).toContain('SHA256:stored')
    })
    expect(container.textContent).toContain('Host key changed')

    // The trust action is danger, not primary — it has to be aimed at.
    const buttons = Array.from(container.querySelectorAll<HTMLElement>('.ui-button'))
    const dangerAction = buttons.find((b) => b.textContent?.trim() === 'Trust the new key')
    const cancelButton = buttons.find((b) => b.textContent?.trim() === 'Cancel')
    expect(dangerAction, 'danger action not found').toBeTruthy()
    expect(cancelButton, 'cancel not found').toBeTruthy()
    expect(dangerAction!.dataset.variant).toBe('danger')
    expect(cancelButton!.dataset.variant).toBe('default')

    // Decline first: nothing is written, no second probe.
    cancelButton!.click()
    expect(trustHostKey).not.toHaveBeenCalled()
    expect(connectionTest).toHaveBeenCalledTimes(1)

    // Run the test again and take the deliberate danger action.
    clickTest(container)
    await vi.waitFor(() => {
      expect(container.textContent).toContain('SHA256:stored')
    })
    clickButtonByText(container, 'Trust the new key')
    await vi.waitFor(() => {
      expect(trustHostKey).toHaveBeenCalledWith('nocx-v1-route:22', 'bmV3')
    })
  })
})

// ── The bound secret is visible before Connect is pressed (b5bu) ────────

describe('bound password secret', () => {
  it('shows the bound secret under the Password method in the editor', async () => {
    const PROFILE_WITH_PASSWORD_SECRET: SSHProfile = {
      ...MOCK_PROFILES[0],
      options: {
        ...MOCK_PROFILES[0].options,
        auth: 'password',
        passwordSecret: 'secrow:prod-pass',
      },
    }
    const { container } = mount({
      profiles: [PROFILE_WITH_PASSWORD_SECRET],
      secretRows: MOCK_SECRET_ROWS,
    })

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')

    // A profile that already names a row opens with the field HOLDING that
    // row's reference, drawn as a chip carrying its name — the bound secret is
    // visible before Connect is pressed, not remembered by the user (b5bu).
    //
    // This used to also assert the "Password: <row>" line and a "Change
    // Password" button. Both belonged to a SECOND copy of the password action
    // that AuthMethodEditor drew alongside this one, so the editor showed the
    // control twice (nocx-azxe.6). Then the row was named by the segmented
    // control's combobox, which is gone too (nocx-3o0ed.4). One field names
    // it now, and the handle is its VALUE while the name is what a person
    // reads. The row named here is 'secrow:prod-pass' and no other in
    // MOCK_SECRET_ROWS, so the name identifies the binding exactly as the old
    // value did. That the handle reaches the WRITE is proved by 'binding a
    // row through the field's lock reaches the save' in this same file; this
    // test is about what the reopened editor SHOWS.
    const field = passwordField(container)
    await vi.waitFor(() => {
      expect(chipText(field)).toBe('Password for prod-web')
    })
    expect(field.value).toBe('{{secret:secrow:prod-pass}}')
    expect(container.textContent).not.toContain('secrow:prod-pass')
  })
})

// ── Quick connect ────────────────────────────────────────────────────

describe('quick connect', () => {
  const inherited = { user: 'deploy', auth: 'password', passwordSecret: 'secrow:prod-pass' }
  const groups = [
    {
      id: 'parent',
      name: 'Parent',
    },
    { ...MOCK_GROUPS[0], parentGroupId: 'parent' },
  ]

  function fullDraftPreview(auth: string) {
    return {
      host: '',
      port: 2222,
      passwordSecret: '',
      keySecret: '',
      keyPassphraseSecret: '',
      keyPath: '/keys/deploy',
      user: 'deploy',
      auth,
      keepaliveInterval: 0,
      readyTimeout: 0,
      jumpHost: '',
      agentForward: false,
      portDiscovery: 'auto',
      canBeJumpServer: false,
      behaviorOnSessionEnd: 'auto',
    }
  }

  function deferredDraftPreview() {
    let resolve!: (fields: Record<string, unknown>) => void
    const promise = new Promise<Record<string, unknown>>((done) => {
      resolve = done
    })
    return { promise, resolve }
  }

  it('keeps the inherited public key editor focused during a pending draft preview', async () => {
    const { container, client } = mount({
      groups,
      profiles: [
        { ...MOCK_PROFILES[1], options: { ...MOCK_PROFILES[1].options, user: undefined } },
      ],
    })
    const preview = vi
      .spyOn(client, 'previewDraft')
      .mockResolvedValue(fullDraftPreview('publicKey'))
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-db')
    selectProfileSection(container, 'Authentication')
    const path = () => container.querySelector<HTMLInputElement>('#profile-key-path')
    await vi.waitFor(() => expect(path()?.value).toBe('/keys/deploy'))
    const input = path()!
    const pending = deferredDraftPreview()
    preview.mockReturnValue(pending.promise)
    input.focus()
    fireEvent.input(input, { target: { value: '/keys/new' } })
    expect(path()).toBe(input)
    expect(document.activeElement).toBe(input)
    fireEvent.input(input, { target: { value: '' } })
    expect(path()).toBe(input)
    expect(document.activeElement).toBe(input)
    expect(input.value).toBe('')
    fireEvent.input(input, { target: { value: '/keys/new' } })
    expect(path()).toBe(input)
    expect(document.activeElement).toBe(input)
    expect(input.value).toBe('/keys/new')
    const update = vi
      .spyOn(client, 'updateProfile')
      .mockImplementation((profile) => Promise.resolve(profile))
    clickButtonByText(container, 'Save Connection')
    await Promise.resolve()
    expect(update).not.toHaveBeenCalled()
    pending.resolve({ ...fullDraftPreview('publicKey'), keyPath: '/keys/new' })
    await vi.waitFor(() => expect(update.mock.calls[0]?.[0].options.keyPath).toBe('/keys/new'))
  })

  it('clears an inherited login while a draft preview is pending', async () => {
    const { container, client } = mount({
      groups,
      profiles: [
        { ...MOCK_PROFILES[1], options: { ...MOCK_PROFILES[1].options, user: undefined } },
      ],
    })
    const preview = vi.spyOn(client, 'previewDraft').mockResolvedValue(fullDraftPreview('password'))
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-db')
    selectProfileSection(container, 'Authentication')
    const user = container.querySelector<HTMLInputElement>('#profile-auth-user')!
    await vi.waitFor(() => expect(user.value).toBe('deploy'))
    const pending = deferredDraftPreview()
    preview.mockReturnValue(pending.promise)
    fireEvent.input(user, { target: { value: 'root' } })
    fireEvent.input(user, { target: { value: '' } })
    expect(user.value).toBe('')
    pending.resolve(fullDraftPreview('password'))
    await pending.promise
    expect(user.value).toBe('')
    fireEvent.input(user, { target: { value: 'root' } })
    await pending.promise
    expect(user.value).toBe('root')
  })

  it('keeps cleared port and port discovery inherited in a copy', async () => {
    const { container, client } = mount({
      groups,
      profiles: [
        {
          ...MOCK_PROFILES[1],
          options: { ...MOCK_PROFILES[1].options, port: 22, portDiscovery: 'off' },
        },
      ],
    })
    const pending = deferredDraftPreview()
    vi.spyOn(client, 'previewDraft').mockReturnValue(pending.promise)
    const create = vi
      .spyOn(client, 'createProfile')
      .mockImplementation((p) => Promise.resolve({ ...p, id: 'ssh:copy' }))
    await waitForProfiles(container, 1)
    fireEvent.click(within(container).getByRole('button', { name: 'Duplicate prod-db' }))
    const port = () => container.querySelector<HTMLInputElement>('#profile-port')!
    await vi.waitFor(() => expect(port().value).toBe('22'))
    fireEvent.input(port(), { target: { value: '' } })
    expect(port().value).toBe('')
    selectProfileSection(container, 'Advanced')
    const discovery = Array.from(container.querySelectorAll('select')).find((el) =>
      Array.from(el.options).some((option) => option.value === 'off'),
    )!
    expect(discovery.value).toBe('off')
    fireEvent.change(discovery, { target: { value: '' } })
    expect(discovery.value).toBe('')
    pending.resolve(fullDraftPreview('password'))
    await pending.promise
    expect(discovery.value).toBe('')
    selectProfileSection(container, 'General')
    expect(port().value).toBe('')
    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() => expect(create).toHaveBeenCalled())
    expect(create.mock.calls[0][0].options.port).toBeUndefined()
    expect(create.mock.calls[0][0].options.portDiscovery).toBeUndefined()
  })

  it('previews inherited credentials without pinning them on create', async () => {
    const { container, client } = mount({
      profiles: [],
      groups,
      secretRows: [{ ...MOCK_SECRET_ROWS[1], id: 'secrow:prod-pass' }],
    })
    vi.spyOn(client, 'previewDraft').mockImplementation((group) =>
      Promise.resolve(group === 'group:prod' ? inherited : { user: 'global-user' }),
    )
    const create = vi.spyOn(client, 'createProfile')
    await vi.waitFor(() => expect(container.textContent).toContain('Production'))
    clickButtonByText(container, '+ New connection')
    fireEvent.input(container.querySelector('#quick-connect-input')!, {
      target: { value: 'db.example' },
    })
    clickButtonByText(container, 'Next')
    await vi.waitFor(() =>
      expect(container.querySelector<HTMLInputElement>('#profile-auth-user')?.value).toBe(
        'global-user',
      ),
    )
    fireEvent.change(within(container).getByRole('combobox', { name: 'Group' }), {
      target: { value: 'group:prod' },
    })
    selectProfileSection(container, 'Authentication')
    await vi.waitFor(() =>
      expect((container.querySelector('#profile-auth-user') as HTMLInputElement).value).toBe(
        'deploy',
      ),
    )
    await vi.waitFor(() => expect(chipText(passwordField(container))).toBe('Password for prod-web'))
    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() => expect(create).toHaveBeenCalled())
    const options = create.mock.calls[0][0].options
    expect(options.user).toBeUndefined()
    expect(options.auth).toBeUndefined()
    expect(options.passwordSecret).toBeUndefined()
  })

  it('blocks a public key login without a key even when the method comes from the group', async () => {
    const { container, client } = mount({
      profiles: [],
      groups: MOCK_GROUPS,
    })
    vi.spyOn(client, 'previewDraft').mockResolvedValue({ auth: 'publicKey' })
    const create = vi.spyOn(client, 'createProfile')
    await vi.waitFor(() => expect(container.textContent).toContain('Production'))
    clickButtonByText(container, '+ New connection')
    fireEvent.input(container.querySelector('#quick-connect-input')!, {
      target: { value: 'db.example' },
    })
    clickButtonByText(container, 'Next')
    fireEvent.change(within(container).getByRole('combobox', { name: 'Group' }), {
      target: { value: 'group:prod' },
    })
    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() => expect(container.textContent).toContain('Choose a private key'))
    expect(create).not.toHaveBeenCalled()
  })

  it('refuses a failed preview, then accepts an inherited key path without storing it', async () => {
    const { container, client } = mount({ profiles: [], groups: MOCK_GROUPS })
    vi.spyOn(client, 'previewDraft').mockImplementation((group) => {
      if (!group) return Promise.reject(new Error('offline'))
      return Promise.resolve({ auth: 'publicKey', keyPath: '/keys/deploy' })
    })
    const create = vi
      .spyOn(client, 'createProfile')
      .mockImplementation((p) => Promise.resolve({ ...p, id: 'ssh:new' }))
    await vi.waitFor(() => expect(container.textContent).toContain('Production'))
    clickButtonByText(container, '+ New connection')
    fireEvent.input(container.querySelector('#quick-connect-input')!, {
      target: { value: 'db.example' },
    })
    clickButtonByText(container, 'Next')
    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() =>
      expect(toasts().some((t) => t.message.includes('Could not load SSH defaults'))).toBe(true),
    )
    expect(create).not.toHaveBeenCalled()
    fireEvent.change(within(container).getByRole('combobox', { name: 'Group' }), {
      target: { value: 'group:prod' },
    })
    selectProfileSection(container, 'Authentication')
    await vi.waitFor(() =>
      expect(container.querySelector<HTMLInputElement>('#profile-key-path')?.value).toBe(
        '/keys/deploy',
      ),
    )
    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() => expect(create).toHaveBeenCalledTimes(1))
    expect(create.mock.calls[0][0].options.keyPath).toBeUndefined()
  })

  it('returns a saved connection with empty overrides to group credentials', async () => {
    const { container, client } = mount({
      groups,
      profiles: [
        {
          ...MOCK_PROFILES[1],
          options: {
            ...MOCK_PROFILES[1].options,
            user: '',
            auth: '',
            passwordSecret: 'secrow:local',
          },
        },
      ],
    })
    const preview = vi.spyOn(client, 'previewDraft').mockImplementation((_group, options) =>
      Promise.resolve({
        ...inherited,
        ...(options.passwordSecret && { passwordSecret: options.passwordSecret }),
      }),
    )
    const patch = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-db')
    selectProfileSection(container, 'Authentication')
    expect(preview).toHaveBeenCalledWith(
      MOCK_PROFILES[1].group,
      expect.objectContaining({ user: '', auth: '', passwordSecret: 'secrow:local' }),
    )
    clickButtonByText(container, 'Use group credentials')
    await vi.waitFor(() =>
      expect((container.querySelector('#profile-auth-user') as HTMLInputElement).value).toBe(
        'deploy',
      ),
    )
    expect(preview).toHaveBeenLastCalledWith(
      MOCK_PROFILES[1].group,
      expect.objectContaining({ user: undefined, auth: undefined, passwordSecret: undefined }),
    )
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() =>
      expect(patch).toHaveBeenCalledWith({
        id: 'ssh:p2',
        set: {},
        unset: ['options.user', 'options.auth', 'options.passwordSecret'],
      }),
    )
  })

  it('switches the credential preview to the destination key without copying it on move', async () => {
    const { container, client } = mount({
      groups: [...groups, { id: 'keys', name: 'Keys' }],
      profiles: [MOCK_PROFILES[1]],
      secretRows: [{ ...MOCK_SECRET_ROWS[0], id: 'secrow:kmat' }],
    })
    vi.spyOn(client, 'previewDraft').mockImplementation((group) =>
      Promise.resolve(
        group === 'keys' ? { auth: 'publicKey', keySecret: 'secrow:kmat' } : inherited,
      ),
    )
    vi.spyOn(client, 'moveImpact').mockResolvedValue(IMPACT_COSMETIC)
    const update = vi.spyOn(client, 'updateProfile').mockImplementation((p) => Promise.resolve(p))
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-db')
    fireEvent.change(within(container).getByRole('combobox', { name: 'Group' }), {
      target: { value: 'keys' },
    })
    selectProfileSection(container, 'Authentication')
    await vi.waitFor(() =>
      expect(
        within(container).getByRole<HTMLSelectElement>('combobox', { name: 'Private Key Secret' })
          .value,
      ).toBe('secrow:kmat'),
    )
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() =>
      expect(update).toHaveBeenCalledWith({ ...MOCK_PROFILES[1], group: 'keys' }),
    )
  })

  it('opens a quick-connect dialog before the full form', async () => {
    const { container } = mount({ profiles: [] })
    await waitForProfiles(container, 0)

    const newBtn = container.querySelector('.ui-button')
    expect(newBtn).toBeTruthy()
    ;(newBtn! as HTMLElement).click()

    await vi.waitFor(() => {
      expect(container.querySelector('#quick-connect-input')).toBeTruthy()
    })

    // The full form should not open until Next is clicked
    expect(container.querySelector('#profile-host')).toBeFalsy()
  })

  it('typing a connection string and clicking Next opens the form with parsed values', async () => {
    const { container } = mount({ profiles: [] })

    await waitForProfiles(container, 0)

    const newBtn = container.querySelector('.ui-button')
    expect(newBtn).toBeTruthy()
    ;(newBtn! as HTMLElement).click()

    await vi.waitFor(() => {
      expect(container.querySelector('#quick-connect-input')).toBeTruthy()
    })

    const input = container.querySelector('#quick-connect-input') as HTMLInputElement
    expect(input, 'Quick connect input not found').toBeTruthy()
    fireEvent.input(input, { target: { value: 'deploy@web.example.com:2222' } })

    const nextBtn = Array.from(container.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Next',
    )
    expect(nextBtn, 'Next button not found').toBeTruthy()
    ;(nextBtn! as HTMLElement).click()

    // Form dialog should open with parsed values
    await vi.waitFor(() => {
      const hostInput = container.querySelector('#profile-host') as HTMLInputElement
      expect(hostInput, 'Form dialog did not open').toBeTruthy()
      expect(hostInput.value).toBe('web.example.com')
    })

    const portInput = container.querySelector('#profile-port') as HTMLInputElement
    expect(portInput.value).toBe('2222')

    const userInput = container.querySelector('#profile-auth-user') as HTMLInputElement
    expect(userInput.value).toBe('deploy')
  })

  it('empty input and Next shows a warning but does not close the dialog', async () => {
    const { container } = mount({ profiles: [] })

    await waitForProfiles(container, 0)

    const newBtn = container.querySelector('.ui-button')
    expect(newBtn).toBeTruthy()
    ;(newBtn! as HTMLElement).click()

    // Quick-connect dialog opens
    await vi.waitFor(() => {
      expect(container.querySelector('#quick-connect-input')).toBeTruthy()
    })

    // Click Next without typing anything
    const nextBtn = Array.from(container.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Next',
    )
    expect(nextBtn).toBeTruthy()
    ;(nextBtn! as HTMLElement).click()

    // Dialog should still be open (no profile-name in DOM)
    expect(container.querySelector('#profile-name')).toBeFalsy()
    expect(container.querySelector('#quick-connect-input')).toBeTruthy()
  })
})

// ── Inline secret minting from the connection form (ADR-0017) ─────────────

describe('inline password minting', () => {
  it('shows an inherited password in Auto and saves a typed replacement without changing the method', async () => {
    const { container, client } = mount({
      profiles: [{ ...MOCK_PROFILES[0], group: 'group:prod' }],
      groups: MOCK_GROUPS,
      secretRows: [{ ...MOCK_SECRET_ROWS[1], id: 'secrow:prod-pass' }],
    })
    vi.spyOn(client, 'previewDraft').mockResolvedValue({ passwordSecret: 'secrow:prod-pass' })
    const mint = vi.spyOn(client, 'savePassword').mockResolvedValue({ row: 'secrow:new' })
    const patch = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    await vi.waitFor(() => expect(chipText(passwordField(container))).toBe('Password for prod-web'))
    fireEvent.input(passwordField(container), { target: { value: 'replacement' } })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(patch).toHaveBeenCalled())
    expect(mint).toHaveBeenCalledTimes(1)
    expect(mint).toHaveBeenCalledWith('replacement', 'Password for deploy@web.example.com')
    for (const [params] of patch.mock.calls) {
      expect(params.set).toEqual({ 'options.passwordSecret': 'secrow:new' })
    }
  })

  it('continues from each confirmed grouped copy while the profile list is stale', async () => {
    const bindings = {
      passwordSecret: 'secrow:password',
      keySecret: 'secrow:key',
      keyPassphraseSecret: 'secrow:passphrase',
    }
    const source: SSHProfile = {
      ...MOCK_PROFILES[1],
      name: 'prod-db (2)',
      options: {
        ...MOCK_PROFILES[1].options,
        ...bindings,
        helperConsent: 'granted',
        jumpPassword: 'do not copy',
      },
    }
    const { container, client, hostMode } = mount({ profiles: [source], groups: MOCK_GROUPS })
    const create = vi.spyOn(client, 'createProfile').mockImplementation((draft) =>
      Promise.resolve({
        ...draft,
        id: `ssh:${draft.name}`,
        options: { ...draft.options, host: 'db-confirmed.example.com' },
      }),
    )
    await waitForProfiles(container, 1)
    const view = within(container)
    fireEvent.click(view.getByRole('button', { name: 'Duplicate prod-db (2)' }))
    const name = () => container.querySelector<HTMLInputElement>('#profile-name')?.value
    await vi.waitFor(() => expect(name()).toBe('prod-db (3)'))
    expect(create).not.toHaveBeenCalled()

    fireEvent.input(container.querySelector('#profile-host')!, {
      target: { value: 'db2.example.com' },
    })
    const more = () => view.getByRole<HTMLInputElement>('checkbox', { name: 'Add more' })
    fireEvent.click(more())
    for (const next of ['prod-db (4)', 'prod-db (5)', 'prod-db (6)']) {
      clickButtonByText(container, 'Create Connection')
      await vi.waitFor(() => expect(name()).toBe(next))
      expect(more().checked).toBe(true)
      expect(container.querySelector<HTMLInputElement>('#profile-host')?.value).toBe(
        'db-confirmed.example.com',
      )
    }
    expect(create.mock.calls.map(([draft]) => draft.name)).toEqual([
      'prod-db (3)',
      'prod-db (4)',
      'prod-db (5)',
    ])
    expect(create.mock.calls[0][0]).toMatchObject({
      id: '',
      group: source.group,
      options: { host: 'db2.example.com', port: 5432, user: 'admin' },
    })
    for (const [draft] of create.mock.calls) {
      expect(draft.options).toMatchObject(bindings)
      expect(draft.options).not.toHaveProperty('helperConsent')
      expect(draft.options).not.toHaveProperty('jumpPassword')
    }
    clickButtonByText(container, 'Cancel')
    await vi.waitFor(() => expect(name()).toBeUndefined())
    expect(hostMode).not.toHaveBeenCalled()
    expect(source.options).toMatchObject({
      ...bindings,
      host: 'db.example.com',
      helperConsent: 'granted',
      jumpPassword: 'do not copy',
    })
  })

  it('localizes the Duplicate and Add more controls and their accessible names', async () => {
    const { container } = mount({ profiles: [MOCK_PROFILES[0]] })
    const view = within(container)
    const duplicate = await view.findByRole('button', { name: 'Duplicate prod-web' })
    expect(duplicate.title).toBe('Duplicate')
    setActiveLocale('ru')
    const translated = await view.findByRole('button', { name: 'Дублировать prod-web' })
    expect(translated.title).toBe('Дублировать')
    fireEvent.click(translated)
    expect(view.getByRole('checkbox', { name: 'Добавить ещё' })).toBeTruthy()
    setActiveLocale('en')
    expect(view.getByRole('checkbox', { name: 'Add more' })).toBeTruthy()
  })

  it('keeps a failed duplicate editable and forgets Add more on cancel', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const create = vi.spyOn(client, 'createProfile').mockRejectedValue(new Error('disk full'))
    await waitForProfiles(container, 1)
    const view = within(container)
    const duplicate = () =>
      fireEvent.click(view.getByRole('button', { name: 'Duplicate prod-web' }))
    const more = () => view.getByRole<HTMLInputElement>('checkbox', { name: 'Add more' })
    duplicate()
    fireEvent.input(container.querySelector('#profile-name')!, { target: { value: 'another' } })
    fireEvent.click(more())
    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() => expect(toasts().some((t) => t.message.includes('disk full'))).toBe(true))
    expect(container.querySelector<HTMLInputElement>('#profile-name')?.value).toBe('another')
    clickButtonByText(container, 'Cancel')
    duplicate()
    expect(more().checked).toBe(false)
    expect(create).toHaveBeenCalledTimes(1)
  })

  it('a second Create pressed while the first is saving creates one connection', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    let releaseCreate!: () => void
    const create = vi.spyOn(client, 'createProfile').mockImplementation(
      (profile) =>
        new Promise((resolve) => {
          releaseCreate = () => resolve({ ...profile, id: 'ssh:new' })
        }),
    )
    const mint = vi.spyOn(client, 'savePassword').mockResolvedValue({ row: 'secrow:new' })
    await waitForProfiles(container, 1)

    clickButtonByText(container, '+ New connection')
    await vi.waitFor(() => expect(container.querySelector('#quick-connect-input')).toBeTruthy())
    fireEvent.input(container.querySelector('#quick-connect-input')!, {
      target: { value: 'deploy@new.example.com' },
    })
    clickButtonByText(container, 'Next')
    await vi.waitFor(() => expect(container.querySelector('#profile-name')).toBeTruthy())
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    fireEvent.input(passwordField(container), { target: { value: 'one-password' } })

    const editor = findDialogByTitleContaining(container, 'New Connection')!
    clickButtonByText(container, 'Create Connection', editor)
    // The second press arrives while the first create is still in flight: the
    // server mints an ID per call, so two calls are two connections.
    await vi.waitFor(() => expect(create).toHaveBeenCalled())
    clickButtonByText(container, 'Create Connection', editor)
    releaseCreate()

    await vi.waitFor(() =>
      expect(toasts().some((t) => t.level === 'success' && t.message.includes('Saved'))).toBe(true),
    )
    expect(create).toHaveBeenCalledTimes(1)
    expect(mint).toHaveBeenCalledTimes(1)
  })

  it('keeps a replacement in the editor if saving its password fails', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const mint = vi.spyOn(client, 'savePassword').mockRejectedValue(new Error('vault unavailable'))
    const patch = vi.spyOn(client, 'patchProfile')
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    fireEvent.input(passwordField(container), { target: { value: 'replacement' } })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(mint).toHaveBeenCalled())
    expect(passwordField(container).value).toBe('replacement')
    expect(patch).not.toHaveBeenCalled()
  })

  // Setting a password mints the secret at the action moment and binds the
  // returned row to the profile. There is no credential object to create or
  // name: the secret owns its name, and the profile saves with
  // options.passwordSecret holding the minted row (ADR-0017 §1).
  it('storing a typed password mints the secret and binds its row to the profile', async () => {
    const { container, client } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      secretRows: [{ ...MOCK_SECRET_ROWS[1], id: 'secrow:pass-1' }],
    })
    const savePasswordSpy = vi.spyOn(client, 'savePassword').mockResolvedValue({
      row: 'secrow:pass-1',
    })
    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')

    await storePassword(container, 'hunter2')

    // The mint carries the generated name — what the secret is, plus whose
    // login it is (ADR-0016).
    await vi.waitFor(() => {
      expect(savePasswordSpy).toHaveBeenCalledWith('hunter2', 'Password for deploy@web.example.com')
    })

    // The minted row is bound on the draft before the profile save is
    // pressed: the Password action now names the bound secret.
    await vi.waitFor(() => {
      expect(chipText(passwordField(container))).toBe('Password for prod-web')
    })

    // Saving the profile now persists the binding.
    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    const saveBtn = Array.from(dialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Connection',
    )
    expect(saveBtn, 'Save Connection button not found').toBeTruthy()
    fireEvent.click(saveBtn!)

    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalled()
    })
    expect(patchSpy.mock.calls[0][0].set).toMatchObject({
      'options.passwordSecret': 'secrow:pass-1',
    })
  })

  // THE GENERATOR DOOR. "Set Password" was a button beside the field that
  // raised a dialog with a password generator in it. The button is gone
  // (nocx-3o0ed.4) and the dialog is not: the panel's "Add a secret…" row is
  // "I want a new one here", and on a connection's password field a new one
  // is a password — so that row raises the same generator, and what it makes
  // is minted and bound by the same call the store row uses.
  it("the panel's create row raises the generator, and what it makes is minted and bound", async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const savePasswordSpy = vi
      .spyOn(client, 'savePassword')
      .mockResolvedValue({ row: 'secrow:pass-gen' })
    vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')

    // An EMPTY field has nothing to store, so the panel is the plain list
    // (secret-picker-field.ts) and the create row is what is left to take.
    pressLock(passwordField(container))
    await takePanelRow('Add a secret\u2026')

    await vi.waitFor(() => expect(container.querySelector('#password-value')).toBeTruthy())
    fireEvent.input(container.querySelector('#password-value')!, {
      target: { value: 'generated-one' },
    })
    clickButtonByText(container, 'OK')

    await vi.waitFor(() => {
      expect(savePasswordSpy).toHaveBeenCalledWith(
        'generated-one',
        'Password for deploy@web.example.com',
      )
    })
    // And the field ends holding the reference, not the password.
    await vi.waitFor(() => {
      expect(passwordField(container).value).toBe('{{secret:secrow:pass-gen}}')
    })
    expect(container.textContent).not.toContain('generated-one')
  })

  // The minted row is NOT in the inventory: the mint happens after the
  // editor's own inventory load, so the vault has the row and this surface
  // does not. The action must trust the binding it just made and name the
  // secret from the mint, not from whatever rows were loaded when the editor
  // opened (W3: "No password set" while options.passwordSecret was bound).
  it('names a freshly minted secret before the inventory knows it', async () => {
    const inventory = vi.fn().mockResolvedValue({ entries: [] })
    const vaultClient = { inventory } as unknown as VaultClient
    const { container, client } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      vaultClient,
    })
    const savePasswordSpy = vi.spyOn(client, 'savePassword').mockResolvedValue({
      row: 'secrow:pass-fresh',
    })

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')

    await storePassword(container, 'hunter2')

    await vi.waitFor(() => {
      expect(savePasswordSpy).toHaveBeenCalled()
    })
    // The name the backend stored under is the generated one (ADR-0016) —
    // shown even though no inventory load has ever returned the row.
    await vi.waitFor(() => {
      expect(chipText(passwordField(container))).toBe('Password for deploy@web.example.com')
    })
    expect(passwordField(container).value).toBe('{{secret:secrow:pass-fresh}}')

    // The inventory is refreshed after the mint, so the pickers and any other
    // surface see the row without waiting for the next editor open.
    await vi.waitFor(() => {
      expect(inventory.mock.calls.length).toBeGreaterThanOrEqual(2)
    })
  })

  // A cancelled vault prompt leaves the user's password unset with nothing on
  // screen to say why — the dialog closed on OK, so silence reads as success.
  // The consequence must be said out loud (AGENTS.md: a soft degrade must be
  // visible in the product).
  it('says out loud that a cancelled vault prompt left the password unsaved', async () => {
    const { vaultClient, vaultController } = sealedVaultClient()
    await vaultController.refresh()
    const { container, client } = mount({ profiles: [], vaultController, vaultClient })
    vi.spyOn(client, 'savePassword').mockRejectedValue(
      new RpcError('vault error', -32000, { reason: 'vault-sealed' }),
    )

    await waitForProfiles(container, 0)
    clickButtonByText(container, '+ New connection')
    await vi.waitFor(() => expect(container.querySelector('#quick-connect-input')).toBeTruthy())
    fireEvent.input(container.querySelector('#quick-connect-input')!, {
      target: { value: 'web.example.com' },
    })
    clickButtonByText(container, 'Next')
    await vi.waitFor(() => expect(container.querySelector('#profile-host')).toBeTruthy())

    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    await storePassword(container, 'hunter2')

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-prompt[data-placement="top-sheet"]')).toBeTruthy()
    })
    const prompt = container.querySelector('.ui-prompt')!
    clickButtonByText(container, 'Cancel', prompt)

    await vi.waitFor(() => {
      expect(
        toasts().some((t) => t.level === 'warning' && t.message.includes('Password was not saved')),
      ).toBe(true)
    })
  })

  // A refused mint (vault sealed and unlocked, or a store error) must also be
  // visible: the editor closed on OK and nothing may claim the draft bound.
  it('shows the failure when the mint is refused outright', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    vi.spyOn(client, 'savePassword').mockRejectedValue(new RpcError('store is full', -32000))

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    await storePassword(container, 'hunter2')

    await vi.waitFor(() => {
      expect(
        toasts().some(
          (t) => t.level === 'danger' && t.message.includes('Could not save the password'),
        ),
      ).toBe(true)
    })
    // The draft is untouched: no binding was made, so the field still holds
    // the literal the person typed and there is no chip over it. "No password
    // set" was the action row's way of saying this; an unbound field says it
    // by being one.
    const field = passwordField(container)
    expect(field.value).toBe('hunter2')
    expect(chipText(field)).toBeUndefined()
    // And a password nobody has stored is still behind dots, as it was in the
    // dialog this field replaced.
    expect(field.type).toBe('password')
  })

  // Partial failure: the mint lands in the vault, the profile save fails.
  // The binding stays on the draft and named on screen — a retry of Save
  // persists it; nothing was silently dropped.
  it('keeps the minted binding visible when the profile save fails', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    vi.spyOn(client, 'savePassword').mockResolvedValue({ row: 'secrow:pass-fresh' })
    vi.spyOn(client, 'patchProfile').mockRejectedValue(new RpcError('backend busy', -32000))

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    await storePassword(container, 'hunter2')

    await vi.waitFor(() => {
      expect(chipText(passwordField(container))).toBe('Password for deploy@web.example.com')
    })

    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    clickButtonByText(container, 'Save Connection', dialog)

    await vi.waitFor(() => {
      expect(
        toasts().some(
          (t) => t.level === 'danger' && t.message.includes('Could not save the connection'),
        ),
      ).toBe(true)
    })
    // The dialog stays open and the binding is still named: the secret is in
    // the vault and the draft still holds it; a retry persists it.
    expect(findDialogByTitleContaining(container, 'prod-web')).toBeTruthy()
    expect(chipText(passwordField(container))).toBe('Password for deploy@web.example.com')
  })

  it('the connection editor no longer offers to create a credential by hand', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })

    await waitForProfiles(container, 1)

    // Open edit dialog
    const editBtn = container.querySelector('.ui-collection-row__actions [aria-label^="Edit "]')
    expect(editBtn).toBeTruthy()
    ;(editBtn! as HTMLElement).click()

    await vi.waitFor(() => {
      expect(container.querySelector('.nocx-dialog__panel')).toBeTruthy()
    })

    // The "+" button beside the credential select is gone — the only way to
    // authenticate with an existing secret is to pick a vault row.
    const plusBtn = container.querySelector('[aria-label="New credential"]')
    expect(plusBtn).toBeNull()
    // And no credential creation form is reachable from the editor.
    expect(container.querySelector('#cred-name')).toBeNull()
  })
})

// ── The minted binding is persisted at the mint (W8, nocx-tmis) ─────────
//
// The report: a profile on disk with auth "password" and no passwordSecret.
// The mint's bind only drafted the binding, so the stored profile never
// carried it, and a Save landing while the mint was still resolving wrote
// auth without the secret. The fix: OK on the password dialog writes the
// binding to the stored profile, and a Save pressed while the mint is still
// resolving waits for the mint's write.

describe('password binding persists at the mint', () => {
  it('the mint itself writes the binding to the stored profile — no Save click', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    vi.spyOn(client, 'savePassword').mockResolvedValue({ row: 'secrow:pass-w8' })
    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    await storePassword(container, 'hunter2')

    // The binding is on the wire without any Save press: the mint is the
    // write. Inspecting the draft is what let this through the first time —
    // the assertion is the patch that is sent.
    await vi.waitFor(() => expect(patchSpy).toHaveBeenCalled())
    expect(patchSpy.mock.calls[0][0].id).toBe('ssh:p1')
    expect(patchSpy.mock.calls[0][0].set).toMatchObject({
      'options.passwordSecret': 'secrow:pass-w8',
    })
    // The Password method explicitly selected above is persisted with its row.
    expect(patchSpy.mock.calls[0][0].set).toMatchObject({
      'options.auth': 'password',
    })

    // The editor's done appearance is true: the action row names the secret
    // the store now carries.
    expect(chipText(passwordField(container))).toBe('Password for deploy@web.example.com')
  })

  it('a Save pressed while the mint is still resolving still ends with the binding persisted', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    let resolveMint!: (value: { row: string }) => void
    const savePasswordSpy = vi.spyOn(client, 'savePassword').mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveMint = resolve
        }),
    )
    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    await storePassword(container, 'hunter2')

    // The mint is now in flight behind the deferred vault save. The user
    // presses Save Connection before it resolves — the reported shape.
    await vi.waitFor(() => expect(savePasswordSpy).toHaveBeenCalled())
    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    clickButtonByText(container, 'Save Connection', dialog)

    // Now the vault answers.
    resolveMint({ row: 'secrow:pass-race' })

    // The wire ends coherent: the stored profile carries the binding, not
    // auth-without-secret (the exact on-disk shape of the report).
    await vi.waitFor(() => {
      const sets = patchSpy.mock.calls.map((c) => c[0].set ?? {})
      expect(sets.some((s) => s['options.passwordSecret'] === 'secrow:pass-race')).toBe(true)
      expect(sets.some((s) => s['options.auth'] === 'password')).toBe(true)
    })
  })

  it('a password set on a normal connection survives reopening the editor', async () => {
    // Session 1: set the password. The write happens at the mint.
    const first = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    vi.spyOn(first.client, 'savePassword').mockResolvedValue({ row: 'secrow:prod-pass' })
    const patchSpy = vi.spyOn(first.client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await waitForProfiles(first.container, 1)
    await openProfileEditor(first.container, 'prod-web')
    selectProfileSection(first.container, 'Authentication')
    clickSegmentedOption(first.container, 'Password')
    await storePassword(first.container, 'hunter2')
    await vi.waitFor(() => expect(patchSpy).toHaveBeenCalled())

    // Reopen the editor on the profile exactly as the wire left it: the
    // binding must be visible from the store (through the inventory), not
    // from a mint in this session.
    const set = patchSpy.mock.calls[0][0].set as Record<string, unknown>
    const persisted: SSHProfile = {
      ...MOCK_PROFILES[0],
      options: {
        ...MOCK_PROFILES[0].options,
        auth: set['options.auth'] as AuthMode,
        passwordSecret: set['options.passwordSecret'] as string,
      },
    }
    cleanup()
    const second = mount({ profiles: [persisted], secretRows: MOCK_SECRET_ROWS })
    await waitForProfiles(second.container, 1)
    await openProfileEditor(second.container, 'prod-web')
    selectProfileSection(second.container, 'Authentication')

    // The reopened field HOLDS the persisted reference and reads as the row's
    // name — see the note in 'shows the bound secret under the Password
    // method in the editor'. The subject here is that the binding SURVIVED
    // the reopen, and the row shown is the one that was persisted.
    const field = passwordField(second.container)
    await vi.waitFor(() => {
      expect(chipText(field)).toBe('Password for prod-web')
    })
    expect(field.value).toBe('{{secret:secrow:prod-pass}}')
    expect(chipText(passwordField(second.container))).toBe('Password for prod-web')
  })

  it('says under the field that storing a password saves to the connection immediately', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')

    // The sentence moved with the control it belonged to: it was the hint
    // under the "Set Password" action row and it is the field's description
    // now. It is the same promise about the same write, and it must be
    // readable BEFORE the lock is pressed, not after.
    expect(container.textContent).toContain('Use the lock to store it immediately')
  })

  it('a refused binding write says the password was stored but the connection was not updated, and Save retries', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    vi.spyOn(client, 'savePassword').mockResolvedValue({ row: 'secrow:pass-w8' })
    const patchSpy = vi
      .spyOn(client, 'patchProfile')
      .mockRejectedValue(new RpcError('backend busy', -32000))

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    await storePassword(container, 'hunter2')

    // The mint's own write failed: said out loud, with the split named — the
    // secret is in the vault, the connection does not reference it yet, and
    // the draft keeps the binding so Save retries.
    await vi.waitFor(() => {
      expect(
        toasts().some(
          (t) => t.level === 'warning' && t.message.includes('created in the vault but not bound'),
        ),
      ).toBe(true)
    })
    expect(chipText(passwordField(container))).toBe('Password for deploy@web.example.com')

    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    clickButtonByText(container, 'Save Connection', dialog)
    await vi.waitFor(() => expect(patchSpy.mock.calls.length).toBeGreaterThanOrEqual(2))
  })
})

// ── Port resolution: the field and the validator read one value ───────────
//
// A saved profile adopted from an SSH alias omits options.port entirely
// (profiles.ts adoptAliasProfile — absent stays distinguishable from an
// explicit 22). The editor painted 22 in that state while validation rejected
// the empty draft: two derivations of one question, disagreeing exactly where
// it matters (nocx-a88r). The validator now reads the same resolved value the
// field paints — the effective/inheritance machinery — so the inherited
// default satisfies it and the password mint completes end to end.

describe('port resolution', () => {
  // The profile shape adoptAliasProfile produces: no port key at all. The
  // backend's effective resolution answers 22 (hardcoded default, source
  // "default"), which is what the field paints.
  const aliasAdopted: SSHProfile = {
    id: 'ssh:no-port',
    type: 'ssh',
    name: 'alias-box',
    options: { host: 'alias.example.com', user: 'deploy' },
  }
  const effectiveNoPort: EffectiveProfileDTO = {
    id: 'ssh:no-port',
    fields: {
      port: { value: 22, source: { kind: 'default', id: 'default', label: 'Default' } },
    },
  }

  // The owner's exact case: editing a connection whose port was never
  // explicit, setting a password, and saving — no "Port is required" anywhere
  // in the flow, and the save carries no synthesized port.
  it('a profile with no explicit port passes validation and its password mints and binds end to end', async () => {
    const { container, client } = mount({
      profiles: [aliasAdopted],
      effectiveProfiles: [effectiveNoPort],
    })
    const savePasswordSpy = vi.spyOn(client, 'savePassword').mockResolvedValue({
      row: 'secrow:pass-noport',
    })
    const patchSpy = vi
      .spyOn(client, 'patchProfile')
      .mockResolvedValue({ id: 'ssh:no-port', fields: {} })

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'alias-box')

    // The field paints the inherited default — the value validation must see.
    const portInput = container.querySelector('#profile-port') as HTMLInputElement
    await vi.waitFor(() => {
      expect(portInput.value).toBe('22')
    })

    // The password flow the owner hit: mint, bind, save.
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    await storePassword(container, 'hunter2')
    await vi.waitFor(() => {
      expect(savePasswordSpy).toHaveBeenCalled()
    })
    // bind() lands asynchronously after the mint resolves — wait for the
    // binding to be named on screen (as the sibling minting tests do) before
    // saving, so the save carries the binding, not a race with it.
    await vi.waitFor(() => {
      expect(chipText(passwordField(container))).toBe('Password for deploy@alias.example.com')
    })

    const dialog = findDialogByTitleContaining(container, 'alias-box')!
    clickButtonByText(container, 'Save Connection', dialog)

    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalled()
    })
    // The validator saw the resolved port, so nothing claimed it missing.
    expect(toasts().some((t) => t.message.includes('Port is required'))).toBe(false)
    // Absent stays absent: the save carries the binding and nothing else —
    // no synthesized options.port (nocx-a88r constraint).
    expect(patchSpy.mock.calls[0][0].set).toMatchObject({
      'options.passwordSecret': 'secrow:pass-noport',
    })
    expect(patchSpy.mock.calls[0][0].set).not.toHaveProperty('options.port')
  })

  // `|| 22` on the input also swallowed a genuine stored 0, so an invalid
  // stored port could never be shown back. The input now paints the resolved
  // value as-is, and the rule still rejects it with its own message.
  it('shows a stored port of 0 back as 0 and still rejects it with the rule message', async () => {
    const zeroPort: SSHProfile = {
      id: 'ssh:zero',
      type: 'ssh',
      name: 'zero-box',
      options: { host: 'zero.example.com', port: 0 },
    }
    const { container, client } = mount({ profiles: [zeroPort] })
    const patchSpy = vi
      .spyOn(client, 'patchProfile')
      .mockResolvedValue({ id: 'ssh:zero', fields: {} })

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'zero-box')

    const portInput = container.querySelector('#profile-port') as HTMLInputElement
    expect(portInput.value, 'a stored 0 must be shown, not painted over').toBe('0')

    // Saving with the invalid stored port is refused with the rule's message.
    const dialog = findDialogByTitleContaining(container, 'zero-box')!
    clickButtonByText(container, 'Save Connection', dialog)
    await vi.waitFor(() => {
      expect(toasts().some((t) => t.message.includes('Port must be between 1 and 65535'))).toBe(
        true,
      )
    })
    expect(patchSpy).not.toHaveBeenCalled()
  })

  // The paired ordinary case for the rule above: an explicitly typed valid
  // port still validates and saves, carried in the patch.
  it('an explicitly typed valid port still validates and saves', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(1, 2) })
    const patchSpy = vi
      .spyOn(client, 'patchProfile')
      .mockResolvedValue({ id: 'ssh:p2', fields: {} })

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-db')

    const portInput = container.querySelector('#profile-port') as HTMLInputElement
    expect(portInput.value).toBe('5432')
    fireEvent.input(portInput, { target: { value: '5433' } })

    const dialog = findDialogByTitleContaining(container, 'prod-db')!
    clickButtonByText(container, 'Save Connection', dialog)

    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalled()
    })
    expect(patchSpy.mock.calls[0][0].set).toMatchObject({ 'options.port': 5433 })
  })
})

// ── Shared impact stubs ──────────────────────────────────────────────────

const IMPACT_DANGEROUS: GroupImpactResponse = {
  dangerous: true,
  affectedProfiles: [
    {
      profileId: 'ssh:p2',
      profileName: 'prod-db',
      diffs: [{ field: 'passwordSecret', oldValue: null, newValue: 'secrow:new', dangerous: true }],
    },
  ],
}

const IMPACT_COSMETIC: GroupImpactResponse = {
  dangerous: false,
  affectedProfiles: [
    {
      profileId: 'ssh:p2',
      profileName: 'prod-db',
      diffs: [{ field: 'port', oldValue: 5432, newValue: 22, dangerous: false }],
    },
  ],
}

const IMPACT_DELETE_PROMOTE: GroupImpactResponse = {
  dangerous: false,
  deleteImpact: {
    action: 'promote_to_root',
    // The backend's own prose, which the dialog must never print.
    reason: '2 child groups will be promoted to root',
    affectedGroupIds: ['group:staging', 'group:beta'],
  },
  affectedProfiles: IMPACT_COSMETIC.affectedProfiles,
}

/**
 * Deleting a group that HAS no subgroups is not a refusal: the backend answers
 * `promote_to_root` and `DeleteGroupAtomic` removes it (review of ALX-3756 §2).
 * The `reason` here is the real string for that case, and it is about a fact
 * the person is not agreeing to.
 */
const IMPACT_DELETE_LEAF: GroupImpactResponse = {
  dangerous: false,
  deleteImpact: {
    action: 'promote_to_root',
    reason: 'group has no children',
    affectedGroupIds: [],
  },
}

/** `refuse` is the group having gone between opening the dialog and the
 *  preview — `ws_groups.go` answers it only for an unknown group or a tree the
 *  removal would break. */
const IMPACT_DELETE_REFUSED: GroupImpactResponse = {
  dangerous: false,
  deleteImpact: {
    action: 'refuse',
    reason: 'group "group:prod" not found',
    affectedGroupIds: [],
  },
}

// ── Helpers: find a dialog by title ────────────────────────────────────

function findDialogByTitle(container: HTMLElement, titleText: string): HTMLElement | null {
  const titles = container.querySelectorAll('.nocx-dialog__title')
  for (const t of titles) {
    if (t.textContent === titleText) return t.closest('.nocx-dialog')
  }
  return null
}

/** The box showConfirm mounts on document.body — outside the view's container. */
function findConfirmDialog(message: string): HTMLElement | null {
  for (const dialog of Array.from(document.body.querySelectorAll('dialog'))) {
    if (dialog.querySelector('.nocx-dialog__message')?.textContent === message) {
      return dialog
    }
  }
  return null
}

function findDialogByTitleContaining(container: HTMLElement, partial: string): HTMLElement | null {
  const titles = container.querySelectorAll('.nocx-dialog__title')
  for (const t of titles) {
    if (t.textContent && t.textContent.includes(partial)) return t.closest('.nocx-dialog')
  }
  return null
}

// ── Helper: the name a group header carries ──────────────────────────
//
// The header's text is the group's name plus its `(N)` count since ALX-3576:
// the count is data the heading announces, not chrome. A test that wants the
// header by name strips it instead of depending on which element holds the
// name — the heading is the kit's Caption now, and a test pinned to the old
// span would have to be rewritten again the next time the register moves.
function groupHeadingText(header: Element): string | undefined {
  const text = header.textContent?.trim() ?? ''
  return text.replace(/\s*\(\d+\)$/, '')
}

// ── Helper: open the group editor dialog ────────────────────────────────

async function openGroupEditorByName(container: HTMLElement, groupName: string) {
  const headers = container.querySelectorAll('.cm-group-header')
  const targetHeader = Array.from(headers).find((h) => groupHeadingText(h) === groupName)
  expect(targetHeader, `Group header "${groupName}" not found`).toBeTruthy()
  const editBtn = targetHeader!.querySelector(`[aria-label="Edit group ${groupName}"]`)
  expect(editBtn, `Edit button for "${groupName}" not found`).toBeTruthy()
  ;(editBtn! as HTMLElement).click()

  await vi.waitFor(() => {
    const dialog = findDialogByTitle(container, `Edit Group: ${groupName}`)
    expect(dialog, `Group edit dialog "${groupName}" not found`).toBeTruthy()
  })
}

/**
 * Click a section in the group editor's rail.
 */
function selectGroupSection(container: HTMLElement, label: string) {
  const btn = Array.from(container.querySelectorAll('.ui-tabs__list .ui-button')).find(
    (b) => b.textContent?.trim() === label,
  )
  expect(btn, `tab "${label}" not found`).toBeTruthy()
  ;(btn! as HTMLElement).click()
}

// ── Helper: open the profile edit dialog for a named profile ─────────────

async function openProfileEditor(container: HTMLElement, profileName: string) {
  // BY NAME, not "the first edit button": a test that opens one connection
  // after another (the stale-answer tests) must reach the one it names.
  const editBtn = container.querySelector(
    `.ui-collection-row__actions [aria-label="Edit ${profileName}"]`,
  )
  expect(editBtn, `Edit button for "${profileName}" not found`).toBeTruthy()
  ;(editBtn! as HTMLElement).click()

  await vi.waitFor(() => {
    const dialog = findDialogByTitleContaining(container, profileName)
    expect(dialog, `Profile edit dialog "${profileName}" not found`).toBeTruthy()
  })
}

function selectProfileSection(container: HTMLElement, label: string) {
  const btn = Array.from(container.querySelectorAll('.ui-tabs__list .ui-button')).find(
    (b) => b.textContent?.trim() === label,
  )
  expect(btn, `profile tab "${label}" not found`).toBeTruthy()
  ;(btn! as HTMLElement).click()
}

/**
 * The key input opens on Choose file (nocx-uvb3), which is what a user meets.
 * A test that is about the PATH field has to ask for it the way a user does —
 * by pressing the segment — rather than assuming the mode it used to open on.
 */
async function selectKeyPathMode(container: HTMLElement) {
  await vi.waitFor(() => {
    expect(container.querySelector('[aria-label="Key input mode"]')).toBeTruthy()
  })
  clickSegmentedOption(container, 'Path')
}

/** The ONE password field of the profile editor (nocx-3o0ed.4). */
function passwordField(container: HTMLElement): HTMLInputElement {
  const el = container.querySelector<HTMLInputElement>('#profile-auth-password')
  expect(el, 'password field not found').toBeTruthy()
  return el!
}

/** What a bound field READS as: the chip's text, never the handle. */
function chipText(input: HTMLInputElement): string | undefined {
  return input
    .closest('.ui-text-field__control')
    ?.querySelector('.ui-text-field__mark')
    ?.textContent?.trim()
}

/** Set a connection password the way a person does now: type it into the one
 *  password field and take the panel's offer to keep it. This is what "Set
 *  Password" was — the same mint, the same bind, reached through the field's
 *  own lock instead of through a button beside it. */
async function storePassword(container: HTMLElement, password: string): Promise<void> {
  const field = passwordField(container)
  fireEvent.input(field, { target: { value: password } })
  pressLock(field)
  await takePanelRow(`Store "${password}" in the vault\u2026`)
}

function clickSegmentedOption(container: HTMLElement, label: string) {
  const option = Array.from(container.querySelectorAll('[role="radio"]')).find(
    (r) => r.textContent?.trim() === label,
  )
  expect(option, `SegmentedControl option "${label}" not found`).toBeTruthy()
  ;(option! as HTMLElement).click()
}

// ── Four-way key input: connection editor ───────────────────────────────

describe('four-way key input — connection editor', () => {
  it('shows four modes (Path, Choose file, Paste key, Secret) for publicKey auth', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)

    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')

    // Set auth to Public Key
    clickSegmentedOption(container, 'Public Key')

    // Wait for the key input field
    await selectKeyPathMode(container)
    await vi.waitFor(() => {
      expect(container.querySelector('#profile-key-path')).toBeTruthy()
    })

    // The SegmentedControl should have all four options
    const segments = container.querySelectorAll('[role="radio"]')
    const keySegments = Array.from(segments).filter(
      (s) =>
        s.textContent?.trim() === 'Path' ||
        s.textContent?.trim() === 'Choose file' ||
        s.textContent?.trim() === 'Paste key' ||
        s.textContent?.trim() === 'Secret',
    )
    expect(keySegments.length).toBe(4)
  })

  // The editor used to open on Path, which is the one mode that asks the user
  // for something they have to know — an absolute path, typed from memory,
  // with the native picker behind Browse absent outside a packaged build.
  // Asserted from the state a user starts in: the segment is selected without
  // anybody clicking it, and the path field is not the one on screen.
  it('opens on Choose file, the mode that asks for nothing', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)

    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')

    const group = await vi.waitFor(() => {
      const g = container.querySelector('[aria-label="Key input mode"]')
      expect(g).toBeTruthy()
      return g!
    })
    const segments = Array.from(group.querySelectorAll('[role="radio"]'))
    expect(segments[0].textContent?.trim()).toBe('Choose file')
    expect(segments[0].getAttribute('aria-checked')).toBe('true')
    expect(container.querySelector('#profile-key-path')).toBeNull()
  })

  it('path mode records a path and calls no vault method', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const saveKeyMatSpy = vi.spyOn(client, 'saveKeyMaterial')

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')

    await selectKeyPathMode(container)
    await vi.waitFor(() => {
      expect(container.querySelector('#profile-key-path')).toBeTruthy()
    })

    // Type a path
    const pathInput = container.querySelector('#profile-key-path') as HTMLInputElement
    fireEvent.input(pathInput, { target: { value: '/home/user/.ssh/id_ed25519' } })

    // Save the profile
    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    const saveBtn = Array.from(dialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Connection',
    )
    expect(saveBtn, 'Save Connection button not found').toBeTruthy()
    fireEvent.click(saveBtn!)

    // saveKeyMaterial should NOT have been called (no vault interaction for path mode)
    expect(saveKeyMatSpy).not.toHaveBeenCalled()
  })

  // Choosing a file must STORE THE KEY, not a filename. It used to read
  // `File.path` — an Electron extension present in neither a browser nor a
  // Wails webview — so the fallback fired every time and `id_ed25519` was
  // saved as if it were a path to a key. Broken on every target, and no test
  // asked what the mode actually produced.
  it('choose-file mode stores the file contents as key material, not its name', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const saveKeyMatSpy = vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:key-file',
      fingerprint: 'SHA256:abc123',
      passphraseWanted: false,
    })
    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')
    clickSegmentedOption(container, 'Choose file')

    const KEY = '-----BEGIN PRIVATE KEY-----\nfrom-a-file\n-----END PRIVATE KEY-----'
    const native = container.querySelector('.ui-file-input__native') as HTMLInputElement
    expect(native, 'file input not found').toBeTruthy()
    const file = new File([KEY], 'id_ed25519', { type: 'text/plain' })
    Object.defineProperty(native, 'files', { value: [file], configurable: true })
    fireEvent.change(native)

    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    await vi.waitFor(() => {
      const btn = Array.from(dialog.querySelectorAll('.ui-button')).find(
        (b) => b.textContent?.trim() === 'Save Connection',
      )
      expect(btn).toBeTruthy()
    })
    const saveBtn = Array.from(dialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Connection',
    )!
    fireEvent.click(saveBtn)

    await vi.waitFor(() => {
      expect(saveKeyMatSpy).toHaveBeenCalled()
    })
    // The CONTENTS reached the vault.
    expect(saveKeyMatSpy.mock.calls[0][0]).toBe(KEY)
    // The minted row is bound on the profile — and no filename is anywhere
    // on the wire.
    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalled()
    })
    expect(patchSpy.mock.calls[0][0].set).toMatchObject({
      'options.keySecret': 'secrow:key-file',
    })
    for (const call of patchSpy.mock.calls) {
      expect(JSON.stringify(call)).not.toContain('id_ed25519')
    }
  })

  it('material mode calls saveKeyMaterial and records no path', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const saveKeyMatSpy = vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:key-mat',
      fingerprint: 'SHA256:abc123',
      passphraseWanted: false,
    })
    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')

    // Switch to Paste key mode
    clickSegmentedOption(container, 'Paste key')

    await vi.waitFor(() => {
      expect(container.querySelector('#profile-key-text')).toBeTruthy()
    })

    // Paste key text
    const keyInput = container.querySelector('#profile-key-text') as HTMLInputElement
    fireEvent.input(keyInput, {
      target: { value: '-----BEGIN PRIVATE KEY-----\nMIIEvQIB...\n-----END PRIVATE KEY-----' },
    })

    // Save
    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    const saveBtn = Array.from(dialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Connection',
    )
    expect(saveBtn, 'Save button not found').toBeTruthy()
    fireEvent.click(saveBtn!)

    await vi.waitFor(() => {
      expect(saveKeyMatSpy).toHaveBeenCalled()
    })

    // And no path is recorded: the profile binds the minted row instead —
    // the half of the criterion that used to be unassertable with a
    // credential in the way.
    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalled()
    })
    expect(patchSpy.mock.calls[0][0].set).toMatchObject({
      'options.keySecret': 'secrow:key-mat',
    })
    for (const call of patchSpy.mock.calls) {
      expect(JSON.stringify(call)).not.toContain('keyPath')
    }
    expect(saveKeyMatSpy).toHaveBeenCalledWith(
      expect.stringContaining('BEGIN PRIVATE KEY'),
      // ADR-0016: the secret owns its name — the save carries the generated
      // name, which says WHAT the secret is as well as whose login it is. A
      // connection that stores a key and its passphrase would otherwise
      // produce two rows called `deploy@web.example.com`.
      'Key for deploy@web.example.com',
    )
  })

  // ── Key-passphrase ask (nocx-dze3) ────────────────────────────────────
  // Saving a passphrase-protected key must ask for the key's passphrase on
  // the spot, verify it against the key, and store it — not defer the ask to
  // connect time, where a wrong passphrase is a dead end. The prompt names
  // the KEY, so the vault passphrase can never be typed into it by mistake.

  async function openKeyPassphrasePrompt(container: HTMLElement) {
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')
    clickSegmentedOption(container, 'Paste key')
    await vi.waitFor(() => {
      expect(container.querySelector('#profile-key-text')).toBeTruthy()
    })
    fireEvent.input(container.querySelector('#profile-key-text')!, {
      target: {
        value:
          '-----BEGIN OPENSSH PRIVATE KEY-----\nencrypted-fixture\n-----END OPENSSH PRIVATE KEY-----',
      },
    })
    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    const saveBtn = Array.from(dialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Connection',
    )!
    fireEvent.click(saveBtn)
    await vi.waitFor(() => {
      expect(container.querySelector('.ui-prompt__title')?.textContent).toContain('Passphrase for')
    })
  }

  it('asks for the key passphrase when saveKeyMaterial reports passphraseWanted', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:key-enc',
      fingerprint: 'SHA256:enc123',
      passphraseWanted: true,
    })

    await openKeyPassphrasePrompt(container)

    // The prompt names the KEY it belongs to — not "the vault", not "a
    // passphrase". The generated secret name is user@host.
    expect(container.querySelector('.ui-prompt__title')?.textContent).toBe(
      'Passphrase for deploy@web.example.com',
    )

    expect(container.querySelector('.ui-prompt__body')?.textContent).toContain('Key passphrase')
  })

  it('stores a verified passphrase and continues the save', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const savePassphraseSpy = vi
      .spyOn(client, 'saveKeyPassphrase')
      .mockResolvedValue({ row: 'secrow:pass-enc' })
    vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:key-enc',
      fingerprint: 'SHA256:enc123',
      passphraseWanted: true,
    })
    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await openKeyPassphrasePrompt(container)

    fireEvent.input(container.querySelector('#key-passphrase')!, {
      target: { value: 'correct-horse' },
    })
    const saveBtn = Array.from(container.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save passphrase',
    )!
    fireEvent.click(saveBtn)

    await vi.waitFor(() => {
      expect(savePassphraseSpy).toHaveBeenCalledWith(
        'secrow:key-enc',
        'correct-horse',
        'Passphrase for deploy@web.example.com',
      )
    })
    // The save the prompt interrupted continues — with both minted rows bound.
    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalled()
    })
    expect(patchSpy.mock.calls[0][0].set).toMatchObject({
      'options.keySecret': 'secrow:key-enc',
      'options.keyPassphraseSecret': 'secrow:pass-enc',
    })
  })

  it('refuses a wrong passphrase in the prompt, keeping the key saved', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const savePassphraseSpy = vi.spyOn(client, 'saveKeyPassphrase').mockRejectedValue(
      new RpcError('that passphrase does not open this key', -32603, {
        reason: 'invalid-key-passphrase',
      }),
    )
    vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:key-enc',
      fingerprint: 'SHA256:enc123',
      passphraseWanted: true,
    })
    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await openKeyPassphrasePrompt(container)

    fireEvent.input(container.querySelector('#key-passphrase')!, {
      target: { value: 'wrong-passphrase' },
    })
    const saveBtn = Array.from(container.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save passphrase',
    )!
    fireEvent.click(saveBtn)

    // Refused there and then: the backend's sentence lands in the field, the
    // prompt stays open, and the deferred save has NOT run.
    await vi.waitFor(() => {
      expect(container.textContent).toContain('that passphrase does not open this key')
    })
    expect(container.querySelector('.ui-prompt')).toBeTruthy()
    expect(patchSpy).not.toHaveBeenCalled()
    // The key material itself was already stored and is not rolled back.
    expect(savePassphraseSpy).toHaveBeenCalledTimes(1)
  })

  it('declining keeps the key and continues the save', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const savePassphraseSpy = vi.spyOn(client, 'saveKeyPassphrase')
    vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:key-enc',
      fingerprint: 'SHA256:enc123',
      passphraseWanted: true,
    })
    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await openKeyPassphrasePrompt(container)

    const skipBtn = Array.from(container.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Not now',
    )!
    fireEvent.click(skipBtn)

    // Declining is allowed: nothing stored, nothing rolled back, the save the
    // prompt interrupted continues.
    expect(savePassphraseSpy).not.toHaveBeenCalled()
    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalled()
    })
    expect(container.querySelector('.ui-prompt')).toBeNull()
  })

  it('switching from material to path clears the key text', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')

    clickSegmentedOption(container, 'Paste key')

    // Type key text
    const keyInput = container.querySelector('#profile-key-text') as HTMLInputElement
    expect(keyInput, 'Key text field should be visible').toBeTruthy()
    fireEvent.input(keyInput, { target: { value: 'some-private-key-text' } })

    // Switch to Path mode
    clickSegmentedOption(container, 'Path')

    // The key text field should no longer be visible
    await vi.waitFor(() => {
      expect(container.querySelector('#profile-key-text')).toBeFalsy()
    })

    // The path field should be visible now
    expect(container.querySelector('#profile-key-path')).toBeTruthy()
  })

  it('shows the bound key secret as the current value of the Secret picker', async () => {
    const PROFILE_WITH_KEY_SECRET: SSHProfile = {
      ...MOCK_PROFILES[0],
      options: {
        ...MOCK_PROFILES[0].options,
        auth: 'publicKey',
        keySecret: 'secrow:kmat',
      },
    }
    const { container } = mount({
      profiles: [PROFILE_WITH_KEY_SECRET],
      secretRows: [{ ...MOCK_SECRET_ROWS[0], id: 'secrow:kmat' }],
    })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')

    // The bound row is the picker's current value — visible before Connect
    // is pressed, not an empty credential the user must remember (b5bu).
    clickSegmentedOption(container, 'Secret')
    await vi.waitFor(() => {
      const picker = container
        .querySelector('label[for="profile-key-secret"]')!
        .closest('.ui-field')!
        .querySelector('.ui-select') as HTMLSelectElement
      expect(picker, 'Secret picker not found').toBeTruthy()
      expect(picker.value).toBe('secrow:kmat')
    })
  })
  async function bindsOnSave(bind: (field: HTMLInputElement) => Promise<void>): Promise<void> {
    const { container, client } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      secretRows: MOCK_SECRET_ROWS,
    })
    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')

    // There is no source to choose in advance any more (nocx-3o0ed.4): the
    // person reaches for a stored secret through the field's own panel, and
    // the field then HOLDS the reference. What is asserted below is unchanged
    // — the handle reaches the patch — because the binding is observable at
    // the write seam and nowhere in the value a person reads.
    const field = passwordField(container)
    await bind(field)
    expect(field.value).toBe('{{secret:secrow:prod-pass}}')
    expect(chipText(field)).toBe('Password for prod-web')

    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    const saveBtn = Array.from(dialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Connection',
    )
    expect(saveBtn, 'Save Connection button not found').toBeTruthy()
    fireEvent.click(saveBtn!)

    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalledTimes(1)
    })
    expect(patchSpy.mock.calls[0][0].set).toMatchObject({
      'options.passwordSecret': 'secrow:prod-pass',
    })
  }

  it("binding a row through the field's lock reaches the save", async () => {
    await bindsOnSave((field) => bindSecretFromLock(field, 'Password for prod-web'))
  })

  it("binding a row through the field's '@' reaches the same save", async () => {
    // TWO DOORS, ONE BINDING. The explicit door and the passive one differ in
    // what they do to a LOCKED vault (secret-picker.ts) and in nothing else;
    // a binding made through either must reach the wire identically, or the
    // two doors are two features.
    // A space ends the trigger word, exactly as it does in an @-mention
    // (secret-picker-field.ts), so the filter is the distinctive part of the
    // name rather than the whole of it.
    await bindsOnSave((field) => bindSecretByTyping(field, 'prod', 'Password for prod-web'))
  })

  it('preserves newlines in pasted key text on save', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    const saveKeyMatSpy = vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:key-nl',
      fingerprint: 'SHA256:newline-test',
      passphraseWanted: false,
    })

    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')

    // Switch to Paste key mode
    clickSegmentedOption(container, 'Paste key')

    await vi.waitFor(() => {
      expect(container.querySelector('#profile-key-text')).toBeTruthy()
    })

    // Set a multi-line key value directly on the textarea, then dispatch input
    const keyField = container.querySelector('#profile-key-text') as HTMLTextAreaElement
    const keyContent =
      '-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n'
    const originalNewlineCount = (keyContent.match(/\n/g) || []).length
    keyField.value = keyContent
    fireEvent.input(keyField)

    // Save
    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    const saveBtn = Array.from(dialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Connection',
    )
    expect(saveBtn, 'Save button not found').toBeTruthy()
    fireEvent.click(saveBtn!)

    await vi.waitFor(() => {
      expect(saveKeyMatSpy).toHaveBeenCalled()
    })

    const capturedArg = saveKeyMatSpy.mock.calls[0][0]
    const capturedNewlineCount = (capturedArg.match(/\n/g) || []).length
    expect(capturedNewlineCount).toBe(originalNewlineCount)
    expect(capturedNewlineCount).toBeGreaterThan(0)
    // Confirm it's the same content, not truncated
    expect(capturedArg).toBe(keyContent)
  })
})

// ── Three-way key input: group editor ──────────────────────────────────

describe('four-way key input — group editor', () => {
  it('shows four modes for publicKey in group defaults', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)

    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')

    // Set auth to Public Key (the group editor has an AuthMethodEditor inside)
    clickSegmentedOption(container, 'Public Key')

    const group = await vi.waitFor(() => {
      const g = container.querySelector('[aria-label="Key input mode"]')
      expect(g).toBeTruthy()
      return g!
    })
    // Group defaults open on the same mode the connection editor does, and it
    // is the leftmost segment (nocx-uvb3).
    const first = group.querySelector('[role="radio"]')!
    expect(first.textContent?.trim()).toBe('Choose file')
    expect(first.getAttribute('aria-checked')).toBe('true')

    await selectKeyPathMode(container)
    await vi.waitFor(() => {
      expect(container.querySelector('#group-default-key-path')).toBeTruthy()
    })

    // The SegmentedControl should have all four key input options
    const segments = container.querySelectorAll('[role="radio"]')
    const keySegments = Array.from(segments).filter(
      (s) =>
        s.textContent?.trim() === 'Path' ||
        s.textContent?.trim() === 'Choose file' ||
        s.textContent?.trim() === 'Paste key' ||
        s.textContent?.trim() === 'Secret',
    )
    expect(keySegments.length).toBe(4)
  })

  it('path mode records a path in group defaults', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)

    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')
    clickSegmentedOption(container, 'Public Key')

    await selectKeyPathMode(container)
    await vi.waitFor(() => {
      expect(container.querySelector('#group-default-key-path')).toBeTruthy()
    })

    const pathInput = container.querySelector('#group-default-key-path') as HTMLInputElement
    fireEvent.input(pathInput, { target: { value: '/home/user/.ssh/id_ed25519' } })

    // Verify the path was entered
    expect(pathInput.value).toBe('/home/user/.ssh/id_ed25519')
  })

  it('Paste key mode exists and can be selected', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)

    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')
    clickSegmentedOption(container, 'Public Key')

    // Switch to Paste key
    clickSegmentedOption(container, 'Paste key')

    await vi.waitFor(() => {
      expect(container.querySelector('#group-default-key-text')).toBeTruthy()
    })

    const keyInput = container.querySelector('#group-default-key-text') as HTMLInputElement
    fireEvent.input(keyInput, { target: { value: 'pasted-key-content' } })
    expect(keyInput.value).toBe('pasted-key-content')
  })

  it('switching modes clears the previous mode value', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)

    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')
    clickSegmentedOption(container, 'Public Key')

    // Enter path mode value
    await selectKeyPathMode(container)
    const pathInput = container.querySelector('#group-default-key-path') as HTMLInputElement
    fireEvent.input(pathInput, { target: { value: '/tmp/test-key' } })

    // Switch to Paste key — path should be cleared
    clickSegmentedOption(container, 'Paste key')

    await vi.waitFor(() => {
      expect(container.querySelector('#group-default-key-text')).toBeTruthy()
    })

    // Switch back to Path — the path should be cleared
    await selectKeyPathMode(container)
    await vi.waitFor(() => {
      expect(container.querySelector('#group-default-key-path')).toBeTruthy()
    })

    // The path input should be empty (cleared on mode switch)
    const pathInput2 = container.querySelector('#group-default-key-path') as HTMLInputElement
    expect(pathInput2.value).toBe('')
  })

  it('preserves newlines in pasted key text on group save', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    const saveKeyMatSpy = vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:grp-nl',
      fingerprint: 'SHA256:group-newline',
      passphraseWanted: false,
    })
    const apply = vi.spyOn(client, 'groupApply').mockResolvedValue([])
    vi.spyOn(client, 'groupImpact').mockResolvedValue(IMPACT_COSMETIC)

    await waitForProfiles(container, 3)
    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')
    clickSegmentedOption(container, 'Public Key')

    // Switch to Paste key mode
    clickSegmentedOption(container, 'Paste key')

    await vi.waitFor(() => {
      expect(container.querySelector('#group-default-key-text')).toBeTruthy()
    })

    // Set multi-line key value directly on the textarea, then dispatch input
    const keyField = container.querySelector('#group-default-key-text') as HTMLTextAreaElement
    const keyContent = '-----BEGIN EC PRIVATE KEY-----\nMHQCAQEEIIm\n-----END EC PRIVATE KEY-----\n'
    const originalNewlineCount = (keyContent.match(/\n/g) || []).length
    keyField.value = keyContent
    fireEvent.input(keyField)

    // Save the group
    const dialog = findDialogByTitle(container, 'Edit Group: Production')!
    const saveBtn = Array.from(dialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Group',
    )
    expect(saveBtn, 'Save Group button not found').toBeTruthy()
    fireEvent.click(saveBtn!)

    await vi.waitFor(() => {
      expect(saveKeyMatSpy).toHaveBeenCalled()
    })

    const capturedArg = saveKeyMatSpy.mock.calls[0][0]
    const capturedNewlineCount = (capturedArg.match(/\n/g) || []).length
    expect(capturedNewlineCount).toBe(originalNewlineCount)
    expect(capturedNewlineCount).toBeGreaterThan(0)
    expect(capturedArg).toBe(keyContent)
    await vi.waitFor(() =>
      expect(apply.mock.calls[0]?.[0][0].defaults?.keySecret).toBe('secrow:grp-nl'),
    )
  })
})

// ── Native file picker (dialog.openFile) ───────────────────────────────

describe('native file picker — path mode', () => {
  it('Browse fills the path field with the picked absolute path', async () => {
    const openFileDialog = vi.fn().mockResolvedValue({ path: '/home/dev/.ssh/id_ed25519' })
    const { container } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      openFileDialog,
    })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')

    await selectKeyPathMode(container)
    await vi.waitFor(() => {
      expect(container.querySelector('#profile-key-path')).toBeTruthy()
    })

    const browse = container.querySelector(
      '[aria-label="Browse for a private key file"]',
    ) as HTMLButtonElement
    expect(browse, 'Browse button should be present when a dialog client is wired').toBeTruthy()
    browse.click()

    await vi.waitFor(() => {
      expect(openFileDialog).toHaveBeenCalled()
    })
    const pathInput = container.querySelector('#profile-key-path') as HTMLInputElement
    await vi.waitFor(() => {
      expect(pathInput.value).toBe('/home/dev/.ssh/id_ed25519')
    })
  })

  // The dev-web harness has no Wails runtime: the picker rejects, and the
  // surface must degrade — the outcome is a toast, the path field still
  // hand-typable — not fail.
  it('degrades when the native picker is unavailable', async () => {
    const openFileDialog = vi.fn().mockRejectedValue(new Error('dialog not available'))
    const { container } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      openFileDialog,
    })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')

    await selectKeyPathMode(container)
    await vi.waitFor(() => {
      expect(container.querySelector('#profile-key-path')).toBeTruthy()
    })

    const browse = container.querySelector(
      '[aria-label="Browse for a private key file"]',
    ) as HTMLButtonElement
    expect(browse, 'Browse button should be present when a dialog client is wired').toBeTruthy()
    browse.click()

    await vi.waitFor(() => {
      expect(
        toasts().some((t) => t.message.includes('The native file picker is not available here')),
      ).toBe(true)
    })
    expect(toasts().some((t) => t.level === 'danger')).toBe(true)

    // The path field still works by hand.
    const pathInput = container.querySelector('#profile-key-path') as HTMLInputElement
    fireEvent.input(pathInput, { target: { value: '~/.ssh/id_ed25519' } })
    expect(pathInput.value).toBe('~/.ssh/id_ed25519')
  })

  it('no Browse action when no dialog capability is wired', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')

    await selectKeyPathMode(container)
    await vi.waitFor(() => {
      expect(container.querySelector('#profile-key-path')).toBeTruthy()
    })
    expect(container.querySelector('[aria-label="Browse for a private key file"]')).toBeNull()
  })
})

// ── Group editor tests ──────────────────────────────────────────────────

describe('group editor', () => {
  it('blast radius appears before applying', async () => {
    const { container, client } = mount({
      profiles: MOCK_PROFILES,
      groups: MOCK_GROUPS,
    })
    await waitForProfiles(container, 3)

    await openGroupEditorByName(container, 'Production')

    // Impact section should not be visible before any change
    expect(container.querySelector('.cm-impact-count')).toBeFalsy()

    const impactSpy = vi.spyOn(client, 'groupImpact').mockResolvedValue(IMPACT_COSMETIC)

    selectGroupSection(container, 'Connection')

    // Change the port default to trigger impact computation
    const portInput = container.querySelector('#group-default-port') as HTMLInputElement
    expect(portInput).toBeTruthy()
    fireEvent.input(portInput, { target: { value: '22' } })

    // Wait for the impact summary to appear
    await vi.waitFor(() => {
      const count = container.querySelector('.cm-impact-count')
      expect(count).toBeTruthy()
      expect(count!.textContent).toContain('Affects')
    })

    expect(impactSpy).toHaveBeenCalled()
  })

  it.each(['confirm', 'cancel'])(
    'reviews the final group password binding before %s',
    async (decision) => {
      const { container, client } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
      const mint = vi.spyOn(client, 'savePassword').mockResolvedValue({ row: 'secrow:shared' })
      const apply = vi.spyOn(client, 'groupApply').mockResolvedValue([])
      vi.spyOn(client, 'groupImpact').mockImplementation(({ group }) =>
        Promise.resolve(
          group?.defaults?.passwordSecret === 'secrow:shared' ? IMPACT_DANGEROUS : IMPACT_COSMETIC,
        ),
      )
      await waitForProfiles(container, 3)
      await openGroupEditorByName(container, 'Production')
      selectGroupSection(container, 'Connection')
      clickSegmentedOption(container, 'Password')
      fireEvent.input(container.querySelector('#group-default-auth-password')!, {
        target: { value: 'fixture-password' },
      })
      clickButtonByText(
        container,
        'Save Group',
        findDialogByTitle(container, 'Edit Group: Production')!,
      )
      const confirm = '.cm-danger-confirm input[type="checkbox"]'
      await vi.waitFor(() => expect(container.querySelector(confirm)).toBeTruthy())
      expect(apply).not.toHaveBeenCalled()
      const dialog = findDialogByTitle(container, 'Edit Group: Production')!
      expect(dialog.querySelector('.cm-impact-profile')?.textContent).toBe('prod-db')
      expect(dialog.querySelector('.cm-impact-diffs')?.textContent).toContain('secrow:new')
      if (decision === 'cancel') {
        clickButtonByText(container, 'Cancel', dialog)
        await openGroupEditorByName(container, 'Production')
        expect(apply).not.toHaveBeenCalled()
        expect(container.querySelector(confirm)).toBeNull()
        return
      }
      fireEvent.click(container.querySelector(confirm)!)
      clickButtonByText(
        container,
        'Save Group',
        findDialogByTitle(container, 'Edit Group: Production')!,
      )
      await vi.waitFor(() => expect(apply).toHaveBeenCalled())
      expect(mint).toHaveBeenCalledTimes(1)
      expect(mint).toHaveBeenCalledWith('fixture-password', expect.any(String))
      expect(apply.mock.calls[0][0][0].defaults?.passwordSecret).toBe('secrow:shared')
      expect(JSON.stringify(apply.mock.calls)).not.toContain('fixture-password')
    },
  )

  it('keeps the group editable when Vault refuses a typed password and clears the draft on cancel', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    vi.spyOn(client, 'savePassword').mockRejectedValue(new Error('Vault unavailable'))
    const apply = vi.spyOn(client, 'groupApply')
    vi.spyOn(client, 'groupImpact').mockResolvedValue(IMPACT_COSMETIC)
    await waitForProfiles(container, 3)
    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')
    clickSegmentedOption(container, 'Password')
    const field = () => container.querySelector<HTMLInputElement>('#group-default-auth-password')!
    fireEvent.input(field(), { target: { value: 'fixture-password' } })
    const dialog = findDialogByTitle(container, 'Edit Group: Production')!
    clickButtonByText(container, 'Save Group', dialog)
    await vi.waitFor(() =>
      expect(
        toasts().some((t) => t.level === 'danger' && t.message.includes('Vault unavailable')),
      ).toBe(true),
    )
    expect(apply).not.toHaveBeenCalled()
    expect(field().value).toBe('fixture-password')
    clickButtonByText(container, 'Cancel', dialog)
    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')
    clickSegmentedOption(container, 'Password')
    expect(field().value).toBe('')
  })

  it('a group default under Auto shows its bound password and offers no input to replace it', async () => {
    const groups: ProfileGroup[] = [
      {
        id: 'group:prod',
        name: 'Production',
        defaults: { auth: '', passwordSecret: 'secrow:group-pass' },
      },
    ]
    const { container, client } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      groups,
      secretRows: [{ ...MOCK_SECRET_ROWS[1], id: 'secrow:group-pass' }],
    })
    await waitForProfiles(container, 1)
    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')

    const field = (): HTMLInputElement | null =>
      container.querySelector<HTMLInputElement>('#group-default-auth-password')
    await vi.waitFor(() => expect(field()).toBeTruthy())
    // The binding is visible — Auto must not hide what authenticates the
    // connections that inherit it — and it cannot be typed over, because
    // Save Group has no way to store a replacement.
    expect(chipText(field()!)).toBe('Password for prod-web')
    expect(field()!.disabled).toBe(true)

    const apply = vi.spyOn(client, 'groupApply').mockResolvedValue(groups)
    clickButtonByText(
      container,
      'Save Group',
      findDialogByTitle(container, 'Edit Group: Production')!,
    )
    await vi.waitFor(() => expect(apply).toHaveBeenCalled())
    expect(apply.mock.calls[0][0][0].defaults?.passwordSecret).toBe('secrow:group-pass')
  })

  it('dangerous change gates the save button', async () => {
    const { container, client } = mount({
      profiles: MOCK_PROFILES,
      groups: MOCK_GROUPS,
    })
    await waitForProfiles(container, 3)

    await openGroupEditorByName(container, 'Production')

    const impactSpy = vi.spyOn(client, 'groupImpact').mockResolvedValue(IMPACT_DANGEROUS)

    selectGroupSection(container, 'Connection')

    // Change a default to trigger impact computation
    const portInput = container.querySelector('#group-default-port') as HTMLInputElement
    expect(portInput).toBeTruthy()
    fireEvent.input(portInput, { target: { value: '22' } })

    // Wait for dangerous badge to appear
    await vi.waitFor(() => {
      expect(container.querySelector('.cm-impact-danger-badge')).toBeTruthy()
    })

    // Scope to the group editor dialog
    const groupDialog = findDialogByTitle(container, 'Edit Group: Production')!

    // Save button should be disabled before confirmation
    const saveBtn = Array.from(groupDialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Group',
    )
    expect(saveBtn).toBeTruthy()
    expect((saveBtn! as HTMLButtonElement).disabled).toBe(true)

    // Click the danger confirmation checkbox
    const confirmCheckbox = groupDialog.querySelector(
      '.cm-danger-confirm input[type="checkbox"]',
    ) as HTMLInputElement
    expect(confirmCheckbox).toBeTruthy()
    fireEvent.click(confirmCheckbox)

    // Save button should now be enabled
    await vi.waitFor(() => {
      expect((saveBtn! as HTMLButtonElement).disabled).toBe(false)
    })

    expect(impactSpy).toHaveBeenCalled()
  })

  it('cosmetic change does not gate the save', async () => {
    const { container, client } = mount({
      profiles: MOCK_PROFILES,
      groups: MOCK_GROUPS,
    })
    await waitForProfiles(container, 3)

    await openGroupEditorByName(container, 'Production')

    const impactSpy = vi.spyOn(client, 'groupImpact').mockResolvedValue(IMPACT_COSMETIC)

    selectGroupSection(container, 'Connection')

    // Change a non-dangerous default
    const portInput = container.querySelector('#group-default-port') as HTMLInputElement
    expect(portInput).toBeTruthy()
    fireEvent.input(portInput, { target: { value: '22' } })

    // Wait for impact to appear
    await vi.waitFor(() => {
      expect(container.querySelector('.cm-impact-count')).toBeTruthy()
    })

    const groupDialog = findDialogByTitle(container, 'Edit Group: Production')!

    // No danger confirmation checkbox should exist
    expect(groupDialog.querySelector('.cm-danger-confirm')).toBeFalsy()

    // Save button should be enabled
    const saveBtn = Array.from(groupDialog.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Save Group',
    )
    expect(saveBtn).toBeTruthy()
    expect((saveBtn! as HTMLButtonElement).disabled).toBe(false)

    expect(impactSpy).toHaveBeenCalled()
  })

  it('cancelling the editor applies nothing', async () => {
    const { container, client } = mount({
      profiles: MOCK_PROFILES,
      groups: MOCK_GROUPS,
    })
    await waitForProfiles(container, 3)

    await openGroupEditorByName(container, 'Production')

    const applySpy = vi.spyOn(client, 'groupApply')

    // Find Cancel inside the group editor dialog
    const groupDialog = findDialogByTitle(container, 'Edit Group: Production')
    expect(groupDialog, 'Group dialog not found').toBeTruthy()
    const cancelBtn = Array.from(groupDialog!.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Cancel',
    )
    expect(cancelBtn).toBeTruthy()
    ;(cancelBtn! as HTMLElement).click()

    // The group dialog should close
    await vi.waitFor(() => {
      expect(findDialogByTitle(container, 'Edit Group: Production')).toBeFalsy()
    })

    // groupApply should never be called
    expect(applySpy).not.toHaveBeenCalled()
  })

  // The editor's footer follows the kit's one order (ALX-3571): the answer
  // at the trailing end, and Delete Connection — which is NOT the answer this
  // dialog asks for — at the opposite edge, where it cannot be pressed on the
  // way to Save. A new connection has no leading control at all.
  it('puts Delete Connection at the opposite edge of the editor footer', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)

    const row = Array.from(container.querySelectorAll('.ui-collection-row')).find((r) =>
      r.textContent?.includes('prod-web'),
    )
    expect(row, 'the prod-web row is not in the list').toBeTruthy()
    ;(row!.querySelector('[aria-label^="Edit "]') as HTMLElement).click()
    await vi.waitFor(() => {
      expect(findDialogByTitleContaining(container, 'prod-web')).toBeTruthy()
    })
    const editor = findDialogByTitleContaining(container, 'prod-web')!
    const footer = editor.querySelector<HTMLElement>('.nocx-dialog__actions')!
    expect(
      [...footer.children].map((element) =>
        element.classList.contains('nocx-dialog__actions-start')
          ? `start:${element.textContent?.trim() ?? ''}`
          : (element.textContent?.trim() ?? ''),
      ),
    ).toEqual(['start:Delete Connection', 'Cancel', 'Save Connection'])

    clickButtonByText(container, 'Cancel', editor)
    await vi.waitFor(() => {
      expect(findDialogByTitleContaining(container, 'prod-web')).toBeFalsy()
    })

    clickButtonByText(container, '+ New connection')
    await vi.waitFor(() => expect(container.querySelector('#quick-connect-input')).toBeTruthy())
    fireEvent.input(container.querySelector('#quick-connect-input')!, {
      target: { value: 'deploy@new.example.com' },
    })
    clickButtonByText(container, 'Next')
    await vi.waitFor(() => expect(container.querySelector('#profile-name')).toBeTruthy())
    const fresh = findDialogByTitleContaining(container, 'New Connection')!
    const freshFooter = fresh.querySelector<HTMLElement>('.nocx-dialog__actions')!
    // Only a new connection offers another draft instead of Delete.
    expect([...freshFooter.children].map((element) => element.textContent?.trim())).toEqual([
      'Add more',
      'Cancel',
      'Create Connection',
    ])
  })

  it('confirms a connection delete with the English words the box always had (nocx-5dqdm)', async () => {
    const { container } = mount({
      profiles: MOCK_PROFILES,
      groups: MOCK_GROUPS,
    })
    await waitForProfiles(container, 3)

    const row = Array.from(container.querySelectorAll('.ui-collection-row')).find((r) =>
      r.textContent?.includes('prod-web'),
    )
    expect(row, 'the prod-web row is not in the list').toBeTruthy()
    ;(row!.querySelector('[aria-label^="Edit "]') as HTMLElement).click()
    await vi.waitFor(() => {
      expect(findDialogByTitleContaining(container, 'prod-web')).toBeTruthy()
    })
    const editor = findDialogByTitleContaining(container, 'prod-web')!
    const deleteBtn = Array.from(editor.querySelectorAll('.ui-button')).find(
      (b) => b.textContent?.trim() === 'Delete Connection',
    )
    expect(deleteBtn, 'Delete Connection button not found').toBeTruthy()
    ;(deleteBtn! as HTMLElement).click()

    // The confirmation is the box the person answers, mounted on document.body
    // by showConfirm. Its message and its default confirm button are what the
    // English surface had before the catalogue existed, and the localisation
    // promise is that English did not move: the e2e walk clicks the button by
    // the name "OK" and lost it to a catalogue entry that said "Delete".
    await vi.waitFor(() => {
      expect(findConfirmDialog('Delete "prod-web"?')).toBeTruthy()
    })
    const confirm = findConfirmDialog('Delete "prod-web"?')!
    expect(confirm.querySelector('.nocx-dialog__message')?.textContent).toBe('Delete "prod-web"?')
    const names = Array.from(confirm.querySelectorAll('button')).map((b) => b.textContent?.trim())
    expect(names).toContain('OK')
    expect(names).toContain('Cancel')
  })

  /**
   * Open the Delete Group dialog with the impact the backend would answer, and
   * hand back the box the person reads.
   *
   * The impact is stubbed BEFORE the click because the dialog asks for it as
   * soon as it opens.
   */
  async function openDeleteDialog(impact: GroupImpactResponse) {
    const { container, client } = mount({
      profiles: MOCK_PROFILES,
      groups: MOCK_GROUPS,
    })
    await waitForProfiles(container, 3)
    const impactSpy = vi.spyOn(client, 'groupImpact').mockResolvedValue(impact)

    const headers = container.querySelectorAll('.cm-group-header')
    const prodHeader = Array.from(headers).find((h) => groupHeadingText(h) === 'Production')
    expect(prodHeader).toBeTruthy()
    const deleteBtn = prodHeader!.querySelector('[aria-label="Delete group Production"]')
    expect(deleteBtn).toBeTruthy()
    ;(deleteBtn! as HTMLElement).click()

    await vi.waitFor(() => {
      expect(findDialogByTitleContaining(container, 'Delete Group')).toBeTruthy()
    })
    const dialog = findDialogByTitleContaining(container, 'Delete Group')!
    await vi.waitFor(() => {
      expect(dialog.querySelector('.cm-delete-impact')).toBeTruthy()
    })
    return { dialog, impactSpy }
  }

  /** The destructive button, which is the one that deletes — or refuses. */
  function deleteButton(dialog: HTMLElement): HTMLButtonElement {
    const button = Array.from(dialog.querySelectorAll('button')).find((b) =>
      ['Delete Group', 'Cannot Delete'].includes(b.textContent?.trim() ?? ''),
    )
    expect(button, 'the Delete Group button').toBeTruthy()
    return button!
  }

  it('delete states what happens to children before confirming', async () => {
    const { dialog, impactSpy } = await openDeleteDialog(IMPACT_DELETE_PROMOTE)

    expect(dialog.textContent).toContain('Production')
    // The question the person answers, with the name inside it and no space
    // before the mark, then the impact from the typed counts — never the
    // backend's `reason` (ALX-3739, ALX-3756 §2).
    const impact = dialog.querySelector('.cm-delete-impact')!
    expect(impact.textContent).toContain('Delete the group Production?')
    expect(impact.textContent).toContain('2 subgroups move to the top level.')
    expect(impact.textContent).toContain('Affected Connections')
    expect(impact.textContent).not.toContain('will be promoted to root')
    expect(deleteButton(dialog).disabled).toBe(false)
    expect(impactSpy).toHaveBeenCalled()
  })

  it('a group with no subgroups is deleted, not refused, and says only what changes', async () => {
    const { dialog } = await openDeleteDialog(IMPACT_DELETE_LEAF)

    const impact = dialog.querySelector('.cm-delete-impact')!
    // The real behaviour: nothing is nested, and nothing else changes. The
    // backend's "group has no children" is neither what happens nor English
    // the person should meet here.
    expect(impact.textContent).toContain('No subgroup moves, and no connection’s settings change.')
    expect(impact.textContent).not.toContain('group has no children')
    expect(dialog.textContent).not.toContain('Cannot Delete')
    expect(deleteButton(dialog).disabled).toBe(false)
  })

  it('a refusal sends the person to refresh, never to move things out of a group that may be gone', async () => {
    const { dialog } = await openDeleteDialog(IMPACT_DELETE_REFUSED)

    const impact = dialog.querySelector('.cm-delete-impact')!
    expect(impact.textContent).toContain(
      'Could not delete this group. Refresh the list and try again.',
    )
    // The backend's reason names an internal id in English, and the group it
    // names need not exist any more.
    expect(impact.textContent).not.toContain('not found')
    expect(impact.textContent).not.toContain('Move its connections')
    expect(deleteButton(dialog).disabled).toBe(true)
  })
})

// ── Move preview test ────────────────────────────────────────────────────

describe('profile move preview', () => {
  it('assigns a group on creation and preserves later moves (nocx-k2i8w)', async () => {
    const groups = [...MOCK_GROUPS, { id: 'group:other', name: 'Other' }]
    let records: SSHProfile[] = []
    let { container, client } = mount({ profiles: records, groups })
    client.listProfiles = vi.fn(() => Promise.resolve([...records]))
    const create = vi.spyOn(client, 'createProfile').mockImplementation((profile) => {
      const saved = { ...profile, id: `ssh:created-${records.length}` }
      records = [...records, saved]
      return Promise.resolve(saved)
    })
    vi.spyOn(client, 'updateProfile').mockImplementation((profile) => {
      records = records.map((record) => (record.id === profile.id ? profile : record))
      return Promise.resolve(profile)
    })
    const impact = vi.spyOn(client, 'moveImpact').mockResolvedValue(IMPACT_COSMETIC)
    const groupSelect = () =>
      within(container).getByRole<HTMLSelectElement>('combobox', { name: 'Group' })
    const start = async (name: string) => {
      clickButtonByText(container, '+ New connection')
      await vi.waitFor(() => expect(container.querySelector('#quick-connect-input')).toBeTruthy())
      fireEvent.input(container.querySelector('#quick-connect-input')!, {
        target: { value: 'deploy@example.com' },
      })
      clickButtonByText(container, 'Next')
      await vi.waitFor(() => expect(container.querySelector('#profile-name')).toBeTruthy())
      fireEvent.input(container.querySelector('#profile-name')!, { target: { value: name } })
    }
    await vi.waitFor(() => expect(container.textContent).toContain('Production'))
    await start('Grouped')
    fireEvent.change(groupSelect(), { target: { value: 'group:prod' } })
    expect(impact).not.toHaveBeenCalled()
    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() => expect(records).toHaveLength(1))
    expect(impact).not.toHaveBeenCalled()
    expect(create).toHaveBeenCalledTimes(1)
    expect(records[0].group).toBe('group:prod')
    expect(records[0].name).toBe('Grouped')
    expect(records[0].options.user).toBe('deploy')
    container.remove()
    ;({ container, client } = mount({ profiles: records, groups }))
    await vi.waitFor(() => expect(container.textContent).toContain('Grouped'))
    client.listProfiles = vi.fn(() => Promise.resolve([...records]))
    vi.spyOn(client, 'updateProfile').mockImplementation((profile) => {
      records = records.map((record) => (record.id === profile.id ? profile : record))
      return Promise.resolve(profile)
    })
    const savedImpact = vi.spyOn(client, 'moveImpact').mockResolvedValue(IMPACT_COSMETIC)
    await openProfileEditor(container, 'Grouped')
    expect(groupSelect().value).toBe('group:prod')
    fireEvent.change(groupSelect(), { target: { value: 'group:other' } })
    expect(savedImpact).toHaveBeenCalledWith({
      profileIds: ['ssh:created-0'],
      targetGroupId: 'group:other',
    })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(records[0].group).toBe('group:other'))
    container.remove()
    ;({ container, client } = mount({ profiles: records, groups }))
    await vi.waitFor(() => expect(container.textContent).toContain('Grouped'))
    await openProfileEditor(container, 'Grouped')
    expect(groupSelect().value).toBe('group:other')
    clickButtonByText(container, 'Cancel')
    vi.spyOn(client, 'createProfile').mockImplementation((profile) => {
      const saved = { ...profile, id: `ssh:created-${records.length}` }
      records = [...records, saved]
      return Promise.resolve(saved)
    })
    await start('Ungrouped')
    expect(groupSelect().value).toBe('')
    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() => expect(records).toHaveLength(2))
    expect(records[1].group).toBeFalsy()
  })
  it('moving a profile into a group with different defaults previews the diff', async () => {
    const { container, client } = mount({
      profiles: MOCK_PROFILES,
      groups: MOCK_GROUPS,
    })
    await waitForProfiles(container, 3)

    // Open the profile editor for prod-db (which is in the Production group)
    await openProfileEditor(container, 'prod-db')

    // The profile form should be visible
    expect(container.querySelector('.cm-form')).toBeTruthy()

    const profileDialog = findDialogByTitleContaining(container, 'prod-db')
    expect(profileDialog, 'Profile dialog not found').toBeTruthy()

    // Find the Group select: label[for="profile-group"] inside the dialog
    const groupLabel = profileDialog!.querySelector('label[for="profile-group"]')
    expect(groupLabel, 'Group label not found').toBeTruthy()
    const groupSelect = groupLabel!
      .closest('.ui-field')
      ?.querySelector('.ui-select') as HTMLSelectElement
    expect(groupSelect, 'Group select not found in profile dialog').toBeTruthy()

    // Mock moveImpact to return a result
    const moveImpactSpy = vi.spyOn(client, 'moveImpact').mockResolvedValue(IMPACT_COSMETIC)

    // Change the group to empty (ungrouped) to trigger moveImpact
    fireEvent.change(groupSelect, { target: { value: '' } })

    // Wait for the move impact preview to appear (reuses renderImpactSummary)
    await vi.waitFor(() => {
      const count = container.querySelector('.cm-impact-count')
      expect(count).toBeTruthy()
      expect(count!.textContent).toContain('Affects')
    })

    expect(moveImpactSpy).toHaveBeenCalledWith({
      profileIds: ['ssh:p2'],
      targetGroupId: '',
    })
  })
})

// ── Vault prompt cancellation abandons the save ─────────────────────────
// Minting the secret and saving the profile are two steps, and cancelling
// the vault prompt must abandon the operation the user started — no profile
// created, nothing stored, editor open with their input intact.

function sealedVaultClient() {
  const status = vi.fn().mockResolvedValue({
    state: 'sealed',
    hasPassphrase: false,
    autoSealMinutes: 0,
    providers: [],
    defaultProvider: null,
  })
  const unseal = vi.fn().mockResolvedValue({})
  const setup = vi.fn().mockResolvedValue({})
  const seal = vi.fn().mockResolvedValue({})
  const changePassphrase = vi.fn().mockResolvedValue({})
  const regenerateRecovery = vi.fn().mockResolvedValue({ recoveryCode: 'X' })
  const setDefaultProvider = vi.fn().mockResolvedValue({})
  const setAutoSeal = vi.fn().mockResolvedValue({})
  const activity = vi.fn().mockResolvedValue({})
  const inventory = vi.fn().mockResolvedValue({ entries: [] })
  const vaultClient = {
    status,
    unseal,
    setup,
    seal,
    changePassphrase,
    regenerateRecovery,
    setDefaultProvider,
    setAutoSeal,
    activity,
    inventory,
  } as unknown as VaultClient
  const vaultController = createVaultState(vaultClient)
  return { vaultClient, vaultController }
}

function clickButtonByText(container: HTMLElement, text: string, scope?: ParentNode): HTMLElement {
  const root = scope ?? container
  const btn = Array.from(root.querySelectorAll('.ui-button')).find(
    (b) => b.textContent?.trim() === text,
  )
  expect(btn, `button "${text}" not found`).toBeTruthy()
  ;(btn! as HTMLElement).click()
  return btn! as HTMLElement
}

describe('vault prompt cancellation', () => {
  it('cancel on the unlock prompt abandons the connection save', async () => {
    const { vaultClient, vaultController } = sealedVaultClient()
    await vaultController.refresh()
    const { container, client } = mount({ profiles: [], vaultController, vaultClient })

    const createProfileSpy = vi.spyOn(client, 'createProfile')
    const savePasswordSpy = vi
      .spyOn(client, 'savePassword')
      .mockRejectedValue(new RpcError('vault error', -32000, { reason: 'vault-sealed' }))

    await waitForProfiles(container, 0)

    // + New connection → quick-connect → full form
    clickButtonByText(container, '+ New connection')
    await vi.waitFor(() => expect(container.querySelector('#quick-connect-input')).toBeTruthy())
    fireEvent.input(container.querySelector('#quick-connect-input')!, {
      target: { value: 'web.example.com' },
    })
    clickButtonByText(container, 'Next')
    await vi.waitFor(() => expect(container.querySelector('#profile-host')).toBeTruthy())

    // Authentication → Password → set a password
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    await storePassword(container, 'hunter2')

    // The mint is attempted at the action moment — the vault asks to unlock
    // before any profile is created.
    await vi.waitFor(() => {
      expect(savePasswordSpy).toHaveBeenCalled()
      expect(container.querySelector('.ui-prompt[data-placement="top-sheet"]')).toBeTruthy()
    })

    // Cancel the unlock prompt
    const prompt = container.querySelector('.ui-prompt')!
    clickButtonByText(container, 'Cancel', prompt)

    // The whole save is abandoned: no profile created, nothing stored, editor
    // still open.
    expect(createProfileSpy).not.toHaveBeenCalled()
    await vi.waitFor(() => {
      expect(container.querySelector('.ui-prompt')).toBeNull()
    })
    expect(container.querySelector('#profile-host')).toBeTruthy()
  })

  it('cancel on the unlock prompt abandons the group save', async () => {
    const { vaultClient, vaultController } = sealedVaultClient()
    await vaultController.refresh()
    const { container, client } = mount({
      profiles: MOCK_PROFILES,
      groups: MOCK_GROUPS,
      vaultController,
      vaultClient,
    })

    const createGroupSpy = vi.spyOn(client, 'createGroup')
    const groupApplySpy = vi.spyOn(client, 'groupApply')
    const saveKeyMaterialSpy = vi
      .spyOn(client, 'saveKeyMaterial')
      .mockRejectedValue(new RpcError('vault error', -32000, { reason: 'vault-sealed' }))

    await waitForProfiles(container, 3)
    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')
    clickSegmentedOption(container, 'Public Key')
    clickSegmentedOption(container, 'Paste key')
    await vi.waitFor(() => expect(container.querySelector('#group-default-key-text')).toBeTruthy())
    fireEvent.input(container.querySelector('#group-default-key-text')!, {
      target: { value: '-----BEGIN PRIVATE KEY-----\nkey\n-----END PRIVATE KEY-----' },
    })

    const groupEditor = findDialogByTitle(container, 'Edit Group: Production')!
    clickButtonByText(container, 'Save Group', groupEditor)
    await vi.waitFor(() => {
      expect(saveKeyMaterialSpy).toHaveBeenCalled()
      expect(container.querySelector('.ui-prompt[data-placement="top-sheet"]')).toBeTruthy()
    })

    const prompt = container.querySelector('.ui-prompt')!
    clickButtonByText(container, 'Cancel', prompt)

    expect(createGroupSpy).not.toHaveBeenCalled()
    expect(groupApplySpy).not.toHaveBeenCalled()
    await vi.waitFor(() => {
      expect(container.querySelector('.ui-prompt')).toBeNull()
    })
    expect(findDialogByTitle(container, 'Edit Group: Production')).toBeTruthy()
  })
})

// ── The caret stays where the user put it ────────────────────────────────
// Reported from the running app and reproduced in a browser before it was
// fixed: after one character `document.activeElement` was `<body>` and the
// next keystroke went nowhere. The cause is Solid, not the kit — a render
// helper called from a JSX position that reads its draft signal synchronously
// becomes one computation over the whole form, so every keystroke rebuilds the
// DOM and replaces the very input being typed into. These tests assert the
// symptom a user feels rather than the mechanism, so they survive a rewrite of
// how the form is assembled.

describe('typing does not steal the caret', () => {
  it('keeps focus in the connection editor Host field across keystrokes', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')

    const host = container.querySelector('#profile-host') as HTMLInputElement
    host.focus()
    expect(document.activeElement).toBe(host)

    fireEvent.input(host, { target: { value: 'exampl' } })
    expect(document.activeElement).toBe(container.querySelector('#profile-host'))

    fireEvent.input(container.querySelector('#profile-host')!, { target: { value: 'example' } })
    expect(document.activeElement).toBe(container.querySelector('#profile-host'))
    expect((container.querySelector('#profile-host') as HTMLInputElement).value).toBe('example')
  })

  it('keeps focus in the group editor User field across keystrokes', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)
    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')

    const user = await vi.waitFor(() => {
      const el = container.querySelector<HTMLInputElement>('#group-default-auth-user')
      expect(el).toBeTruthy()
      return el!
    })
    user.focus()
    expect(document.activeElement).toBe(user)

    fireEvent.input(user, { target: { value: 'ro' } })
    expect(document.activeElement).toBe(container.querySelector('#group-default-auth-user'))

    fireEvent.input(container.querySelector('#group-default-auth-user')!, {
      target: { value: 'roo' },
    })
    expect(document.activeElement).toBe(container.querySelector('#group-default-auth-user'))
  })
})

// ── Validation reports a wrong answer while it is still on screen ────────
// "Почему мы сразу не показываем, что нам что-то не нравится?" — a host with
// characters a host cannot contain looked accepted until Create was pressed.
// Being unanswered still waits; being wrong does not.

describe('eager validation', () => {
  it('shows the host message while typing, with no blur and no submit', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')

    const host = container.querySelector('#profile-host') as HTMLInputElement
    fireEvent.input(host, { target: { value: 'фывфы' } })

    await vi.waitFor(() => {
      expect(container.textContent).toContain('Host contains characters that are not valid')
    })
  })

  it('says nothing about an empty field until it is left or submitted', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')

    const host = container.querySelector('#profile-host') as HTMLInputElement
    fireEvent.input(host, { target: { value: '' } })
    expect(container.textContent).not.toContain('Host is required')

    fireEvent.blur(host)
    await vi.waitFor(() => {
      expect(container.textContent).toContain('Host is required')
    })
  })
})

// ── A generated name says what the secret is ─────────────────────────────
// Reported from the running app: a connection with an encrypted key stores
// the key and its passphrase, and the Secrets page showed two rows both
// called `root@192.0.2.57`. The kind badge tells them apart in the list;
// the name has to tell them apart everywhere else, starting with any picker
// that chooses between them.

describe('generated secret names', () => {
  it('names a key and its passphrase differently for one login', async () => {
    const { container, client } = mount({ profiles: [] })
    const saveKeyMat = vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:key-named',
      fingerprint: 'SHA256:zz',
      passphraseWanted: true,
    })
    const savePassphrase = vi
      .spyOn(client, 'saveKeyPassphrase')
      .mockResolvedValue({ row: 'secrow:pass-named' })
    const createProfileSpy = vi
      .spyOn(client, 'createProfile')
      .mockImplementation((p) => Promise.resolve({ ...p, id: 'ssh:named' }))

    await waitForProfiles(container, 0)
    clickButtonByText(container, '+ New connection')
    await vi.waitFor(() => expect(container.querySelector('#quick-connect-input')).toBeTruthy())
    fireEvent.input(container.querySelector('#quick-connect-input')!, {
      target: { value: 'root@box.example.com' },
    })
    clickButtonByText(container, 'Next')
    await vi.waitFor(() => expect(container.querySelector('#profile-host')).toBeTruthy())

    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Public Key')
    clickSegmentedOption(container, 'Paste key')
    await vi.waitFor(() => expect(container.querySelector('#profile-key-text')).toBeTruthy())
    fireEvent.input(container.querySelector('#profile-key-text')!, {
      target: { value: '-----BEGIN PRIVATE KEY-----\nx\n-----END PRIVATE KEY-----' },
    })

    const editor = findDialogByTitleContaining(container, 'New Connection')!
    clickButtonByText(container, 'Create Connection', editor)

    // The key is named for what it is…
    await vi.waitFor(() => {
      expect(saveKeyMat).toHaveBeenCalledWith(
        expect.stringContaining('BEGIN PRIVATE KEY'),
        'Key for root@box.example.com',
      )
    })

    // …and the passphrase prompt, which is asked about the KEY, stores its
    // own secret under its own name rather than repeating the key's.
    const prompt = await vi.waitFor(() => {
      const p = container.querySelector('.ui-prompt')
      expect(p).toBeTruthy()
      return p!
    })
    expect(prompt.textContent).toContain('root@box.example.com')
    fireEvent.input(container.querySelector('#key-passphrase')!, { target: { value: 'letmein' } })
    clickButtonByText(container, 'Save passphrase', prompt)

    await vi.waitFor(() => {
      expect(savePassphrase).toHaveBeenCalledWith(
        'secrow:key-named',
        'letmein',
        'Passphrase for root@box.example.com',
      )
    })
    // And both minted rows are bound on the profile that is created.
    await vi.waitFor(() => {
      expect(createProfileSpy).toHaveBeenCalled()
    })
    const created = createProfileSpy.mock.calls[0][0]
    expect(created.options.keySecret).toBe('secrow:key-named')
    expect(created.options.keyPassphraseSecret).toBe('secrow:pass-named')
  })
})

// ── Stored forwards editor (spec §8, D5) ─────────────────────────────────

describe('stored forwards editor', () => {
  it('adds, edits and removes rows, and what is saved comes back on the patch', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Forwards')

    // The control exists and is enabled from the state a user starts in: no
    // rows, but the add affordance is there.
    const addBtn = await vi.waitFor(() => {
      const btn = Array.from(container.querySelectorAll('.ui-button')).find(
        (b) => b.textContent?.trim() === 'Add forward',
      )
      expect(btn, 'Add forward button not found').toBeTruthy()
      return btn as HTMLElement
    })
    addBtn.click()

    // One editable row with the direction, bind host, bind port and
    // destination fields.
    await vi.waitFor(() => {
      expect(container.querySelectorAll('.ui-row-list__row').length).toBe(1)
    })
    const destination = container.querySelector('#forward-0-destination') as HTMLInputElement
    expect(destination, 'destination field not found').toBeTruthy()
    expect(container.querySelector('#forward-0-bindport'), 'bind port field not found').toBeTruthy()
    expect(container.querySelector('#forward-0-bindhost'), 'bind host field not found').toBeTruthy()

    fireEvent.input(destination, { target: { value: 'db.internal:5432' } })
    // Re-query after the sibling edit: the destination keystroke re-renders
    // the row, and a reference captured before it can be detached.
    const bindPort = container.querySelector('#forward-0-bindport') as HTMLInputElement
    fireEvent.input(bindPort, { target: { value: '8080' } })

    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    // A second row, then remove the fresh one — the per-row remove works
    // and the edited row survives.
    addBtn.click()
    await vi.waitFor(() => {
      expect(container.querySelectorAll('.ui-row-list__row').length).toBe(2)
    })
    const remove = Array.from(container.querySelectorAll('.ui-icon-button')).find(
      (b) => b.getAttribute('aria-label') === 'Remove forward 2',
    ) as HTMLElement
    expect(remove, 'Remove forward 2 button not found').toBeTruthy()
    remove.click()
    await vi.waitFor(() => {
      expect(container.querySelectorAll('.ui-row-list__row').length).toBe(1)
    })

    clickButtonByText(container, 'Save Connection', dialog)

    // The saved list is the surviving row, whole — this is what the backend
    // stores, and the backend tests prove it comes back from storage.
    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalled()
    })
    const params = patchSpy.mock.calls[0][0] as { set?: Record<string, unknown> }
    expect(params.set?.['options.forwards']).toEqual([
      { direction: 'local', bindHost: '', bindPort: 8080, destination: 'db.internal:5432' },
    ])
  })

  it('renders stored forwards as editable rows when the profile carries them', async () => {
    const withForwards: SSHProfile = {
      ...MOCK_PROFILES[0],
      options: {
        ...MOCK_PROFILES[0].options,
        forwards: [
          { direction: 'local', bindHost: '', bindPort: 8080, destination: 'db.internal:5432' },
        ],
      },
    }
    const { container } = mount({ profiles: [withForwards] })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Forwards')

    await vi.waitFor(() => {
      expect(container.querySelectorAll('.ui-row-list__row').length).toBe(1)
    })
    const destination = container.querySelector('#forward-0-destination') as HTMLInputElement
    const bindPort = container.querySelector('#forward-0-bindport') as HTMLInputElement
    expect(destination.value).toBe('db.internal:5432')
    expect(bindPort.value).toBe('8080')
  })

  it('a row without a destination blocks save and says why', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Forwards')

    const addBtn = await vi.waitFor(() => {
      const btn = Array.from(container.querySelectorAll('.ui-button')).find(
        (b) => b.textContent?.trim() === 'Add forward',
      )
      expect(btn).toBeTruthy()
      return btn as HTMLElement
    })
    addBtn.click()
    await vi.waitFor(() => {
      expect(container.querySelectorAll('.ui-row-list__row').length).toBe(1)
    })

    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    clickButtonByText(container, 'Save Connection', dialog)

    // The editor surfaces the row error through the kit — `.ui-field-error`
    // at the foot of the list — and nothing is persisted.
    await vi.waitFor(() => {
      const listError = container.querySelector('.ui-row-list .ui-field-error')
      expect(listError, 'no kit ui-field-error at the foot of the forwards list').toBeTruthy()
      expect(listError!.textContent).toContain('destination is required')
    })
    expect(patchSpy).not.toHaveBeenCalled()
    expect(findDialogByTitleContaining(container, 'prod-web')).toBeTruthy()
  })
})

// ── portDiscovery (spec D3) ──────────────────────────────────────────────

describe('portDiscovery', () => {
  it('saves an explicit choice on the profile through the patch route', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Advanced')

    const label = container.querySelector('label[for="port-discovery"]')
    expect(label, 'Port discovery field not found').toBeTruthy()
    const select = label!.closest('.ui-field')?.querySelector('.ui-select') as HTMLSelectElement
    fireEvent.change(select, { target: { value: 'off' } })

    const patchSpy = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
    const dialog = findDialogByTitleContaining(container, 'prod-web')!
    clickButtonByText(container, 'Save Connection', dialog)

    await vi.waitFor(() => {
      expect(patchSpy).toHaveBeenCalled()
    })
    const params = patchSpy.mock.calls[0][0] as { set?: Record<string, unknown> }
    expect(params.set?.['options.portDiscovery']).toBe('off')
  })

  it('the group defaults editor offers portDiscovery as an inheritable default', async () => {
    const { container, client } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)
    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Advanced')

    const label = container.querySelector('label[for="group-default-portDiscovery"]')
    const select = label!.closest('.ui-field')?.querySelector('.ui-select') as HTMLSelectElement
    expect(select, 'Group port discovery select not found').toBeTruthy()
    fireEvent.change(select, { target: { value: 'ask' } })

    const applySpy = vi.spyOn(client, 'groupApply')
    const dialog = findDialogByTitle(container, 'Edit Group: Production')!
    clickButtonByText(container, 'Save Group', dialog)

    await vi.waitFor(() => {
      expect(applySpy).toHaveBeenCalled()
    })
    const sent = applySpy.mock.calls[0][0]
    expect(sent[0].defaults?.['portDiscovery']).toBe('ask')
  })
})

// ── the host's integration method (ADR-727g63tr decision 1) ──────────────
//
// The method belongs to the MACHINE, keyed by its host-key fingerprint, so the
// editor reads and writes the host record through the backend and the saved
// connection carries no copy. The mockup's frames 1–5 are this field's five
// states, and each test drives one through the surface a person reaches: the
// Advanced section and Save Connection.

/** Delay vault permission, not the RPC result: releasing a mint must visibly
 * reach savePassword before a test checks another opening's state. */
function delayedPasswordVault() {
  const pending: (() => void)[] = []
  const controller = {
    status: () => null,
    showUnlock: () => false,
    saveSecretWithVault: (run: () => Promise<void>, reason?: string) => {
      if (reason !== 'save this password') return run()
      return new Promise<void>((resolve) => {
        pending.push(resolve)
      }).then(run)
    },
  } as unknown as VaultController
  return { controller, pending }
}

it('T8: A’s late mint cannot clear B’s Save barrier', async () => {
  const { controller, pending } = delayedPasswordVault()
  const { container, client } = mount({
    profiles: MOCK_PROFILES.slice(0, 2),
    vaultController: controller,
  })
  const savePassword = vi.spyOn(client, 'savePassword').mockImplementation((password) => {
    if (password === 'B password') expect(update).not.toHaveBeenCalled()
    return Promise.resolve({ row: password === 'A password' ? 'secrow:A' : 'secrow:B' })
  })
  vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
  const update = vi.spyOn(client, 'updateProfile').mockResolvedValue(MOCK_PROFILES[1])
  await waitForProfiles(container, 2)
  const mint = async (profile: string, value: string) => {
    await openProfileEditor(container, profile)
    selectProfileSection(container, 'Authentication')
    clickSegmentedOption(container, 'Password')
    await storePassword(container, value)
  }
  await mint('prod-web', 'A password')
  await vi.waitFor(() => expect(pending).toHaveLength(1))
  clickButtonByText(container, 'Cancel')
  await mint('prod-db', 'B password')
  await vi.waitFor(() => expect(pending).toHaveLength(2))
  selectProfileSection(container, 'General')
  fireEvent.input(container.querySelector('#profile-name')!, { target: { value: 'B draft' } })
  pending[0]()
  await vi.waitFor(() =>
    expect(savePassword).toHaveBeenCalledWith('A password', expect.any(String)),
  )
  clickButtonByText(container, 'Save Connection')
  await vi.waitFor(() => expect(update).not.toHaveBeenCalled())
  pending[1]()
  await vi.waitFor(() =>
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        id: 'ssh:p2',
        name: 'B draft',
        options: expect.objectContaining({ passwordSecret: 'secrow:B' }) as SSHProfile['options'],
      }),
    ),
  )
})

it('T7: a generator continuation from A cannot close or settle B’s generator', async () => {
  const { controller, pending } = delayedPasswordVault()
  const { container, client } = mount({
    profiles: MOCK_PROFILES.slice(0, 2),
    vaultController: controller,
  })
  const savePassword = vi
    .spyOn(client, 'savePassword')
    .mockImplementation((password) =>
      Promise.resolve({ row: password === 'A password' ? 'secrow:A' : 'secrow:B' }),
    )
  vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
  await waitForProfiles(container, 2)
  await openProfileEditor(container, 'prod-web')
  selectProfileSection(container, 'Authentication')
  clickSegmentedOption(container, 'Password')
  pressLock(passwordField(container))
  await takePanelRow('Add a secret…')
  await vi.waitFor(() => expect(container.querySelector('#password-value')).toBeTruthy())
  fireEvent.input(container.querySelector('#password-value')!, { target: { value: 'A password' } })
  clickButtonByText(container, 'OK')
  await vi.waitFor(() => expect(pending).toHaveLength(1))
  clickButtonByText(container, 'Cancel')
  await openProfileEditor(container, 'prod-db')
  selectProfileSection(container, 'Authentication')
  clickSegmentedOption(container, 'Password')
  pressLock(passwordField(container))
  await takePanelRow('Add a secret…')
  await vi.waitFor(() => expect(container.querySelector('#password-value')).toBeTruthy())
  fireEvent.input(container.querySelector('#password-value')!, { target: { value: 'B password' } })
  pending[0]()
  await vi.waitFor(() =>
    expect(savePassword).toHaveBeenCalledWith('A password', expect.any(String)),
  )
  expect(container.querySelector('#password-value')).toBeTruthy()
  expect(passwordField(container).value).not.toBe('{{secret:secrow:A}}')
  clickButtonByText(container, 'OK')
  await vi.waitFor(() => expect(pending).toHaveLength(2))
  pending[1]()
  await vi.waitFor(() => expect(passwordField(container).value).toBe('{{secret:secrow:B}}'))
})

describe('the host integration method', () => {
  /** The field's subtree, addressed the way its label addresses the control. */
  async function openAdvanced(container: HTMLElement) {
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Advanced')
  }

  const CHANGE_HINT =
    'Applies when you save. New tabs to this machine open with it; a shell already open keeps its method until you reopen it.'
  const AUTO_LABEL = 'Auto — nocx chooses at connect'
  const AUTO_HINT =
    "nocx chooses the integration method when you connect. It asks only if this machine has no recorded answer. If the machine has already allowed the helper, it continues to use it without asking again. Auto clears only the saved method, not the machine's permission."
  const UNKNOWN_HOST_DESC = 'Connect to this machine before changing its integration method here.'
  const RU_AUTO_LABEL = 'Авто — nocx выбирает при подключении'
  const RU_AUTO_HINT =
    'nocx выбирает метод интеграции при подключении. Он спрашивает, только если для этой машины ещё нет сохранённого ответа. Если машина уже разрешила хелпер, он продолжит работать без повторного вопроса. Авто сбрасывает только сохранённый метод, но не разрешение машины.'
  const RU_UNKNOWN_HOST_DESC =
    'Подключитесь к этой машине, прежде чем менять её метод интеграции здесь.'
  const DIALOG_TITLE = 'Edit Connection: prod-web'

  it('opens a saved connection on Advanced → Integration method when the helper axis asks', async () => {
    const { container } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
      editProfileRequest: { id: 'ssh:p1', seq: 1 },
    })
    await waitForProfiles(container, 1)
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain(DIALOG_TITLE)
    })
    const field = container.querySelector<HTMLElement>('#profile-integration-method')
    expect(field).not.toBeNull()
    await vi.waitFor(() => expect(field?.closest('[hidden]')).toBeNull())
    await vi.waitFor(() => expect(document.activeElement).toBe(field))
  })

  it('T1: a delayed profile patch cannot invalidate B’s pending host read', async () => {
    const { container, client, hostMode, setHostMode } = mount({
      profiles: MOCK_PROFILES.slice(0, 2),
    })
    let resolvePatch!: (value: EffectiveProfileDTO) => void
    const patch = vi.spyOn(client, 'patchProfile').mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvePatch = resolve
        }),
    )
    const reads = new Map<
      string,
      Array<(value: { profileId: string; mode: 'raw' | 'script'; hostKnown: boolean }) => void>
    >()
    hostMode.mockImplementation(
      (id) =>
        new Promise((resolve) => {
          const pending = reads.get(id) ?? []
          pending.push(resolve)
          reads.set(id, pending)
        }),
    )
    await waitForProfiles(container, 2)
    await openAdvanced(container)
    await vi.waitFor(() => expect(reads.get('ssh:p1')).toHaveLength(1))
    reads.get('ssh:p1')![0]({ profileId: 'ssh:p1', mode: 'raw', hostKnown: true })
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))
    fireEvent.change(methodField(container).select, { target: { value: 'script' } })
    selectProfileSection(container, 'General')
    fireEvent.input(container.querySelector('#profile-keepalive-interval')!, {
      target: { value: '5000' },
    })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(patch).toHaveBeenCalled())
    clickButtonByText(container, 'Cancel')
    await openProfileEditor(container, 'prod-db')
    selectProfileSection(container, 'Advanced')
    await vi.waitFor(() => expect(reads.get('ssh:p2')).toHaveLength(1))
    resolvePatch(MOCK_EFFECTIVE_CRED)
    await vi.waitFor(() => expect(setHostMode).toHaveBeenCalledWith('ssh:p1', 'script'))
    reads.get('ssh:p2')![0]({ profileId: 'ssh:p2', mode: 'script', hostKnown: true })
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('script'))
    expect(methodField(container).select.disabled).toBe(false)
  })

  it('T2: reopening A during its delayed profile patch keeps the latest host read live', async () => {
    const { container, client, hostMode, setHostMode } = mount({
      profiles: MOCK_PROFILES.slice(0, 2),
    })
    let resolvePatch!: (value: EffectiveProfileDTO) => void
    const patch = vi.spyOn(client, 'patchProfile').mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvePatch = resolve
        }),
    )
    const reads = new Map<
      string,
      Array<(value: { profileId: string; mode: 'raw' | 'script'; hostKnown: boolean }) => void>
    >()
    hostMode.mockImplementation(
      (id) =>
        new Promise((resolve) => {
          const pending = reads.get(id) ?? []
          pending.push(resolve)
          reads.set(id, pending)
        }),
    )
    await waitForProfiles(container, 2)
    await openAdvanced(container)
    await vi.waitFor(() => expect(reads.get('ssh:p1')).toHaveLength(1))
    reads.get('ssh:p1')![0]({ profileId: 'ssh:p1', mode: 'raw', hostKnown: true })
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))
    fireEvent.change(methodField(container).select, { target: { value: 'script' } })
    fireEvent.input(container.querySelector('#profile-keepalive-interval')!, {
      target: { value: '5000' },
    })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(patch).toHaveBeenCalled())
    clickButtonByText(container, 'Cancel')
    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'Advanced')
    await vi.waitFor(() => expect(reads.get('ssh:p1')).toHaveLength(2))
    const currentRead = reads.get('ssh:p1')![1]
    resolvePatch(MOCK_EFFECTIVE_CRED)
    await vi.waitFor(() => expect(setHostMode).toHaveBeenCalledWith('ssh:p1', 'script'))
    currentRead({ profileId: 'ssh:p1', mode: 'script', hostKnown: true })
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('script'))
    expect(methodField(container).select.disabled).toBe(false)
  })

  it('T5: delayed host-method refusal reports A without changing B’s field, section or focus', async () => {
    const { container, client, hostMode, setHostMode } = mount({
      profiles: MOCK_PROFILES.slice(0, 2),
    })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'raw', hostKnown: true })
    let resolvePatch!: (value: EffectiveProfileDTO) => void
    const patch = vi.spyOn(client, 'patchProfile').mockImplementation(
      () =>
        new Promise((resolve) => {
          resolvePatch = resolve
        }),
    )
    let rejectWrite!: (reason: unknown) => void
    setHostMode.mockImplementation(
      () =>
        new Promise((_resolve, reject) => {
          rejectWrite = reject
        }),
    )
    const errors = vi.spyOn(log, 'error').mockImplementation(() => {})
    await waitForProfiles(container, 2)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))
    fireEvent.change(methodField(container).select, { target: { value: 'script' } })
    selectProfileSection(container, 'General')
    fireEvent.input(container.querySelector('#profile-keepalive-interval')!, {
      target: { value: '5000' },
    })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(patch).toHaveBeenCalled())
    resolvePatch(MOCK_EFFECTIVE_CRED)
    await vi.waitFor(() => expect(setHostMode).toHaveBeenCalledWith('ssh:p1', 'script'))
    clickButtonByText(container, 'Cancel')
    await openProfileEditor(container, 'prod-db')
    selectProfileSection(container, 'General')
    const focus = container.querySelector('#profile-name') as HTMLInputElement
    focus.focus()
    rejectWrite(new RpcError('settings store is read-only', -32603))
    await vi.waitFor(() =>
      expect(errors).toHaveBeenCalledWith(
        'Could not save the host integration method',
        expect.objectContaining({ profileId: 'ssh:p1' }),
      ),
    )
    expect(
      toasts().some(
        (toast) => toast.message.includes('web.example.com') && toast.message.includes('was not'),
      ),
    ).toBe(true)
    expect(findDialogByTitleContaining(container, 'prod-db')).toBeTruthy()
    expect(findDialogByTitleContaining(container, 'prod-db')).toBeTruthy()
    expect(methodField(container).error).toBeUndefined()
    expect(
      container
        .querySelector('#profile-name')
        ?.closest('[role="tabpanel"]')
        ?.getAttribute('hidden'),
    ).not.toBe('true')
    expect(document.activeElement).toBe(focus)
  })

  it('frame 1: writes the chosen method when Save Connection is pressed, and not before', async () => {
    const { container, client, hostMode, setHostMode } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
    })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'raw', hostKnown: true })
    const patch = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
    await waitForProfiles(container, 1)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))

    fireEvent.change(methodField(container).select, { target: { value: 'script' } })
    expect(setHostMode, 'a selection must not write the host record').not.toHaveBeenCalled()

    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(setHostMode).toHaveBeenCalledWith('ssh:p1', 'script'))
    expect(patch, 'the host method must not ride the profile patch').not.toHaveBeenCalled()
    await vi.waitFor(() => expect(findDialogByTitle(container, DIALOG_TITLE)).toBeNull())
  })

  it('frame 1: writes Auto as a removal of the host record', async () => {
    const { container, hostMode, setHostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'raw', hostKnown: true })
    await waitForProfiles(container, 1)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))

    fireEvent.change(methodField(container).select, { target: { value: 'auto' } })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(setHostMode).toHaveBeenCalledWith('ssh:p1', 'auto'))
  })

  // B2 of ALX-195 (ALX-204): the Auto option and its explanation describe a
  // POLICY. The editor never reads or implies this machine's permission.
  it('B2: a known stored Auto shows the policy explanation even without a change', async () => {
    const { container, hostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'auto', hostKnown: true })
    await waitForProfiles(container, 1)
    await openAdvanced(container)

    await vi.waitFor(() => expect(methodField(container).select.value).toBe('auto'))
    expect(methodField(container).select.disabled).toBe(false)
    expect(methodField(container).select.selectedOptions[0].text).toBe(AUTO_LABEL)
    expect(hintTexts(container)).toContain(AUTO_HINT)
    expect(container.textContent).not.toContain(CHANGE_HINT)
  })

  it('B2: choosing Auto over a stored Script adds the policy explanation and the change hint', async () => {
    const { container, hostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'script', hostKnown: true })
    await waitForProfiles(container, 1)
    await openAdvanced(container)

    await vi.waitFor(() => expect(methodField(container).select.value).toBe('script'))
    expect(hintTexts(container)).not.toContain(AUTO_HINT)
    fireEvent.change(methodField(container).select, { target: { value: 'auto' } })
    expect(hintTexts(container)).toContain(AUTO_HINT)
    expect(container.textContent).toContain(CHANGE_HINT)
  })

  it('B2: choosing Auto over Helper replaces the helper hint with the policy explanation', async () => {
    const HELPER_HINT = 'The helper is a binary nocx deploys on the destination.'
    const { container, hostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'helper', hostKnown: true })
    await waitForProfiles(container, 1)
    await openAdvanced(container)

    await vi.waitFor(() => expect(methodField(container).select.value).toBe('helper'))
    expect(hintTexts(container)).not.toContain(AUTO_HINT)
    expect(container.textContent).toContain(HELPER_HINT)
    fireEvent.change(methodField(container).select, { target: { value: 'auto' } })
    expect(hintTexts(container)).toContain(AUTO_HINT)
    expect(container.textContent).not.toContain(HELPER_HINT)
  })

  it('B2 ru: the known Auto option and explanation come from the Russian catalogue', async () => {
    const { container, hostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'auto', hostKnown: true })
    await waitForProfiles(container, 1)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('auto'))

    setActiveLocale('ru')
    expect(methodField(container).select.selectedOptions[0].text).toBe(RU_AUTO_LABEL)
    const options = methodField(container).select.options
    for (const [value, name] of Object.entries({
      raw: 'Raw',
      script: 'Скрипты',
      helper: 'Хелпер',
    })) {
      expect(Array.from(options).find((option) => option.value === value)?.text).toMatch(
        new RegExp(`^${name} — `),
      )
    }
    expect(hintTexts(container)).toContain(RU_AUTO_HINT)
  })

  it('B2 ru: an unknown host explanation comes from the Russian catalogue', async () => {
    const { container, hostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'auto', hostKnown: false })
    await waitForProfiles(container, 1)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).description).toBe(UNKNOWN_HOST_DESC))

    setActiveLocale('ru')
    expect(methodField(container).description).toBe(RU_UNKNOWN_HOST_DESC)
    expect(hintTexts(container)).not.toContain(RU_AUTO_HINT)
  })

  it('frame 2: a host nocx has never connected to shows Auto, disabled, and says when it becomes settable', async () => {
    const { container, hostMode, setHostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'auto', hostKnown: false })
    await waitForProfiles(container, 1)
    await openAdvanced(container)

    await vi.waitFor(() => expect(methodField(container).description).toBe(UNKNOWN_HOST_DESC))
    const { select } = methodField(container)
    expect(select.disabled, 'there is no fingerprint to write an answer under').toBe(true)
    expect(select.value, 'the effective value is shown, not hidden').toBe('auto')
    expect(hintTexts(container), 'a disabled field has no policy explanation').not.toContain(
      AUTO_HINT,
    )

    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(findDialogByTitle(container, DIALOG_TITLE)).toBeNull())
    expect(setHostMode).not.toHaveBeenCalled()
  })

  it('frame 2: a connection that has never been saved shows the same disabled field', async () => {
    const { container, hostMode } = mount({ profiles: [] })
    await waitForProfiles(container, 0)
    clickButtonByText(container, '+ New connection')
    await vi.waitFor(() => expect(container.querySelector('#quick-connect-input')).toBeTruthy())
    fireEvent.input(container.querySelector('#quick-connect-input')!, {
      target: { value: 'web.example.com' },
    })
    clickButtonByText(container, 'Next')
    await vi.waitFor(() => expect(container.querySelector('#profile-host')).toBeTruthy())
    selectProfileSection(container, 'Advanced')

    const { select, description } = methodField(container)
    expect(select.disabled).toBe(true)
    expect(select.value).toBe('auto')
    expect(description).toBe(UNKNOWN_HOST_DESC)
    expect(hintTexts(container)).not.toContain(AUTO_HINT)
    expect(hostMode, 'a draft names no connection to ask about').not.toHaveBeenCalled()
  })

  it('frame 2b: an edited address says to save before the new address resolves', async () => {
    const { container, client, hostMode, setHostMode } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
    })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'raw', hostKnown: true })
    const [prodWeb] = MOCK_PROFILES
    const update = vi.spyOn(client, 'updateProfile').mockResolvedValue({
      ...prodWeb,
      options: { ...prodWeb.options, host: 'other.example.com' },
    })
    await waitForProfiles(container, 1)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))

    selectProfileSection(container, 'General')
    fireEvent.input(container.querySelector('#profile-host')!, {
      target: { value: 'other.example.com' },
    })
    selectProfileSection(container, 'Advanced')

    await vi.waitFor(() => expect(methodField(container).select.disabled).toBe(true))
    expect(methodField(container).select.value).toBe('auto')
    expect(methodField(container).description).toBe(
      'Save the connection to see the method for the new address.',
    )

    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(update).toHaveBeenCalled())
    expect(
      setHostMode,
      'the field is for the address the connection had saved',
    ).not.toHaveBeenCalled()
  })

  it('frame 3: shows Loading… while the host lookup is running', async () => {
    const { container, hostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockImplementation(() => new Promise(() => {}))
    await waitForProfiles(container, 1)
    await openAdvanced(container)

    await vi.waitFor(() => expect(methodField(container).select.disabled).toBe(true))
    expect(methodField(container).select.value).toBe('')
    expect(methodField(container).select.textContent).toContain('Loading…')
  })

  it('frame 3: a failed read disables the field, gives the reason and offers Retry, which re-reads only', async () => {
    const { container, hostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockRejectedValueOnce(new RpcError('settings store is locked', -32603))
    await waitForProfiles(container, 1)
    await openAdvanced(container)

    await vi.waitFor(() =>
      expect(methodField(container).error).toBe(
        "Could not read this machine's method: settings store is locked",
      ),
    )
    const failed = methodField(container)
    expect(failed.select.disabled, 'a default is never shown as if read').toBe(true)
    expect(failed.select.value).toBe('auto')
    expect(failed.select.getAttribute('aria-invalid')).toBe('true')

    hostMode.mockResolvedValueOnce({ profileId: 'ssh:p1', mode: 'raw', hostKnown: true })
    clickButtonByText(container, 'Retry')
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))
    expect(hostMode).toHaveBeenCalledTimes(2)
    expect(methodField(container).error).toBeUndefined()
    expect(methodField(container).select.disabled).toBe(false)
  })

  it('frame 3: saving the rest does not write a field whose value could not be read', async () => {
    const { container, client, hostMode, setHostMode } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
    })
    hostMode.mockRejectedValueOnce(new RpcError('settings store is locked', -32603))
    const patch = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
    await waitForProfiles(container, 1)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).error).toBeTruthy())

    fireEvent.input(container.querySelector('#profile-keepalive-interval')!, {
      target: { value: '5000' },
    })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(patch).toHaveBeenCalled())
    expect(setHostMode).not.toHaveBeenCalled()
    await vi.waitFor(() => expect(findDialogByTitle(container, DIALOG_TITLE)).toBeNull())
  })

  it('frame 4: a failed host write keeps the dialog open, says both halves, and the same Save retries', async () => {
    const { container, client, hostMode, setHostMode } = mount({
      profiles: MOCK_PROFILES.slice(0, 1),
    })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'raw', hostKnown: true })
    const patch = vi.spyOn(client, 'patchProfile').mockResolvedValue(MOCK_EFFECTIVE_CRED)
    setHostMode.mockRejectedValueOnce(new RpcError('settings store is read-only', -32603))
    await waitForProfiles(container, 1)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))

    fireEvent.change(methodField(container).select, { target: { value: 'helper' } })
    fireEvent.input(container.querySelector('#profile-keepalive-interval')!, {
      target: { value: '5000' },
    })
    // The person may be looking at another section when they press Save; the
    // failed field's section is the one that must be shown.
    selectProfileSection(container, 'General')
    clickButtonByText(container, 'Save Connection')

    await vi.waitFor(() => expect(setHostMode).toHaveBeenCalledWith('ssh:p1', 'helper'))
    await vi.waitFor(() => expect(findDialogByTitle(container, DIALOG_TITLE)).toBeTruthy())
    expect(patch, 'the profile is written first and it was written').toHaveBeenCalled()

    await vi.waitFor(() =>
      expect(methodField(container).error).toBe('Not saved: settings store is read-only'),
    )
    const kept = methodField(container)
    expect(kept.select.value, 'the chosen value stays in the control').toBe('helper')
    await vi.waitFor(() => expect(document.activeElement).toBe(kept.select))
    expect(container.textContent).toContain(CHANGE_HINT)
    expect(
      toasts().some(
        (toast) =>
          toast.level === 'warning' &&
          toast.message ===
            'Integration method "Helper — deploy the nocx binary" for "prod-web" (web.example.com) was not saved: settings store is read-only. Open "prod-web", choose "Helper — deploy the nocx binary" again in Advanced → Integration method and press Save Connection.',
      ),
      'the toast names what was saved and what was not, and how to retry',
    ).toBe(true)

    setHostMode.mockResolvedValueOnce({ profileId: 'ssh:p1', mode: 'helper' })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(findDialogByTitle(container, DIALOG_TITLE)).toBeNull())
    expect(setHostMode).toHaveBeenCalledTimes(2)
  })

  // A HOST-METHOD ANSWER BELONGS TO THE EDITOR THAT ASKED (review ALX-51).
  // A write can settle after the person has left the connection it was for, and
  // applying it then would paint A's failure — its field error, its section, its
  // focus and its toast — over B, which is the connection now on screen. The
  // editor therefore applies an answer only while the same connection is still
  // being edited AND no newer request has been made for it.
  it('reports a stale method refusal for A without changing B', async () => {
    const { container, hostMode, setHostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 2) })
    hostMode.mockImplementation((profileId) =>
      Promise.resolve({ profileId, mode: 'raw', hostKnown: true }),
    )
    let rejectA: ((reason?: unknown) => void) | undefined
    setHostMode.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectA = reject
        }),
    )
    const errors = vi.spyOn(log, 'error').mockImplementation(() => {})

    await waitForProfiles(container, 2)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))
    fireEvent.change(methodField(container).select, { target: { value: 'script' } })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(setHostMode).toHaveBeenCalledWith('ssh:p1', 'script'))

    // The person gives up on prod-web while its write is still in flight, and
    // opens prod-db.
    clickButtonByText(container, 'Cancel')
    await vi.waitFor(() => expect(findDialogByTitle(container, DIALOG_TITLE)).toBeNull())
    await openProfileEditor(container, 'prod-db')
    selectProfileSection(container, 'Advanced')
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))
    // …and is looking at General when the old refusal arrives.
    selectProfileSection(container, 'General')

    rejectA!(new RpcError('settings store is read-only', -32603))
    // The refusal is still logged — the developer's record of it — and only
    // that: no field error, no toast, no section switch, no focus on B.
    await vi.waitFor(() => expect(errors).toHaveBeenCalled())
    expect(methodField(container).error, 'B’s field must not show A’s failure').toBeUndefined()
    expect(container.textContent).not.toContain('settings store is read-only')
    expect(
      toasts().some(
        (toast) => toast.message.includes('web.example.com') && toast.message.includes('was not'),
      ),
    ).toBe(true)
    expect(
      methodField(container).select.closest('[hidden]'),
      'the failed save must not reopen Advanced over the section B is on',
    ).not.toBeNull()
    expect(document.activeElement).not.toBe(methodField(container).select)
  })

  it('lets a newer write for one connection settle before an older one', async () => {
    const { container, hostMode, setHostMode } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    hostMode.mockResolvedValue({ profileId: 'ssh:p1', mode: 'raw', hostKnown: true })
    const writes: {
      resolve: (value: { profileId: string; mode: 'auto' | 'raw' | 'script' | 'helper' }) => void
      reject: (reason?: unknown) => void
    }[] = []
    setHostMode.mockImplementation(
      () =>
        new Promise((resolve, reject) => {
          writes.push({ resolve, reject })
        }),
    )
    const warnings = vi.spyOn(log, 'warn').mockImplementation(() => {})

    await waitForProfiles(container, 1)
    await openAdvanced(container)
    await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))

    // Two Saves for one connection, the second made before the first answered.
    fireEvent.change(methodField(container).select, { target: { value: 'script' } })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(writes.length).toBe(1))
    fireEvent.change(methodField(container).select, { target: { value: 'helper' } })
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() => expect(writes.length).toBe(2))

    // The NEWER write fails and is what the field reports.
    writes[1].reject(new RpcError('settings store is read-only', -32603))
    await vi.waitFor(() =>
      expect(methodField(container).error).toBe('Not saved: settings store is read-only'),
    )

    // The OLDER write succeeds afterwards. It must not clear the newer error,
    // nor move the recorded value under the choice the person is looking at.
    writes[0].resolve({ profileId: 'ssh:p1', mode: 'script' })
    await vi.waitFor(() =>
      expect(warnings.mock.calls.map((call) => String(call[0])).join('\n')).toContain(
        'stale host-method write',
      ),
    )
    expect(methodField(container).error).toBe('Not saved: settings store is read-only')
    expect(methodField(container).select.value).toBe('helper')
    expect(container.textContent).toContain(CHANGE_HINT)
  })

  it('frame 6: the field is called “Integration method”, not “Delivery mode”', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1) })
    await waitForProfiles(container, 1)
    await openAdvanced(container)
    expect(container.textContent).toContain('Integration method')
    expect(container.textContent).not.toContain('Delivery mode')
  })

  it('frame 6: a group cannot hold a default for something that is not a connection’s', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)
    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Advanced')
    expect(
      container.querySelector('label[for="group-default-deliveryMode"]'),
      'the Delivery mode row is gone from the group’s Advanced defaults',
    ).toBeNull()
    expect(container.textContent).not.toContain('Delivery mode')
  })
})

function hintTexts(container: HTMLElement): string[] {
  return Array.from(container.querySelectorAll('.cm-hint')).map((hint) => hint.textContent ?? '')
}

function methodField(container: HTMLElement) {
  const label = container.querySelector('label[for="profile-integration-method"]')
  expect(label, 'Integration method field not found').toBeTruthy()
  const field = label!.closest('.ui-field') as HTMLElement
  const select = field.querySelector('.ui-select') as HTMLSelectElement
  expect(select, 'Integration method select not found').toBeTruthy()
  return {
    field,
    select,
    description: field.querySelector('.ui-field-desc')?.textContent,
    error: field.querySelector('.ui-field-error')?.textContent,
  }
}

// The architect's outcome matrix: an operation belongs to submitted A even
// after its editor closes; only editor-local effects belong to the opening.
describe('submitted operation outcome matrix', () => {
  const rows = [
    [1, 'create success'],
    [2, 'create failure'],
    [3, 'update success'],
    [4, 'update failure'],
    [5, 'patch success without method'],
    [6, 'patch failure'],
    [7, 'method-only refusal'],
    [8, 'key vault continuation'],
    [9, 'password mint failure'],
    [10, 'password binding failure'],
    [11, 'delete success'],
    [12, 'method-only success'],
    [13, 'method recovery'],
    [14, 'key failure'],
    [15, 'password binding success'],
    [16, 'delete failure'],
  ] as const

  it.each(rows)('row %i: %s reports A and preserves B', async (row) => {
    let release!: () => void
    let reject!: (reason: Error) => void
    const deferred = new Promise<void>((resolve, refuse) => {
      release = resolve
      reject = refuse
    })
    let releaseMint!: () => void
    const mintGate = new Promise<void>((resolve) => {
      releaseMint = resolve
    })
    const isCreate = row <= 2
    let records = [...MOCK_PROFILES.slice(0, 2)]
    const vaultPermission = vi.fn()
    const secretRows: InventoryEntry[] = []
    const inventory = vi.fn(() => Promise.resolve({ entries: [...secretRows] }))
    let storedMethod = 'raw' as 'raw' | 'script'
    const vault = {
      status: () => null,
      showUnlock: () => false,
      saveSecretWithVault: (run: () => Promise<void>, reason?: string) => {
        vaultPermission(reason)
        return [8, 14].includes(row) && reason === 'save this key' ? deferred.then(run) : run()
      },
    } as unknown as VaultController
    const { container, client, hostMode, setHostMode } = mount({
      profiles: records,
      vaultController: vault,
      vaultClient: { inventory } as unknown as VaultClient,
    })
    const listProfiles = vi
      .spyOn(client, 'listProfiles')
      .mockImplementation(() => Promise.resolve(records))
    hostMode.mockImplementation((profileId) =>
      Promise.resolve({ profileId, mode: storedMethod, hostKnown: true }),
    )
    const create = vi.spyOn(client, 'createProfile').mockImplementation(async (profile) => {
      await deferred
      const saved = { ...profile, id: 'ssh:created' }
      records = [...records, saved]
      return saved
    })
    const update = vi.spyOn(client, 'updateProfile').mockImplementation(async (profile) => {
      if ([3, 4].includes(row)) await deferred
      records = records.map((p) => (p.id === profile.id ? profile : p))
      return profile
    })
    const patch = vi.spyOn(client, 'patchProfile').mockImplementation(async (params) => {
      if (params.id === 'ssh:p1' && [5, 6, 10, 15].includes(row)) await deferred
      records = records.map((profile) =>
        profile.id === params.id && params.set?.['options.passwordSecret']
          ? {
              ...profile,
              options: {
                ...profile.options,
                passwordSecret: params.set['options.passwordSecret'] as string,
              },
            }
          : profile,
      )
      return { id: params.id, fields: {} }
    })
    const mint = vi.spyOn(client, 'savePassword').mockImplementation(async () => {
      if (row === 10) await mintGate
      if ([3, 9, 15].includes(row)) await deferred
      secretRows.push({
        ...MOCK_SECRET_ROWS[1],
        id: 'secrow:A',
        name: 'Password for deploy@web.example.com',
      })
      return { row: 'secrow:A' }
    })
    const key = vi.spyOn(client, 'saveKeyMaterial').mockResolvedValue({
      row: 'secrow:key-A',
      fingerprint: 'SHA256:A',
      passphraseWanted: false,
    })
    const deletion = vi.spyOn(client, 'deleteProfile').mockImplementation(async () => {
      await deferred
      records = records.filter((p) => p.id !== 'ssh:p1')
      return true
    })
    setHostMode.mockImplementation(async (profileId, mode) => {
      if ([7, 12, 13].includes(row) && profileId === 'ssh:p1') await deferred
      if (profileId === 'ssh:p1') storedMethod = mode as 'raw' | 'script'
      return { profileId, mode }
    })
    await waitForProfiles(container, 2)
    if (isCreate) {
      clickButtonByText(container, '+ New connection')
      await vi.waitFor(() =>
        expect(document.activeElement).toBe(container.querySelector('#quick-connect-input')),
      )
      fireEvent.input(container.querySelector('#quick-connect-input')!, {
        target: { value: 'deploy@web.example.com' },
      })
      clickButtonByText(container, 'Next')
      await vi.waitFor(() => expect(container.querySelector('#profile-name')).toBeTruthy())
      fireEvent.input(container.querySelector('#profile-name')!, { target: { value: 'A created' } })
    } else {
      await openProfileEditor(container, 'prod-web')
    }
    if ([3, 9, 10, 15].includes(row)) {
      selectProfileSection(container, 'Authentication')
      clickSegmentedOption(container, 'Password')
      await storePassword(container, 'A password')
      await vi.waitFor(() => expect(mint).toHaveBeenCalled())
    }
    if ([8, 14].includes(row)) {
      selectProfileSection(container, 'Authentication')
      clickSegmentedOption(container, 'Public Key')
      clickSegmentedOption(container, 'Paste key')
      fireEvent.input(container.querySelector('#profile-key-text')!, {
        target: { value: '-----BEGIN PRIVATE KEY-----\nA key\n-----END PRIVATE KEY-----' },
      })
    }
    if ([3, 4].includes(row)) {
      selectProfileSection(container, 'General')
      fireEvent.input(container.querySelector('#profile-name')!, { target: { value: 'A updated' } })
    }
    if ([5, 6].includes(row)) {
      fireEvent.input(container.querySelector('#profile-keepalive-interval')!, {
        target: { value: '5000' },
      })
    }
    if ([7, 12, 13].includes(row)) {
      selectProfileSection(container, 'Advanced')
      await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))
      fireEvent.change(methodField(container).select, { target: { value: 'script' } })
    }
    if ([11, 16].includes(row)) {
      clickButtonByText(container, 'Delete Connection')
      const confirm = await vi.waitFor(() => {
        const dialog = Array.from(document.body.querySelectorAll('dialog'))
          .reverse()
          .find(
            (node) =>
              node.open &&
              node.isConnected &&
              node.querySelector('.nocx-dialog__message')?.textContent === 'Delete "prod-web"?',
          )
        expect(dialog).toBeTruthy()
        return dialog!
      })
      const buttons = confirm
        .closest('.nocx-dialog')!
        .querySelectorAll<HTMLButtonElement>('.ui-button')
      buttons[1].click()
      await vi.waitFor(() => expect(deletion).toHaveBeenCalled())
    } else if (![9, 10, 15].includes(row)) {
      clickButtonByText(container, isCreate ? 'Create Connection' : 'Save Connection')
      if (isCreate) await vi.waitFor(() => expect(create).toHaveBeenCalled())
      if (row === 4) await vi.waitFor(() => expect(update).toHaveBeenCalled())
      if ([5, 6].includes(row)) await vi.waitFor(() => expect(patch).toHaveBeenCalled())
      if ([7, 12, 13].includes(row)) await vi.waitFor(() => expect(setHostMode).toHaveBeenCalled())
      if ([8, 14].includes(row))
        await vi.waitFor(() => expect(vaultPermission).toHaveBeenCalledWith('save this key'))
    }
    clickButtonByText(container, 'Cancel')
    // Closing the new-connection editor restores the quick-connect field's
    // focus. Observe that close outcome before opening B, not during A's RPC.
    if (isCreate)
      await vi.waitFor(() => expect(document.activeElement?.id).toBe('quick-connect-input'))
    await openProfileEditor(container, 'prod-db')
    if (row === 8) {
      selectProfileSection(container, 'Authentication')
      clickSegmentedOption(container, 'Public Key')
      clickSegmentedOption(container, 'Paste key')
      fireEvent.input(container.querySelector('#profile-key-text')!, {
        target: { value: '-----BEGIN PRIVATE KEY-----\nB key\n-----END PRIVATE KEY-----' },
      })
    }
    selectProfileSection(container, 'General')
    fireEvent.input(container.querySelector('#profile-keepalive-interval')!, {
      target: { value: '7000' },
    })
    const focus = container.querySelector<HTMLInputElement>('#profile-name')!
    focus.focus()
    const editor = findDialogByTitleContaining(container, 'prod-db')!
    const refreshesBeforeOutcome = listProfiles.mock.calls.length
    if (row === 10) {
      const inventoriesBeforeMint = inventory.mock.calls.length
      releaseMint()
      await vi.waitFor(() =>
        expect(patch).toHaveBeenCalledWith(expect.objectContaining({ id: 'ssh:p1' })),
      )
      await vi.waitFor(() =>
        expect(inventory.mock.calls.length).toBeGreaterThan(inventoriesBeforeMint),
      )
    }
    if ([2, 4, 6, 7, 9, 10, 13, 14, 16].includes(row))
      reject(new RpcError('A operation refused', -32603))
    else release()

    const aName = isCreate ? 'A created' : [3, 4].includes(row) ? 'A updated' : 'prod-web'
    await vi.waitFor(() => {
      if (row === 15) {
        expect(records[0].options.passwordSecret).toBe('secrow:A')
        expect(secretRows.map((secret) => secret.id)).toContain('secrow:A')
      } else if (row === 8) {
        expect(key).toHaveBeenCalledWith(
          '-----BEGIN PRIVATE KEY-----\nA key\n-----END PRIVATE KEY-----',
          'Key for deploy@web.example.com',
        )
        expect(
          toasts().some(
            (toast) =>
              toast.level === 'success' &&
              toast.message.includes('Saved') &&
              toast.message.includes('prod-web'),
          ),
        ).toBe(true)
      } else {
        const outcome = toasts().find((toast) => {
          if ([7, 13].includes(row))
            return toast.message.includes('web.example.com') && toast.message.includes('was not')
          if ([2, 4, 6, 9, 10, 14, 16].includes(row))
            return toast.message.includes(aName) && toast.message.includes('A operation refused')
          return (
            toast.message.includes(row === 11 ? 'Deleted' : 'Saved') &&
            toast.message.includes(aName)
          )
        })
        expect(outcome, 'submitted A has a human-visible outcome').toBeTruthy()
        expect(outcome!.level).toBe(
          [2, 4, 6, 9, 14, 16].includes(row)
            ? 'danger'
            : [7, 10, 13].includes(row)
              ? 'warning'
              : 'success',
        )
        if (row === 10) {
          expect(outcome!.message).toContain('Password for deploy@web.example.com')
          expect(outcome!.message).toContain('choose')
          expect(outcome!.message).toContain('password field')
          expect(outcome!.message).toContain('Save')
        }
      }
    })
    if (row === 12) {
      expect(storedMethod).toBe('script')
      expect(listProfiles.mock.calls.length).toBeGreaterThan(refreshesBeforeOutcome)
    }
    if (row === 1) expect(container.querySelector('[aria-label="Edit A created"]')).toBeTruthy()
    if (row === 3) {
      expect(update).toHaveBeenCalledWith(
        expect.objectContaining({
          id: 'ssh:p1',
          name: 'A updated',
          options: expect.objectContaining({ passwordSecret: 'secrow:A' }) as SSHProfile['options'],
        }),
      )
    }
    if (row === 11) expect(container.querySelector('[aria-label="Edit prod-web"]')).toBeNull()
    expect(findDialogByTitleContaining(container, 'prod-db')).toBe(editor)
    expect(focus.value).toBe('prod-db')
    expect((container.querySelector('#profile-keepalive-interval') as HTMLInputElement).value).toBe(
      '7000',
    )
    expect(focus.closest('[hidden]')).toBeNull()
    expect(document.activeElement).toBe(focus)
    expect(methodField(container).error).toBeUndefined()
    if (row === 8) {
      expect((container.querySelector('#profile-key-text') as HTMLTextAreaElement).value).toContain(
        'B key',
      )
      selectProfileSection(container, 'Authentication')
      clickSegmentedOption(container, 'Password')
    }
    // The saved payload, not a render, proves A did not clear B's dirty marks.
    patch.mockClear()
    clickButtonByText(container, 'Save Connection')
    await vi.waitFor(() =>
      expect(patch).toHaveBeenCalledWith(
        expect.objectContaining({
          id: 'ssh:p2',
          set: expect.objectContaining({ 'options.keepaliveInterval': 7000 }) as Record<
            string,
            unknown
          >,
        }),
      ),
    )
    if ([10, 13].includes(row)) {
      await vi.waitFor(() => expect(findDialogByTitleContaining(container, 'prod-db')).toBeNull())
      patch.mockResolvedValue({ id: 'ssh:p1', fields: {} })
      setHostMode.mockImplementation((profileId, mode) => Promise.resolve({ profileId, mode }))
      await openProfileEditor(container, 'prod-web')
      if (row === 10) {
        selectProfileSection(container, 'Authentication')
        clickSegmentedOption(container, 'Password')
        expect(passwordField(container).value).not.toContain('secrow:A')
        pressLock(passwordField(container))
        await takePanelRow('Password for deploy@web.example.com')
        await vi.waitFor(() => expect(passwordField(container).value).toBe('{{secret:secrow:A}}'))
      } else {
        const warning = toasts().find((toast) => toast.message.includes('was not'))!
        expect(warning.message).toContain('Script — scripts only, never the helper')
        expect(warning.message).toContain('choose')
        selectProfileSection(container, 'Advanced')
        await vi.waitFor(() => expect(methodField(container).select.value).toBe('raw'))
        fireEvent.change(methodField(container).select, { target: { value: 'script' } })
      }
      clickButtonByText(container, 'Save Connection')
      await vi.waitFor(() => {
        if (row === 10)
          expect(patch).toHaveBeenLastCalledWith(
            expect.objectContaining({
              id: 'ssh:p1',
              set: expect.objectContaining({ 'options.passwordSecret': 'secrow:A' }) as Record<
                string,
                unknown
              >,
            }),
          )
        else expect(setHostMode).toHaveBeenLastCalledWith('ssh:p1', 'script')
      })
    }
  })
})

// ── Group collapse (nocx-ukvn) ──────────────────────────────────────────

describe('group collapse', () => {
  it('toggles member visibility when the group header chevron is clicked', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)

    // The group header has a toggle button with aria-expanded
    const toggle = await vi.waitFor(() => {
      const headers = container.querySelectorAll('.cm-group-header')
      const prodHeader = Array.from(headers).find((h) => groupHeadingText(h) === 'Production')
      expect(prodHeader, 'Production group header not found').toBeTruthy()
      const btn = prodHeader!.querySelector('.ui-icon-button[aria-expanded]') as HTMLButtonElement
      expect(btn, 'Group toggle button not found').toBeTruthy()
      return btn
    })

    // Initially expanded — members are visible
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(container.querySelector('[aria-label="Edit group Production"]')).toBeTruthy()
    expect(container.textContent).toContain('prod-db')

    // Collapse
    fireEvent.click(toggle)
    await vi.waitFor(() => {
      expect(toggle.getAttribute('aria-expanded')).toBe('false')
    })
    // Members are hidden, but the header (with edit/delete) stays
    expect(container.textContent).not.toContain('prod-db')
    expect(container.querySelector('[aria-label="Edit group Production"]')).toBeTruthy()

    // Expand again
    fireEvent.click(toggle)
    await vi.waitFor(() => {
      expect(toggle.getAttribute('aria-expanded')).toBe('true')
    })
    expect(container.textContent).toContain('prod-db')
  })
})

// ── Dropdown placeholders read as em dashes (nocx-cfqbc, Issue #870) ─────

/**
 * An HTML entity is not markup in a JavaScript string. Solid inserts a string
 * placeholder as a text node, so `'&mdash; No group &mdash;'` reached the
 * person as seven literal characters in the dropdown. These are the real
 * placeholders, read from the rendered <option>, on both editors that carry
 * one.
 */
describe('dropdown placeholder text', () => {
  function placeholderTexts(container: HTMLElement): string[] {
    return Array.from(container.querySelectorAll('.ui-select option[value=""]')).map(
      (option) => option.textContent ?? '',
    )
  }

  function expectRealEmDashes(texts: string[]) {
    expect(texts.length).toBeGreaterThan(0)
    for (const text of texts) {
      expect(text).not.toContain('&mdash;')
      expect(text).toContain('\u2014')
    }
  }

  it('a saved connection shows real em dashes in its Group, Jump server and Port discovery selects', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES.slice(0, 1), groups: MOCK_GROUPS })
    await waitForProfiles(container, 1)

    await openProfileEditor(container, 'prod-web')
    selectProfileSection(container, 'General')
    expectRealEmDashes(placeholderTexts(container))

    selectProfileSection(container, 'Advanced')
    expectRealEmDashes(placeholderTexts(container))
  })

  it('the group editor shows the catalogue sentence, not the entity, for Jump server', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)

    await openGroupEditorByName(container, 'Production')
    selectGroupSection(container, 'Connection')

    expect(placeholderTexts(container)).toContain('\u2014 Not set (inherit) \u2014')
    expectRealEmDashes(placeholderTexts(container))
  })
})

// ── The row describes the connection (ALX-3576 §2) ──────────────────────
//
// Two saved connections on one host used to read as identical clones: the
// name was the only difference, the badge said the one thing every row shares
// here (`SSH`), and the address restated the default port. What a person needs
// at a glance is which name is which way in, where it goes.

function rowTexts(row: Element): { title?: string; kind?: string; meta?: string } {
  return {
    title: row.querySelector('.ui-record-row__title')?.textContent ?? undefined,
    kind: row.querySelector('.ui-badge')?.textContent ?? undefined,
    meta: row.querySelector('.ui-record-row__meta-text')?.textContent ?? undefined,
  }
}

function rowsOf(container: HTMLElement): Element[] {
  return Array.from(container.querySelectorAll('.ui-record-row'))
}

describe('the row says how the connection authenticates', () => {
  it('names the method instead of an SSH badge, and leaves the default port off the address', async () => {
    const { container } = mount({
      profiles: [
        {
          id: 'ssh:m1',
          type: 'ssh',
          name: 'macmini',
          options: {
            host: 'macmini',
            user: 'shady',
            port: 22,
            keyPath: '/home/shady/.ssh/id_ed25519',
          },
        },
        {
          id: 'ssh:m2',
          type: 'ssh',
          name: 'macmini-homelab',
          options: {
            host: 'macmini',
            user: 'shady',
            port: 22,
            keyPath: '/home/shady/.ssh/id_work',
          },
        },
      ],
    })
    await waitForProfiles(container, 2)

    const rows = rowsOf(container).map(rowTexts)
    expect(rows.map((r) => r.title)).toEqual(['macmini', 'macmini-homelab'])
    // The badge is the method now, and never the bare `SSH`.
    expect(rows.map((r) => r.kind)).toEqual(['Key file', 'Key file'])
    // Two Key file profiles on one destination are told apart by their key's
    // name — the only fact that differs between them.
    expect(rows.map((r) => r.meta)).toEqual([
      'shady@macmini · id_ed25519',
      'shady@macmini · id_work',
    ])
  })

  it('says Vault key when the key is a stored secret', async () => {
    const { container } = mount({
      profiles: [
        {
          id: 'ssh:m1',
          type: 'ssh',
          name: 'macmini',
          options: { host: 'macmini', user: 'shady', keySecret: 'sec:key' },
        },
      ],
    })
    await waitForProfiles(container, 1)
    expect(rowTexts(rowsOf(container)[0]).kind).toBe('Vault key')
  })

  it('keeps a port the backend does not assume', async () => {
    const { container } = mount({
      profiles: [
        {
          id: 'ssh:m1',
          type: 'ssh',
          name: 'macmini-lan',
          options: { host: 'macmini', user: 'shady', port: 2222 },
        },
      ],
    })
    await waitForProfiles(container, 1)
    expect(rowTexts(rowsOf(container)[0]).meta).toBe('shady@macmini:2222')
  })

  it('names the jump host it goes through', async () => {
    const { container } = mount({
      profiles: [
        {
          id: 'ssh:bastion',
          type: 'ssh',
          name: 'bastion',
          options: { host: 'bastion.example.com' },
        },
        {
          id: 'ssh:m1',
          type: 'ssh',
          name: 'macmini',
          options: { host: 'macmini', user: 'shady', jumpHost: 'ssh:bastion' },
        },
      ],
    })
    await waitForProfiles(container, 2)
    const macmini = rowsOf(container)
      .map(rowTexts)
      .find((r) => r.title === 'macmini')
    expect(macmini?.meta).toBe('shady@macmini · via bastion')
  })
})

describe('the group heading carries the group and its size', () => {
  it('shows the name in the kit caption with how many connections it holds', async () => {
    const { container } = mount({ profiles: MOCK_PROFILES, groups: MOCK_GROUPS })
    await waitForProfiles(container, 3)

    const headers = Array.from(container.querySelectorAll('.cm-group-header'))
    const production = headers.find((h) => groupHeadingText(h) === 'Production')
    expect(production).toBeTruthy()
    // The name is the kit's caption — one register for every group heading.
    expect(production!.querySelector('.ui-caption')?.textContent).toBe('Production')
    // The count is data beside it, and one of the three profiles lives here.
    expect(production!.querySelector('.cm-group-count')?.textContent).toBe('(1)')
  })
})

// ── A new connection cannot silently clone a saved one (ALX-3576 §4) ────

/** Open the full editor on a host the way Quick Connect does. */
async function newConnectionFromQuickConnect(container: HTMLElement, host: string) {
  clickButtonByText(container, '+ New connection')
  await vi.waitFor(() => expect(container.querySelector('#quick-connect-input')).toBeTruthy())
  fireEvent.input(container.querySelector('#quick-connect-input')!, { target: { value: host } })
  clickButtonByText(container, 'Next')
  await vi.waitFor(() => expect(container.querySelector('#profile-name')).toBeTruthy())
}

describe('a draft that duplicates a saved connection', () => {
  it('warns, offers the existing connection, and opens that same editor', async () => {
    const { container } = mount({
      profiles: [
        {
          id: 'ssh:p1',
          type: 'ssh',
          name: 'macmini',
          options: { host: 'macmini', user: 'shady', port: 22, keySecret: 'sec:key' },
        },
      ],
    })
    await waitForProfiles(container, 1)

    await newConnectionFromQuickConnect(container, 'shady@macmini')
    await vi.waitFor(() =>
      expect(container.textContent).toContain('Connection to shady@macmini already exists'),
    )
    expect(container.textContent).toContain('Saved as "macmini" (Vault key)')

    // The action opens the profile that already exists, through the same
    // editor the row's Edit opens — not a second editor.
    clickButtonByText(container, 'Open existing')
    await vi.waitFor(() =>
      expect(findDialogByTitleContaining(container, 'Edit Connection: macmini')).toBeTruthy(),
    )
    expect((container.querySelector('#profile-name') as HTMLInputElement).value).toBe('macmini')
  })

  it('still saves under a different name — the warning is information', async () => {
    const { container, client } = mount({
      profiles: [
        {
          id: 'ssh:p1',
          type: 'ssh',
          name: 'macmini',
          options: { host: 'macmini', user: 'shady', port: 22, keySecret: 'sec:key' },
        },
      ],
    })
    const create = vi
      .spyOn(client, 'createProfile')
      .mockImplementation((p) => Promise.resolve({ ...p, id: 'ssh:new' }))
    await waitForProfiles(container, 1)

    await newConnectionFromQuickConnect(container, 'shady@macmini')
    await vi.waitFor(() => expect(container.textContent).toContain('already exists'))
    fireEvent.input(container.querySelector('#profile-name')!, {
      target: { value: 'macmini-work' },
    })
    expect(container.textContent).not.toContain('Choose a different name')

    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() => expect(create).toHaveBeenCalled())
    expect(create.mock.calls[0][0].name).toBe('macmini-work')
  })

  it('refuses a full visual clone — the same destination under the same name', async () => {
    const { container, client } = mount({
      profiles: [
        {
          id: 'ssh:p1',
          type: 'ssh',
          name: 'macmini',
          options: { host: 'macmini', user: 'shady', port: 22, keySecret: 'sec:key' },
        },
      ],
    })
    const create = vi.spyOn(client, 'createProfile')
    await waitForProfiles(container, 1)

    await newConnectionFromQuickConnect(container, 'shady@macmini')
    // The draft arrives under a free name (`macmini (2)`), so it is not a clone
    // yet. Typing the saved name back makes the two rows indistinguishable:
    // the field says so and the save never reaches the backend.
    await vi.waitFor(() =>
      expect((container.querySelector('#profile-name') as HTMLInputElement).value).toBe(
        'macmini (2)',
      ),
    )
    fireEvent.input(container.querySelector('#profile-name')!, { target: { value: 'macmini' } })
    await vi.waitFor(() =>
      expect(container.textContent).toContain(
        'Choose a different name or edit the existing connection',
      ),
    )
    clickButtonByText(container, 'Create Connection')
    await vi.waitFor(() => expect(create).not.toHaveBeenCalled())
  })

  it('says the host matches a live ~/.ssh/config alias before it shadows it', async () => {
    const { container } = mount({
      aliases: [{ alias: 'macmini', hostName: '192.168.0.25', user: 'shady' }],
    })
    await newConnectionFromQuickConnect(container, 'macmini')
    await vi.waitFor(() =>
      expect(container.textContent).toContain('Matches alias "macmini" in ~/.ssh/config'),
    )
    expect(container.textContent).toContain('Resolves to shady@192.168.0.25')
  })

  it("names the draft after a free one when the host is already somebody's name", async () => {
    const { container } = mount({
      profiles: [
        {
          id: 'ssh:p1',
          type: 'ssh',
          name: 'macmini',
          options: { host: 'other-host', user: 'shady' },
        },
      ],
    })
    await waitForProfiles(container, 1)

    await newConnectionFromQuickConnect(container, 'macmini')
    const name = container.querySelector('#profile-name') as HTMLInputElement
    await vi.waitFor(() => expect(name.value).toBe('macmini (2)'))
    expect(document.activeElement).toBe(name)
  })
})
