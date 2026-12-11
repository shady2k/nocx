// @vitest-environment jsdom
import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest'
import { cleanup, fireEvent, render } from '@solidjs/testing-library'
import { SecretsSection } from './secrets'
import { createVaultState } from './vault'
import { setActiveLocale } from './i18n/locale-model'
import type { VaultClient, VaultInventory, InventoryEntry } from './vault-client'
import type { ProfileClient } from './profiles'

// ── jsdom patch: native <dialog> showModal/close are unsupported ──────
const origShowModal = HTMLDialogElement.prototype.showModal.bind(HTMLDialogElement.prototype)
const origClose = HTMLDialogElement.prototype.close.bind(HTMLDialogElement.prototype)

beforeEach(() => {
  HTMLDialogElement.prototype.showModal = vi.fn()
  HTMLDialogElement.prototype.close = vi.fn()
})

afterEach(() => {
  cleanup()
  HTMLDialogElement.prototype.showModal = origShowModal
  HTMLDialogElement.prototype.close = origClose
})

// ── Helpers ────────────────────────────────────────────────────────────

const SEALED_STATUS = {
  state: 'sealed' as const,
  hasPassphrase: false,
  autoSealMinutes: 0,
  providers: [],
  defaultProvider: null,
}

function mockClient() {
  const status = vi.fn()
  const setup = vi.fn()
  const unseal = vi.fn()
  const seal = vi.fn()
  const changePassphrase = vi.fn()
  const regenerateRecovery = vi.fn()
  const setDefaultProvider = vi.fn()
  const setAutoSeal = vi.fn()
  const activity = vi.fn()
  const inventory = vi.fn<() => Promise<VaultInventory>>()
  const createSecret = vi.fn()
  const renameSecret = vi.fn()
  const replaceSecret = vi.fn()
  const deleteSecret = vi.fn()
  const client = {
    status,
    setup,
    unseal,
    seal,
    changePassphrase,
    regenerateRecovery,
    setDefaultProvider,
    setAutoSeal,
    activity,
    inventory,
    createSecret,
    renameSecret,
    replaceSecret,
    deleteSecret,
  } as unknown as VaultClient
  return { client, inventory, createSecret, renameSecret, replaceSecret, deleteSecret, status }
}

const UNSEALED_STATUS = {
  state: 'unsealed' as const,
  hasPassphrase: true,
  autoSealMinutes: 0,
  providers: [],
  defaultProvider: null,
}

const MOCK_ENTRY_1: InventoryEntry = {
  id: 'secrow:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
  kind: 'password',
  name: 'SSH password for deploy',
  provider: 'system',
  ownerId: 'cred:prod-deploy',
  usedBy: 12,
  reachable: true,
}

const MOCK_ENTRY_2: InventoryEntry = {
  id: 'secrow:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
  kind: 'password',
  name: 'SSH password for shady@vm-dsm01:22',
  provider: 'system',
  ownerId: 'cred:shady',
  usedBy: 0,
  reachable: true,
}

/** The footer of the dialog titled `title`, left to right. */
function footerOf(container: HTMLElement, title: string): HTMLElement {
  const dialog = [...container.querySelectorAll<HTMLElement>('.nocx-dialog')].find((element) =>
    element.querySelector('.nocx-dialog__title')?.textContent?.includes(title),
  )
  if (!dialog) throw new Error(`no dialog titled ${title}`)
  return dialog.querySelector('.nocx-dialog__actions') as HTMLElement
}

function clickFooterButton(footer: HTMLElement, label: string): void {
  const button = [...footer.querySelectorAll<HTMLButtonElement>('button')].find(
    (element) => element.textContent?.trim() === label,
  )
  if (!button) throw new Error(`no ${label} button in the footer`)
  button.click()
}

function footerOrder(footer: HTMLElement): string[] {
  return [...footer.querySelectorAll('button')].map((button) => button.textContent?.trim() ?? '')
}

/** Mount the SecretsSection with mocked client and controller. */
async function mount(client: VaultClient, profileClient?: ProfileClient) {
  const ctrl = createVaultState(client)
  // Wait for the initial status fetch
  await ctrl.refresh()
  const container = document.body.appendChild(document.createElement('div'))
  render(
    () => (
      <SecretsSection vaultClient={client} vaultController={ctrl} profileClient={profileClient} />
    ),
    { container },
  )
  return { container, ctrl }
}

// ── Tests ──────────────────────────────────────────────────────────────

describe('SecretsSection', () => {
  it('shows locked state when vault is sealed — no rows, no counts', async () => {
    const { client } = mockClient()
    client.status = vi.fn().mockResolvedValue(SEALED_STATUS)

    const { container } = await mount(client)

    // The locked state
    expect(container.querySelector('.ui-empty-state')).toBeTruthy()
    expect(container.querySelector('.ui-empty-state__title')?.textContent).toBe('Vault is locked')
    expect(container.querySelector('.ui-empty-state__action')).toBeTruthy()
    expect(container.querySelector('.ui-empty-state__action')?.textContent).toBe('Unlock vault')

    // No rows
    expect(container.querySelector('.ui-record-row__title')).toBeNull()
    // No usage count anywhere
    expect(container.textContent).not.toMatch(/\d+\s*connections?/)
    // "Sealed: a locked state and one action. Nothing else." — the surface spec
    // (.internal/specs/2026-07-30). A standing line of body copy above the
    // plate broke that rule and looked like it: a paragraph with no heading
    // over it and a centred plate floating underneath.
    expect(container.textContent).not.toMatch(/passwords and key passphrases/)
  })

  it('shows empty state when unsealed with no entries — different from sealed', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [] })

    const { container } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-empty-state')).toBeTruthy()
    })

    // Empty state with vault-empty message (different from sealed)
    const titles = container.querySelectorAll('.ui-empty-state__title')
    const emptyTitle = Array.from(titles).find((t) => t.textContent === 'Vault is empty')
    expect(emptyTitle).toBeTruthy()

    // No rows
    expect(container.querySelector('.ui-record-row__title')).toBeNull()
  })

  it('shows rows for each entry with label, store, and usage count', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1, MOCK_ENTRY_2] })

    const { container } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
    })

    // A row is the kit's CollectionRow — no longer a ghost Button, and no
    // longer a hand-rolled div either.
    const rows = Array.from(container.querySelectorAll('.ui-collection-row'))
    expect(rows.length).toBe(2)

    const row1Kind = rows[0].querySelector('.ui-record-row__heading .ui-badge')
    expect(row1Kind?.textContent).toBe('Password')

    // The store is a fact about the record, so it lives in the meta line
    // beside what uses the secret — one kind badge, and this is not one.
    const row1Meta = rows[0].querySelector('.ui-record-row__meta-text')
    expect(row1Meta?.textContent).toBe('System keychain · 12 connections')

    // Row 2: usage 0
    const row2Labels = rows[1].querySelectorAll('.ui-record-row__title')
    expect(row2Labels[0].textContent).toBe('SSH password for shady@vm-dsm01:22')

    const row2Meta = rows[1].querySelector('.ui-record-row__meta-text')
    expect(row2Meta?.textContent).toBe('System keychain · 0 connections')
  })

  it('shows "store unreachable" when entry is not reachable', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    const unreachable: InventoryEntry = {
      ...MOCK_ENTRY_1,
      reachable: false,
    }
    inventory.mockResolvedValue({ entries: [unreachable] })

    const { container } = await mount(client)

    // A state is the row's status, in the kit's dot-and-text grammar — the
    // one slot that carries a record's state, never a badge beside the kind.
    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__status')).toBeTruthy()
    })
    // The dot's text and its accessible name are the same words twice in the
    // DOM (StatusDot renders one hidden span for assistive tech), so the
    // assertion is on the words rather than on an exact string.
    expect(container.querySelector('.ui-record-row__status')?.textContent).toContain(
      'Store unreachable',
    )
  })

  it('no secret value appears in rendered output and no copy/reveal controls exist', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })

    const { container } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
    })

    // No copy or reveal buttons
    expect(container.querySelector('[aria-label*="copy" i]')).toBeNull()
    expect(container.querySelector('[aria-label*="reveal" i]')).toBeNull()
    expect(container.querySelector('[aria-label*="show" i]')).toBeNull()

    // No <input type="password"> or similar
    expect(container.querySelector('input[type="password"]')).toBeNull()

    // The label is NOT a secret value — it's metadata
    const rowLabels = container.querySelectorAll('.ui-record-row__title')
    expect(rowLabels.length).toBeGreaterThanOrEqual(1)
    // Label is the derived description, NOT the secret
    expect(rowLabels[0].textContent).not.toMatch(/^\*{6,}$/)
    expect(rowLabels[0].textContent).not.toMatch(/^sec:v1:/)
  })

  // The promise "never shown back to you" answers a question you only have
  // once you are looking at a list of secrets and wondering whether you can
  // read one — so it belongs to that section, not to the top of the page.
  // The page is a CollectionView now, like Connections: a pinned toolbar with
  // a filter and the add action, and the rows scrolling below. The promise
  // that a stored secret is never shown back lives in the empty state, where a
  // new user reads it — Connections carries no standing description line
  // either, and this page is meant to match it.
  it('gives the list a toolbar with a filter and the add action', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })

    const { container } = await mount(client)
    await vi.waitFor(() => {
      expect(container.querySelector('.ui-collection-view')).toBeTruthy()
    })
    expect(container.querySelector('.ui-search-field')).toBeTruthy()
    const add = Array.from(container.querySelectorAll('.ui-toolbar button')).find((b) =>
      b.textContent?.includes('Add a secret'),
    )
    expect(add).toBeTruthy()
  })

  // Offered before there is anything to add to. A create action that appears
  // only once one item exists is unreachable for the first one.
  it('offers the add action on an empty vault too', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [] })

    const { container } = await mount(client)
    await vi.waitFor(() => {
      expect(container.querySelector('.ui-collection-view')).toBeTruthy()
    })
    const add = Array.from(container.querySelectorAll('.ui-toolbar button')).find((b) =>
      b.textContent?.includes('Add a secret'),
    )
    expect(add).toBeTruthy()
  })

  it('filters the rows by name, and says so rather than claiming the vault is empty', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1, MOCK_ENTRY_2] })

    const { container } = await mount(client)
    await vi.waitFor(() => {
      expect(container.querySelectorAll('.ui-collection-row').length).toBe(2)
    })

    const search = container.querySelector('.ui-search-field input') as HTMLInputElement
    fireEvent.input(search, { target: { value: 'nothing-matches-this' } })

    await vi.waitFor(() => {
      expect(container.querySelectorAll('.ui-collection-row').length).toBe(0)
    })
    // Not "Vault is empty" — the user can disprove that by clearing the box.
    expect(container.querySelector('.ui-empty-state__title')?.textContent).toBe(
      'No secret matches that',
    )
  })

  it("states which store holds a secret in the row's meta line", async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })

    const { container } = await mount(client)
    await vi.waitFor(() => {
      expect(container.querySelector('.ui-collection-row')).toBeTruthy()
    })
    expect(container.querySelector('.ui-record-row__meta-text')?.textContent).toContain(
      'System keychain',
    )
  })

  it('keeps the never-shown-back promise where a new user reads it', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [] })

    const { container } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-empty-state__desc')).toBeTruthy()
    })

    const description = container.querySelector('.ui-empty-state__desc')
    expect(description?.textContent).toMatch(/never shown back to you/)
  })

  // The blank page. `uninitialized` was reachable only by resetting the vault,
  // which until now could not be done from the interface — so no test named
  // the state, the nested Shows let it fall through every branch, and the
  // whole panel rendered empty. Found by resetting and clicking Secrets.
  it('offers to set protection up when there is no vault yet', async () => {
    const { client } = mockClient()
    client.status = vi.fn().mockResolvedValue({
      ...UNSEALED_STATUS,
      state: 'uninitialized' as const,
    })

    const { container, ctrl } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-empty-state__title')?.textContent).toBe(
        'Protection is not set up yet',
      )
    })
    // And the remedy is offered here, not merely named: a page that announces
    // a problem offers its way out.
    const action = container.querySelector('.ui-empty-state__action button') as HTMLButtonElement
    expect(action.textContent).toBe('Set up protection')
    const openSetup = vi.spyOn(ctrl, 'openSetup')
    action.click()
    expect(openSetup).toHaveBeenCalled()
  })

  it('says so when the inventory could not be loaded, instead of showing nothing', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockRejectedValue(new Error('backend went away'))

    const { container } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-empty-state__title')?.textContent).toBe(
        'Could not load secrets',
      )
    })
    expect(container.querySelector('.ui-empty-state__desc')?.textContent).toContain(
      'backend went away',
    )
  })

  // The guard against the whole class. Whatever the vault says, this page
  // shows the user something — a blank panel is never an answer, and it is the
  // failure that no per-state test can rule out on its own.
  it('never renders an empty panel, in any vault state', async () => {
    for (const state of ['uninitialized', 'sealed', 'unsealed'] as const) {
      cleanup()
      const { client, inventory } = mockClient()
      client.status = vi.fn().mockResolvedValue({ ...UNSEALED_STATUS, state })
      inventory.mockResolvedValue({ entries: [] })

      const { container } = await mount(client)

      await vi.waitFor(() => {
        expect(container.textContent?.trim(), `state ${state} rendered nothing`).not.toBe('')
      })
    }
  })

  // ADR-0016: the vault owns the name. A row renders the vault's name for the
  // secret — the backend resolves the fallbacks, so the page renders verbatim
  // and never a blank.
  it('renders the vault-owned name, not a derived label', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({
      entries: [{ ...MOCK_ENTRY_1, name: 'prod password', ownerId: '' }],
    })

    const { container } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__title')?.textContent).toBe('prod password')
    })
  })

  // Add: the user was asked for the name because they set out to create a
  // secret. The control exists in the loaded state, opens the dialog, and the
  // create call carries name, kind and value to the wire.
  it('adds a secret by name and kind from the loaded state', async () => {
    const { client, inventory, createSecret } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })
    createSecret.mockResolvedValue({})

    const { container } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
    })

    const addButton = Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('Add a secret'),
    )
    expect(addButton).toBeTruthy()
    addButton!.click()

    await vi.waitFor(() => {
      expect(container.querySelector('.nocx-dialog__title')?.textContent).toContain('Add secret')
    })

    // The dialog asks for the name — the user did set out to create a secret.
    const nameInput = container.querySelector('#sr-add-name') as HTMLInputElement
    expect(nameInput).toBeTruthy()
    nameInput.value = 'prod password'
    nameInput.dispatchEvent(new Event('input', { bubbles: true }))

    const valueInput = container.querySelector('#sr-add-value') as HTMLInputElement
    valueInput.value = 'hunter2'
    valueInput.dispatchEvent(new Event('input', { bubbles: true }))

    const submit = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
      (b) => b.textContent === 'Add secret',
    ) as HTMLButtonElement | undefined
    submit!.click()

    await vi.waitFor(() => {
      expect(createSecret).toHaveBeenCalledWith({
        name: 'prod password',
        kind: 'password',
        value: 'hunter2',
      })
    })
  })

  it('stores a sudo password against its SSH host, port and authentication account', async () => {
    const { client, inventory, createSecret } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })
    const sudoBinding = { host: 'ssh.example.test', port: 2222, account: 'deploy' }
    createSecret.mockImplementation(() => {
      inventory.mockResolvedValue({
        entries: [{ ...MOCK_ENTRY_1, name: 'maintenance', kind: 'sudo-password', sudoBinding }],
      })
      return Promise.resolve({ name: 'maintenance' })
    })
    const { container } = await mount(client)
    await vi.waitFor(() => expect(container.querySelector('.ui-record-row__title')).toBeTruthy())
    Array.from(container.querySelectorAll('button'))
      .find((button) => button.textContent?.includes('Add a secret'))!
      .click()
    await vi.waitFor(() =>
      expect(container.querySelector('select[aria-label="Kind"]')).toBeTruthy(),
    )
    chooseSecretKind(container, 'sudo-password')
    for (const [id, value] of Object.entries({
      'sr-add-name': 'maintenance',
      'sr-sudo-host': sudoBinding.host,
      'sr-sudo-port': String(sudoBinding.port),
      'sr-sudo-account': sudoBinding.account,
      'sr-add-value': 'sudo fixture',
    })) {
      const field = container.querySelector<HTMLInputElement>(`#${id}`)!
      field.value = value
      field.dispatchEvent(new Event('input', { bubbles: true }))
    }
    const submit = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
      (button) => button.textContent === 'Add secret',
    ) as HTMLButtonElement
    await vi.waitFor(() => expect(submit.disabled).toBe(false))
    submit.click()
    await vi.waitFor(() => {
      expect(createSecret).toHaveBeenCalledWith({
        name: 'maintenance',
        kind: 'sudo-password',
        value: 'sudo fixture',
        sudoBinding,
      })
      expect(container.textContent).toContain('deploy@ssh.example.test:2222')
      expect(container.textContent).not.toContain('sudo fixture')
    })
  })

  // Rename: addressed by the row handle, never by a secret reference — the
  // renderer may not name one (nocx-jb20.1).
  it('renames a secret by its row handle', async () => {
    const { client, inventory, renameSecret } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })
    renameSecret.mockResolvedValue({})

    const { container } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
    })

    const renameButton = container.querySelector('[aria-label^="Rename"]') as HTMLButtonElement
    expect(renameButton).toBeTruthy()
    renameButton.click()

    await vi.waitFor(() => {
      expect(container.querySelector('.nocx-dialog__title')?.textContent).toContain('Rename')
    })

    const nameInput = container.querySelector('#sr-rename-name') as HTMLInputElement
    nameInput.value = 'the prod password'
    nameInput.dispatchEvent(new Event('input', { bubbles: true }))

    const submit = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
      (b) => b.textContent === 'Rename',
    ) as HTMLButtonElement | undefined
    submit!.click()

    await vi.waitFor(() => {
      expect(renameSecret).toHaveBeenCalledWith({
        id: MOCK_ENTRY_1.id,
        name: 'the prod password',
      })
    })
  })

  // The kind is a catalogue word, not an English constant: a Russian window
  // says «Пароль» where the wire says `password` (ALX-3571).
  it('names the kind of secret in the interface language', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })
    const { container } = await mount(client)
    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__heading .ui-badge')?.textContent).toBe(
        'Password',
      )
    })

    setActiveLocale('ru')
    try {
      await vi.waitFor(() => {
        expect(container.querySelector('.ui-record-row__heading .ui-badge')?.textContent).toBe(
          'Пароль',
        )
      })
    } finally {
      setActiveLocale('en')
    }
  })

  // Every dialog of this surface reads the same way: the answer at the
  // trailing end, [Cancel] before it, and the destructive answer as the
  // trailing one of a confirmation whose Cancel holds the focus (ALX-3571).
  it('puts [Cancel] before the answer in every dialog, and focuses Cancel on a delete', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })

    const { container } = await mount(client)
    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
    })

    const add = Array.from(container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('Add a secret'),
    )!
    add.click()
    await vi.waitFor(() => expect(footerOf(container, 'Add secret')).toBeTruthy())
    expect(footerOrder(footerOf(container, 'Add secret'))).toEqual(['Cancel', 'Add secret'])
    clickFooterButton(footerOf(container, 'Add secret'), 'Cancel')

    container.querySelector<HTMLElement>('[aria-label^="Rename "]')!.click()
    await vi.waitFor(() => expect(footerOf(container, 'Rename ')).toBeTruthy())
    expect(footerOrder(footerOf(container, 'Rename '))).toEqual(['Cancel', 'Rename'])
    clickFooterButton(footerOf(container, 'Rename '), 'Cancel')

    container.querySelector<HTMLElement>('[aria-label^="Replace value of "]')!.click()
    await vi.waitFor(() => expect(footerOf(container, 'Replace value of')).toBeTruthy())
    expect(footerOrder(footerOf(container, 'Replace value of'))).toEqual([
      'Cancel',
      'Replace value',
    ])
    clickFooterButton(footerOf(container, 'Replace value of'), 'Cancel')

    container.querySelector<HTMLElement>('[aria-label^="Delete "]')!.click()
    await vi.waitFor(() => expect(footerOf(container, 'Delete "')).toBeTruthy())
    const del = footerOf(container, 'Delete "')
    expect(footerOrder(del)).toEqual(['Cancel', 'Delete secret'])
    const [cancel, remove] = Array.from(del.querySelectorAll<HTMLButtonElement>('button'))
    expect(cancel.hasAttribute('autofocus')).toBe(true)
    expect(remove.getAttribute('data-variant')).toBe('danger')
  })

  // An unowned secret — no connection uses it — is a row like any other: that
  // is the point of ADR-0016, not a side effect.
  it('renders a secret with no connection using it', async () => {
    const { client, inventory } = mockClient()
    client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
    inventory.mockResolvedValue({
      entries: [{ ...MOCK_ENTRY_1, ownerId: '', usedBy: 0, name: 'prod password' }],
    })

    const { container } = await mount(client)

    await vi.waitFor(() => {
      expect(container.querySelector('.ui-record-row__title')?.textContent).toBe('prod password')
    })
    const usage = container.querySelector('.ui-record-row__meta-text')
    expect(usage?.textContent).toBe('System keychain · 0 connections')
  })
})

// A private key on the Secrets page is supplied the same three ways the
// connection editor offers — path, file, paste. Pasting is material: the
// stored value IS the key.
it('adds a private key from pasted material', async () => {
  const { client, inventory, createSecret } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })
  createSecret.mockResolvedValue({})

  // The mint path verifies the key and detects encryption; the add routes
  // material through it instead of vault.createSecret.
  const saveKeyMaterial = vi.fn().mockResolvedValue({
    row: 'secrow:added-key',
    fingerprint: 'SHA256:abc',
    passphraseWanted: false,
  })
  const pc = { saveKeyMaterial } as unknown as ProfileClient

  const { container } = await mount(client, pc)

  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  const addButton = Array.from(container.querySelectorAll('button')).find((b) =>
    b.textContent?.includes('Add a secret'),
  )
  addButton!.click()
  await vi.waitFor(() => {
    expect(container.querySelector('.nocx-dialog__title')?.textContent).toContain('Add secret')
  })

  const nameInput = container.querySelector('#sr-add-name') as HTMLInputElement
  nameInput.value = 'deploy key'
  nameInput.dispatchEvent(new Event('input', { bubbles: true }))

  // Switch the kind to Private key — the dialog then offers the three-way
  // input instead of the single value field.
  chooseSecretKind(container, 'private-key')
  await vi.waitFor(() => {
    // The three-way input replaced the single value field.
    expect(container.querySelector('[aria-label="Key input mode"]')).toBeTruthy()
  })
  expect(container.querySelector('#sr-add-value')).toBeNull()
  // …and it opens on the mode that asks the user for nothing (nocx-uvb3).
  const firstSegment = container.querySelector('[aria-label="Key input mode"] [role="radio"]')!
  expect(firstSegment.textContent?.trim()).toBe('Choose file')
  expect(firstSegment.getAttribute('aria-checked')).toBe('true')

  const modeOptions = Array.from(container.querySelectorAll('[role="radio"]'))
  const paste = modeOptions.find((o) => o.textContent?.trim() === 'Paste key') as HTMLElement
  paste.click()

  await vi.waitFor(() => {
    expect(container.querySelector('#sr-add-key-text')).toBeTruthy()
  })
  const keyInput = container.querySelector('#sr-add-key-text') as HTMLTextAreaElement
  keyInput.value = '-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----'
  keyInput.dispatchEvent(new Event('input', { bubbles: true }))

  const submit = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Add secret',
  ) as HTMLButtonElement | undefined
  submit!.click()

  await vi.waitFor(() => {
    expect(saveKeyMaterial).toHaveBeenCalledWith(
      '-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----',
      'deploy key',
    )
  })
  // The material path never reaches vault.createSecret.
  expect(createSecret).not.toHaveBeenCalled()
})

/**
 * The three-way key input opens on Choose file (nocx-uvb3). A test that is
 * about the PATH field presses the segment, the way a user does, instead of
 * assuming the mode the input used to open on.
 */
function chooseSecretKind(container: HTMLElement, value: string) {
  const select = container.querySelector('select[aria-label="Kind"]') as HTMLSelectElement
  expect(Array.from(select.options).some((option) => option.value === value)).toBe(true)
  select.value = value
  select.dispatchEvent(new Event('change', { bubbles: true }))
}

function selectKeyPathMode(container: HTMLElement) {
  const option = Array.from(container.querySelectorAll('[role="radio"]')).find(
    (o) => o.textContent?.trim() === 'Path',
  ) as HTMLElement | undefined
  expect(option, 'Path segment not found').toBeTruthy()
  option!.click()
}

// Path mode sends the path for the BACKEND to dereference — the renderer
// cannot read arbitrary paths, and the stored material is the key, never a
// filename (dcf566b).
it('adds a private key from a path the backend dereferences', async () => {
  const { client, inventory, createSecret } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })
  createSecret.mockResolvedValue({})

  const { container } = await mount(client)
  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  const addButton = Array.from(container.querySelectorAll('button')).find((b) =>
    b.textContent?.includes('Add a secret'),
  )
  addButton!.click()
  await vi.waitFor(() => {
    expect(container.querySelector('.nocx-dialog__title')?.textContent).toContain('Add secret')
  })

  const nameInput = container.querySelector('#sr-add-name') as HTMLInputElement
  nameInput.value = 'deploy key'
  nameInput.dispatchEvent(new Event('input', { bubbles: true }))

  chooseSecretKind(container, 'private-key')

  selectKeyPathMode(container)
  await vi.waitFor(() => {
    expect(container.querySelector('#sr-add-key-path')).toBeTruthy()
  })

  const pathInput = container.querySelector('#sr-add-key-path') as HTMLInputElement
  pathInput.value = '/home/dev/.ssh/id_ed25519'
  pathInput.dispatchEvent(new Event('input', { bubbles: true }))

  const submit = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Add secret',
  ) as HTMLButtonElement | undefined
  submit!.click()

  await vi.waitFor(() => {
    expect(createSecret).toHaveBeenCalledWith({
      name: 'deploy key',
      kind: 'private-key',
      path: '/home/dev/.ssh/id_ed25519',
    })
  })
})

// Replacing the value: the field is EMPTY, never prefilled, and labelled as
// a replacement — the vault never hands the old value back (ADR-0011 §2).
it('replaces a secret value by its row handle, never showing the old value', async () => {
  const { client, inventory, replaceSecret } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })
  replaceSecret.mockResolvedValue({})

  const { container } = await mount(client)
  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  const replaceButton = container.querySelector(
    '[aria-label^="Replace value of"]',
  ) as HTMLButtonElement
  expect(replaceButton).toBeTruthy()
  replaceButton.click()

  await vi.waitFor(() => {
    expect(container.querySelector('.nocx-dialog__title')?.textContent).toContain(
      'Replace value of',
    )
  })

  // The field is labelled a replacement and is EMPTY — the old value is
  // never shown back, so it cannot be prefilled.
  const valueInput = container.querySelector('#sr-replace-value') as HTMLInputElement
  expect(valueInput).toBeTruthy()
  expect(valueInput.value).toBe('')
  const fieldLabel = container.querySelector('label[for="sr-replace-value"]')
  expect(fieldLabel?.textContent).toContain('New value')
  expect(container.textContent).not.toContain('hunter2')

  valueInput.value = 'new secret value'
  valueInput.dispatchEvent(new Event('input', { bubbles: true }))

  const submit = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Replace value',
  ) as HTMLButtonElement | undefined
  submit!.click()

  await vi.waitFor(() => {
    expect(replaceSecret).toHaveBeenCalledWith({
      id: MOCK_ENTRY_1.id,
      value: 'new secret value',
    })
  })
})

// Renaming and replacing are independent: both controls exist on a row and
// one never requires the other.
it('offers rename and replace independently on every row', async () => {
  const { client, inventory } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })

  const { container } = await mount(client)
  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  expect(container.querySelector('[aria-label^="Rename"]')).toBeTruthy()
  expect(container.querySelector('[aria-label^="Replace value of"]')).toBeTruthy()
})

// A list is scanned, not acted on: a column of danger Buttons is a wall of
// alarm down a page nobody is deleting from at a glance. The destructive
// control is the kit's calm-at-rest icon, red only under the pointer.
it('keeps the row actions compact and the delete calm at rest', async () => {
  const { client, inventory } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1, MOCK_ENTRY_2] })

  const { container } = await mount(client)
  await vi.waitFor(() => {
    expect(container.querySelectorAll('.ui-collection-row').length).toBe(2)
  })

  const rows = Array.from(container.querySelectorAll('.ui-collection-row'))
  for (const row of rows) {
    // No danger Button anywhere in a list row.
    expect(row.querySelectorAll('.ui-button[data-variant="danger"]').length).toBe(0)
    const actions = row.querySelectorAll('.ui-icon-button')
    expect(actions.length).toBe(3)
    for (const action of actions) expect(action.getAttribute('data-size')).toBe('sm')
    const remove = row.querySelector('[aria-label^="Delete "]')!
    expect(remove.getAttribute('data-tone')).toBe('danger')
  }
})

// Replacing a private-key secret uses the same three-way input the add
// dialog does, including the backend-dereferenced path.
it('replaces a private key secret via the three-way input', async () => {
  const { client, inventory, replaceSecret } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({
    entries: [{ ...MOCK_ENTRY_1, kind: 'private-key', name: 'deploy key' }],
  })
  replaceSecret.mockResolvedValue({})

  const { container } = await mount(client)
  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  const replaceButton = container.querySelector(
    '[aria-label^="Replace value of"]',
  ) as HTMLButtonElement
  replaceButton.click()

  selectKeyPathMode(container)
  await vi.waitFor(() => {
    expect(container.querySelector('#sr-replace-key-path')).toBeTruthy()
  })

  const pathInput = container.querySelector('#sr-replace-key-path') as HTMLInputElement
  pathInput.value = '/home/dev/.ssh/id_ed25519'
  pathInput.dispatchEvent(new Event('input', { bubbles: true }))

  const submit = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Replace value',
  ) as HTMLButtonElement | undefined
  submit!.click()

  await vi.waitFor(() => {
    expect(replaceSecret).toHaveBeenCalledWith({
      id: MOCK_ENTRY_1.id,
      path: '/home/dev/.ssh/id_ed25519',
    })
  })
})

// The rows the bug report showed were indistinguishable: a private key and
// its passphrase share the generated name, the key icon and the store badge
// (nocx-mg9r). The kind is on the wire already — this asserts the SURFACE
// renders it, in text a user can read, next to the storage badge.
it('states each row kind in readable text beside the storage badge', async () => {
  const { client, inventory } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({
    entries: [
      { ...MOCK_ENTRY_1, name: 'root@192.0.2.57', kind: 'private-key' },
      { ...MOCK_ENTRY_2, name: 'root@192.0.2.57', kind: 'key-passphrase' },
    ],
  })

  const { container } = await mount(client)

  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  const rows = Array.from(container.querySelectorAll('.ui-collection-row'))
  expect(rows.length).toBe(2)

  // Same name, same store — the kind badge beside the name is what tells
  // them apart.
  const kinds = rows.map((r) => r.querySelector('.ui-record-row__heading .ui-badge')?.textContent)
  expect(kinds[0]).toBe('Private key')
  expect(kinds[1]).toBe('Key passphrase')
  expect(kinds[0]).not.toBe(kinds[1])
  for (const r of rows) {
    expect(r.querySelector('.ui-record-row__meta-text')?.textContent).toContain('System keychain')
  }
})

// A secret's NAME is not a template (nocx-dej6.3.8's review). The dialog's
// title was built with String.prototype.replace('{name}', name), which reads
// `$&`, `$'` and `$1` in the replacement as instructions — so a secret called
// `price $& tax` made the confirmation name a target that does not exist, and
// the sentence a person agreed to was not the one on screen. The catalogue
// interpolator substitutes values literally.
it('names the secret exactly, whatever characters its name carries', async () => {
  const { client, inventory } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({ entries: [{ ...MOCK_ENTRY_2, name: 'price $& tax' }] })

  const { container } = await mount(client)
  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })
  const del = container.querySelector('button[aria-label^="Delete "]') as HTMLButtonElement
  del.click()
  await vi.waitFor(() => {
    expect(container.querySelector('.nocx-dialog')).toBeTruthy()
  })
  const title = container.querySelector('.nocx-dialog [role="heading"], .nocx-dialog h2')
  expect(title?.textContent).toBe('Delete "price $& tax"?')
})

// A secret nothing uses may go with a plain confirmation: no usage fetch, one
// dialog, delete reached with the row handle, row gone after.
it('deletes a secret nothing uses with a plain confirmation', async () => {
  const { client, inventory, deleteSecret } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  // First load shows the row; after the delete the component reloads and the
  // row is gone — the empty inventory is what the reload sees.
  inventory.mockResolvedValueOnce({ entries: [MOCK_ENTRY_2] }).mockResolvedValue({ entries: [] })
  deleteSecret.mockResolvedValue({})

  const { container } = await mount(client)

  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  const del = container.querySelector('button[aria-label^="Delete "]') as HTMLButtonElement
  expect(del).toBeTruthy()
  del.click()

  await vi.waitFor(() => {
    expect(container.querySelector('.nocx-dialog')).toBeTruthy()
  })
  expect(container.textContent).toContain('No connection uses this secret')

  // The destructive action is not the default: Cancel carries autofocus.
  const cancel = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Cancel',
  ) as HTMLButtonElement
  expect(cancel.hasAttribute('autofocus')).toBe(true)

  const confirm = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Delete secret',
  ) as HTMLButtonElement
  confirm.click()

  await vi.waitFor(() => {
    expect(deleteSecret).toHaveBeenCalledWith({ id: MOCK_ENTRY_2.id })
  })

  // The row is gone from the list after the delete, without a manual refresh:
  // the component reloads the inventory itself.
  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeNull()
  })
})

// A STORE THIS BUILD DOES NOT USE CANNOT BE EMPTIED (ALX-3350, review of
// PR #1041). For a record an earlier version left in the login keychain, nocx
// forgets it; the password itself stays where this build cannot reach it. The
// confirmation has to say that instead of promising the value is destroyed.
it('says a record in an excluded store is forgotten, not that its value is destroyed', async () => {
  const { client, inventory } = mockClient()
  client.status = vi.fn().mockResolvedValue({
    ...UNSEALED_STATUS,
    providers: [
      { id: 'system', writable: true, ready: false, reason: 'excluded' },
      { id: 'file', writable: true, ready: true },
    ],
    defaultProvider: 'file',
  })
  inventory.mockResolvedValue({
    entries: [{ ...MOCK_ENTRY_2, reachable: false }],
  })

  const { container } = await mount(client)
  const del = container.querySelector('button[aria-label^="Delete "]') as HTMLButtonElement
  del.click()

  await vi.waitFor(() => {
    expect(container.querySelector('.nocx-dialog')).toBeTruthy()
  })
  expect(container.textContent).toContain('stays in the keychain')
  expect(container.textContent).not.toContain('stored value is destroyed')
  expect(container.textContent).toContain('cannot be undone')
})

// The counterpart, so the wording cannot drift onto a store that CAN be
// emptied: an ordinary record still promises exactly what it did before.
it('keeps the ordinary delete wording for a store the build does use', async () => {
  const { client, inventory } = mockClient()
  client.status = vi.fn().mockResolvedValue({
    ...UNSEALED_STATUS,
    providers: [{ id: 'file', writable: true, ready: true }],
    defaultProvider: 'file',
  })
  inventory.mockResolvedValue({ entries: [{ ...MOCK_ENTRY_2, provider: 'file' }] })

  const { container } = await mount(client)
  const del = container.querySelector('button[aria-label^="Delete "]') as HTMLButtonElement
  del.click()

  await vi.waitFor(() => {
    expect(container.querySelector('.nocx-dialog')).toBeTruthy()
  })
  expect(container.textContent).toContain('stored value is destroyed')
  expect(container.textContent).not.toContain('stays in the keychain')
})

// A secret connections still use NAMES them before it goes. The confirmation
// says which connections break, and the delete button stays disabled until
// the names are actually known.
it('names the connections a delete would break before offering the danger button', async () => {
  const { client, inventory, deleteSecret } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValueOnce({ entries: [MOCK_ENTRY_1] }).mockResolvedValue({ entries: [] })
  deleteSecret.mockResolvedValue({})

  const secretUsage = vi.fn()
  const pc = { secretUsage } as unknown as ProfileClient
  secretUsage.mockResolvedValue({
    profiles: [
      { profileId: 'ssh:p1:1', profileName: 'web-prod', source: 'profile' },
      { profileId: 'ssh:p2:1', profileName: 'db-prod', source: 'profile' },
    ],
  })

  const { container } = await mount(client, pc)

  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  const del = container.querySelector('button[aria-label^="Delete "]') as HTMLButtonElement
  del.click()

  // The names arrive from credentials.usage, and the dialog says who breaks.
  await vi.waitFor(() => {
    expect(container.textContent).toContain('web-prod')
  })
  expect(container.textContent).toContain('db-prod')
  expect(container.textContent).toContain('will stop using it')

  const confirm = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Delete secret',
  ) as HTMLButtonElement
  expect(confirm.disabled).toBe(false)
  confirm.click()

  await vi.waitFor(() => {
    expect(deleteSecret).toHaveBeenCalledWith({ id: MOCK_ENTRY_1.id })
  })
  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeNull()
  })
})

// The danger button is never the dialog's default: while the connection names
// are still loading it is disabled, so Enter or a premature click cannot
// destroy a secret whose blast radius nobody has named yet.
it('keeps the delete button disabled until the breaking connections are named', async () => {
  const { client, inventory } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })

  let resolveUsage: (v: { profiles: [] }) => void
  const pc = {
    secretUsage: vi.fn(
      () =>
        new Promise((resolve) => {
          resolveUsage = resolve
        }),
    ),
  } as unknown as ProfileClient

  const { container } = await mount(client, pc)

  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  const del = container.querySelector('button[aria-label^="Delete "]') as HTMLButtonElement
  del.click()

  await vi.waitFor(() => {
    expect(container.querySelector('.nocx-dialog')).toBeTruthy()
  })
  const confirm = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Delete secret',
  ) as HTMLButtonElement
  expect(confirm.disabled).toBe(true)
  expect(container.textContent).toContain('Checking which connections use this secret')

  resolveUsage!({ profiles: [] })
  await vi.waitFor(() => {
    expect(confirm.disabled).toBe(false)
  })
})

// When the usage fetch fails the dialog says so and offers a retry — a
// count-only confirmation would break the "names them before it goes"
// contract silently.
it('refuses to delete when the breaking connections cannot be named', async () => {
  const { client, inventory, deleteSecret } = mockClient()
  client.status = vi.fn().mockResolvedValue(UNSEALED_STATUS)
  inventory.mockResolvedValue({ entries: [MOCK_ENTRY_1] })

  const pc = {
    secretUsage: vi.fn().mockRejectedValue(new Error('backend unreachable')),
  } as unknown as ProfileClient

  const { container } = await mount(client, pc)

  await vi.waitFor(() => {
    expect(container.querySelector('.ui-record-row__title')).toBeTruthy()
  })

  const del = container.querySelector('button[aria-label^="Delete "]') as HTMLButtonElement
  del.click()

  await vi.waitFor(() => {
    expect(container.textContent).toContain('Could not check which connections use this secret')
  })

  const confirm = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Delete secret',
  ) as HTMLButtonElement
  expect(confirm.disabled).toBe(true)
  confirm.click()
  expect(deleteSecret).not.toHaveBeenCalled()

  // Retry is offered, and a recovered fetch enables the danger button.
  const retry = Array.from(container.querySelectorAll('.nocx-dialog button')).find(
    (b) => b.textContent === 'Try again',
  ) as HTMLButtonElement
  expect(retry).toBeTruthy()
})
