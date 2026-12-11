/**
 * SecretsSection — vault contents page, one row per stored value.
 *
 * Replaces the old CredentialsSection. Shows a permanent explanation line,
 * then the vault inventory when unsealed, or a locked state when sealed.
 *
 * The secret owns its name (ADR-0016): each row renders the vault's name for
 * the secret — never derived, never blank, never a reference — and the page
 * offers Add (the user is asked for the name) and Rename. A secret with no
 * connection using it is a row like any other; that is the point of the ADR.
 *
 * No Reveal, no Copy of a stored value. Settlement: ADR-0011 §2 and
 * vault design §3.1.
 */
import { For, Show, Switch, Match, createSignal, createEffect, on, onMount } from 'solid-js'
import { Button } from './ui/button'
import { IconButton } from './ui/icon-button'
import { EmptyState } from './ui/empty-state'
import { CollectionView } from './ui/collection-view'
import { Dialog } from './ui/dialog'
import { RecordRow } from './ui/record-row'
import { Stack } from './ui/stack'
import { TextField } from './ui/text-field'
import { Select } from './ui/select'
import { SecretValueField, type SecretValueFieldAction } from './ui/secret-value-field'
import { createFormValidation, required } from './ui/validation'
import { createSubmitGate } from './ui/submit-gate'
import { KeyIcon, LockIcon, PencilIcon, ResetIcon, TrashIcon } from './ui/icons'
import {
  DEFAULT_KEY_MODE,
  KeyMaterialInput,
  KeyPassphrasePrompt,
  suppliesMaterial,
} from './key-material-input'
import type { KeyInputMode } from './key-material-input'
import { showToast } from './ui/toast'
import { t, tPlural } from './i18n/locale-model'
import type { VaultClient, InventoryEntry, VaultCreateSecretParams } from './vault-client'
import { storeIsOutOfPlay, type VaultController } from './vault'
import type { DialogClient } from './dialog-client'
import type { ProfileClient } from './profiles'
import { log } from './log'
export interface SecretsSectionProps {
  vaultClient: VaultClient
  vaultController: VaultController
  /** Native dialog capability (dialog.*). Absent in the dev-web harness and
   *  in tests; the surfaces then degrade to typing paths by hand. */
  dialogClient?: DialogClient
  /** Connection usage (secrets.usage). Needed to NAME the connections a
   *  delete would break — the delete confirmation says which connections
   *  stop working before anything is deleted. */
  profileClient?: ProfileClient
  /** "Add a secret" asked for from outside the page — the prompt's '@'
   *  picker. A counter, not a flag, for the same reason the Connections
   *  page uses one: the request has to work the second time too, and a
   *  boolean needs a reset both sides must remember. Zero = nobody asked. */
  addSecretRequest?: number
  /** The name to prefill when that request fires — the word typed after
   *  '@'. Almost always the name they were reaching for, and asking them to
   *  type it a second time is the kind of friction that makes people give
   *  up on the vault. */
  addSecretName?: string
  /** The value to prefill with it — what the field the person pressed the
   *  lock over was holding (nocx-3o0ed.6). Empty for a request that has no
   *  value to carry ('@' → "Add a secret…", where the value is precisely
   *  what does not exist yet), which is the form's own default, so a caller
   *  without one changes nothing. Nothing here reads the value: it is
   *  carried, never inspected (nocx-0khco). */
  addSecretValue?: string
}

type LoadState =
  | { kind: 'loading' }
  | { kind: 'loaded'; entries: InventoryEntry[] }
  | { kind: 'empty' }
  | { kind: 'error'; message: string }

// What the material is, in words a user reads. The wire vocabulary is closed
// (registry spec §4.1) — a new kind is an addition here, never a degradation
// into the raw token. The badge is how two rows with the same name and store
// (a private key and its passphrase) stay distinguishable (nocx-mg9r).
const KIND_LABELS: Record<string, string> = {
  password: 'Password',
  'key-passphrase': 'Key passphrase',
  'private-key': 'Private key',
  'public-key': 'Public key',
  'otp-seed': 'OTP seed',
}

const STORE_LABELS: Record<string, string> = {
  system: 'System keychain',
  file: 'Encrypted nocx storage',
}

/** What the secret's material IS, in the catalogue's words. `KIND_LABELS` is
 *  the English table the wire vocabulary is written in; a row reads the same
 *  key the Add dialog offers, so the two cannot name one kind two ways —
 *  and `t()` is what makes the word Russian (ALX-3571). */
function kindLabel(kind: string): string {
  switch (kind) {
    case 'password':
      return t('secrets.add.kindPassword', 'Password')
    case 'key-passphrase':
      return t('secrets.add.kindKeyPassphrase', 'Key passphrase')
    case 'private-key':
      return t('secrets.add.kindPrivateKey', 'Private key')
    case 'public-key':
      return t('secrets.kindPublicKey', 'Public key')
    case 'otp-seed':
      return t('secrets.kindOtpSeed', 'OTP seed')
    case 'sudo-password':
      return t('secrets.add.kindSudoPassword', 'Sudo password')
    default:
      return KIND_LABELS[kind] ?? kind
  }
}

/** The row's descriptive line: which store holds it, and what uses it. The
 *  store is a fact about the record rather than a badge of its own (a record
 *  has ONE kind badge, and that is what the material IS). */
function rowMeta(entry: InventoryEntry): string {
  const store = t(`secrets.store.${entry.provider}`, STORE_LABELS[entry.provider] ?? entry.provider)
  const usage = entry.sudoBinding
    ? `${entry.sudoBinding.account}@${entry.sudoBinding.host.includes(':') ? `[${entry.sudoBinding.host}]` : entry.sudoBinding.host}:${entry.sudoBinding.port}`
    : tPlural('secrets.row.connections', entry.usedBy, '{count} connection')
  return `${store} · ${usage}`
}
// The kinds a user can create on this page. The wire vocabulary is closed and
// wider; this page offers the kinds people can enter here. Private keys are
// supplied three ways (path / file / paste) through KeyMaterialInput — the
// same vocabulary the connection editor uses.
const ADD_KINDS = [
  { value: 'password', tKey: 'secrets.add.kindPassword', tFallback: 'Password' },
  { value: 'sudo-password', tKey: 'secrets.add.kindSudoPassword', tFallback: 'Sudo password' },
  {
    value: 'key-passphrase',
    tKey: 'secrets.add.kindKeyPassphrase',
    tFallback: 'Key passphrase',
  },
  { value: 'private-key', tKey: 'secrets.add.kindPrivateKey', tFallback: 'Private key' },
] as const

type AddKind = (typeof ADD_KINDS)[number]['value']

export function SecretsSection(props: SecretsSectionProps) {
  const [loadState, setLoadState] = createSignal<LoadState>({ kind: 'loading' })

  // Add-secret dialog state. The value input depends on the kind: passwords
  // and passphrases take a single field; a private key takes the three-way
  // input (path / file / paste) shared with the connection editor.
  const [addOpen, setAddOpen] = createSignal(false)
  // The outside request ('@' → "Add a secret…").
  createEffect(
    on(
      () => props.addSecretRequest ?? 0,
      (n) => {
        if (n > 0) openAdd(props.addSecretName ?? '', props.addSecretValue ?? '')
      },
    ),
  )
  const [addName, setAddName] = createSignal('')
  const [addKind, setAddKind] = createSignal<AddKind>('password')
  const [addValue, setAddValue] = createSignal('')
  const [sudoHost, setSudoHost] = createSignal('')
  const [sudoPort, setSudoPort] = createSignal('22')
  const [sudoAccount, setSudoAccount] = createSignal('')
  const [sudoValueAction, setSudoValueAction] = createSignal<SecretValueFieldAction>()
  const [keyPassphraseAsk, setKeyPassphraseAsk] = createSignal<{
    keyRow: string
    keyName: string
    passphraseName: string
    resolve: (outcome: { saved: boolean; row?: string }) => void
  } | null>(null)
  const askKeyPassphrase = (
    keyRow: string,
    keyName: string,
    passphraseName: string,
  ): Promise<{ saved: boolean; row?: string }> =>
    new Promise((resolve) => setKeyPassphraseAsk({ keyRow, keyName, passphraseName, resolve }))
  const [addKeyMode, setAddKeyMode] = createSignal<KeyInputMode>(DEFAULT_KEY_MODE)
  const [addKeyMaterial, setAddKeyMaterial] = createSignal('')
  const [addKeyPath, setAddKeyPath] = createSignal('')
  const [addBusy, setAddBusy] = createSignal(false)
  const addValidation = createFormValidation(
    {
      name: () => required('Name')(addName()),
      value: () =>
        addKind() === 'private-key'
          ? suppliesMaterial(addKeyMode())
            ? required('Key')(addKeyMaterial())
            : required('Path')(addKeyPath())
          : addKind() === 'sudo-password'
            ? undefined
            : required('Value')(addValue()),
      host: () =>
        addKind() === 'sudo-password'
          ? required(t('secrets.field.host', 'Host'))(sudoHost())
          : undefined,
      account: () =>
        addKind() === 'sudo-password'
          ? required(t('secrets.field.account', 'Account'))(sudoAccount())
          : undefined,
      port: () => {
        if (addKind() !== 'sudo-password') return undefined
        const port = sudoPort().trim()
        if (!/^\d+$/.test(port) || Number(port) < 1 || Number(port) > 65535) {
          return t('secrets.field.invalidPort', 'Enter an SSH port from 1 to 65535.')
        }
        return undefined
      },
    },
    // The key material editor's focusable inputs carry the mode's suffix
    // (`sr-add-key-path` / `sr-add-key-text`); in file or secret mode there is
    // no text control to focus, and the gate says so rather than pretend.
    {
      controlId: (field) => {
        if (field === 'name') return 'sr-add-name'
        if (field !== 'value') return `sr-sudo-${field}`
        if (addKind() !== 'private-key') return 'sr-add-value'
        if (addKeyMode() === 'path') return 'sr-add-key-path'
        if (addKeyMode() === 'material') return 'sr-add-key-text'
        return undefined
      },
    },
  )
  const addGate = createSubmitGate(addValidation)

  // Replace-value dialog state — the row being replaced, addressed by its
  // opaque handle, never by a secret reference (nocx-jb20.1). The value
  // field is EMPTY on open and labelled as a replacement: the vault never
  // hands the old value back (ADR-0011 §2), so this is "write a new one",
  // not "edit the value".
  const [replaceTarget, setReplaceTarget] = createSignal<InventoryEntry | null>(null)
  const [replaceValue, setReplaceValue] = createSignal('')
  const [replaceKeyMode, setReplaceKeyMode] = createSignal<KeyInputMode>(DEFAULT_KEY_MODE)
  const [replaceKeyMaterial, setReplaceKeyMaterial] = createSignal('')
  const [replaceKeyPath, setReplaceKeyPath] = createSignal('')
  const [replaceBusy, setReplaceBusy] = createSignal(false)
  const replaceValidation = createFormValidation(
    {
      value: () => {
        const entry = replaceTarget()
        if (!entry) return undefined
        if (entry.kind === 'private-key') {
          return suppliesMaterial(replaceKeyMode())
            ? required('New key')(replaceKeyMaterial())
            : required('Path')(replaceKeyPath())
        }
        return required('New value')(replaceValue())
      },
    },
    {
      controlId: (field) => {
        if (replaceTarget()?.kind === 'private-key') {
          if (replaceKeyMode() === 'path') return 'sr-replace-key-path'
          if (replaceKeyMode() === 'material') return 'sr-replace-key-text'
          return undefined
        }
        return field === 'value' ? 'sr-replace-value' : field
      },
    },
  )
  const replaceGate = createSubmitGate(replaceValidation)

  // Rename dialog state — the row being renamed, addressed by its opaque
  // handle, never by a secret reference (nocx-jb20.1).
  const [renameTarget, setRenameTarget] = createSignal<InventoryEntry | null>(null)
  const [renameName, setRenameName] = createSignal('')

  // Delete-secret dialog state — the row being deleted, addressed by its
  // opaque handle (nocx-jb20.1). A secret that connections still use names
  // them before anything can be deleted; a secret nothing uses goes with a
  // plain confirmation. The delete button is never the dialog's default
  // action — Cancel is (ui/README: "Enter must not fire a destructive
  // confirmation").
  const [deleteTarget, setDeleteTarget] = createSignal<InventoryEntry | null>(null)
  // Whether the record being deleted lives in a store this build declares out of
  // play (design D10). Such a record can be forgotten, never emptied, and the
  // confirmation has to say which of the two it is (ALX-3350).
  const deleteOutOfPlay = () => {
    const entry = deleteTarget()
    return entry !== null && storeIsOutOfPlay(props.vaultController.status(), entry.provider)
  }
  const [deleteBusy, setDeleteBusy] = createSignal(false)
  // Connection names for the target secret. null while loading,
  // [] once loaded with nothing to name. Only fetched for rows in use — a
  // plain confirmation for a secret nothing uses.
  const [deleteNames, setDeleteNames] = createSignal<string[] | null>(null)
  const [deleteNamesError, setDeleteNamesError] = createSignal<string | null>(null)
  const [renameBusy, setRenameBusy] = createSignal(false)
  const renameValidation = createFormValidation(
    { name: () => required('Name')(renameName()) },
    { controlId: (field) => (field === 'name' ? 'sr-rename-name' : field) },
  )
  const renameGate = createSubmitGate(renameValidation)

  const [filter, setFilter] = createSignal('')

  /** The rows the filter leaves. Matching on the name alone: it is the thing
   *  the user typed and the only field they chose. */
  const visibleEntries = () => {
    const st = loadState()
    if (st.kind !== 'loaded') return [] as InventoryEntry[]
    const q = filter().trim().toLowerCase()
    if (!q) return st.entries
    return st.entries.filter((e) => e.name.toLowerCase().includes(q))
  }

  const status = () => props.vaultController.status()

  async function load(): Promise<void> {
    setLoadState({ kind: 'loading' })
    try {
      const inv = await props.vaultClient.inventory()
      if (inv.entries.length === 0) {
        setLoadState({ kind: 'empty' })
      } else {
        setLoadState({ kind: 'loaded', entries: inv.entries })
      }
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to load secrets', { message })
      showToast({
        level: 'danger',
        message: `${t('secrets.load.failedHead', 'Could not load secrets:')} ${message}`,
      })
      setLoadState({ kind: 'error', message })
    }
  }

  // Refresh status on mount. The createEffect on status() below handles
  // loading inventory once the vault state is known.
  onMount(() => {
    void props.vaultController.refresh()
  })

  // Load inventory when the vault transitions to unsealed.
  createEffect(() => {
    const s = status()
    if (s && s.state === 'unsealed') {
      void load()
    }
  })

  function openAdd(prefillName = '', prefillValue = ''): void {
    addValidation.reset()
    setAddName(prefillName)
    setAddKind('password')
    setSudoHost('')
    setSudoPort('22')
    setSudoAccount('')
    setSudoValueAction(undefined)
    // The value the caller is holding, or the empty field this form has
    // always opened with. The page's own "+ Add a secret" passes neither and
    // is unchanged; a caller with a value hands over the WHOLE of it, and
    // the kind stays 'password' — the shape of the value decides nothing.
    setAddValue(prefillValue)
    setAddKeyMode(DEFAULT_KEY_MODE)
    setAddKeyMaterial('')
    setAddKeyPath('')
    setAddOpen(true)
  }

  function closeAdd(): void {
    if (addBusy()) return
    setSudoValueAction(undefined)
    setAddOpen(false)
  }

  function invokeAdd(): void {
    if (addKind() === 'sudo-password') sudoValueAction()?.invoke()
    else void submitAdd()
  }

  async function submitAdd(sudoValue?: string): Promise<void> {
    // The gate refuses: every failing field is revealed, the first is
    // focused, and the count is announced through the toast region.
    if (!(await addGate())) {
      if (sudoValue !== undefined)
        throw new Error(t('secrets.add.checkBinding', 'Check the secret name and SSH binding.'))
      return
    }
    setAddBusy(true)
    try {
      // A private key in path mode is dereferenced by the BACKEND at save.
      const params: VaultCreateSecretParams = {
        name: addName().trim(),
        kind: addKind(),
      }
      if (params.kind === 'sudo-password') {
        params.sudoBinding = {
          host: sudoHost().trim(),
          port: Number(sudoPort()),
          account: sudoAccount().trim(),
        }
        params.value = sudoValue
      } else if (addKind() === 'private-key' && !suppliesMaterial(addKeyMode())) {
        params.path = addKeyPath().trim()
      } else if (addKind() === 'private-key') {
        params.value = addKeyMaterial()
      } else {
        params.value = addValue()
      }
      // An encrypted private key needs its passphrase stored with it: mint
      // through the same verified path the connection editor uses, and ask
      // for the passphrase when the backend reports the key is locked. A
      // cancelled or wrong passphrase aborts the add — the key is not
      if (addKind() === 'private-key' && suppliesMaterial(addKeyMode())) {
        const pc = props.profileClient
        if (!pc) {
          setAddOpen(false)
          showToast({
            level: 'danger',
            message: t('secrets.add.noPrivateKeyHere', 'This window cannot add a private key.'),
          })
          void load()
          return
        }
        const minted = await pc.saveKeyMaterial(addKeyMaterial(), addName().trim())
        if (minted.passphraseWanted) {
          const outcome = await askKeyPassphrase(
            minted.row,
            addName().trim(),
            `Passphrase for ${addName().trim()}`,
          )
          if (!outcome.saved) {
            setAddOpen(false)
            showToast({
              level: 'info',
              message: `${t('secrets.add.keyNoPassphraseHead', 'Key added without a passphrase —')} ${t('secrets.add.keyNoPassphraseTail', 'a connection using it will ask for one.')}`,
            })
            void load()
            return
          }
        }
      } else {
        await props.vaultClient.createSecret(params)
      }
      setSudoValueAction(undefined)
      setAddOpen(false)
      showToast({
        level: 'success',
        message: `${t('secrets.add.doneHead', 'Added')} "${addName().trim()}"`,
      })
      void load()
    } catch (err) {
      if (sudoValue !== undefined) throw err
      const message = (err as Error).message
      log.error('Failed to add secret', { message })
      showToast({
        level: 'danger',
        message: `${t('secrets.add.failedHead', 'Could not add secret:')} ${message}`,
      })
    } finally {
      setAddBusy(false)
    }
  }

  function openReplace(entry: InventoryEntry): void {
    replaceValidation.reset()
    setReplaceTarget(entry)
    setReplaceValue('')
    setReplaceKeyMode(DEFAULT_KEY_MODE)
    setReplaceKeyMaterial('')
    setReplaceKeyPath('')
  }

  function closeReplace(): void {
    if (replaceBusy()) return
    setReplaceTarget(null)
  }

  async function submitReplace(): Promise<void> {
    const entry = replaceTarget()
    if (!entry) return
    if (!(await replaceGate())) return
    setReplaceBusy(true)
    try {
      // The reference does not change: replaceSecret writes the new material
      // under the same SecretID, so every connection using the secret keeps
      // working (the backend guarantees it; the renderer never sees the id).
      const params: { id: string; value?: string; path?: string } = { id: entry.id }
      if (entry.kind === 'private-key' && !suppliesMaterial(replaceKeyMode())) {
        params.path = replaceKeyPath().trim()
      } else if (entry.kind === 'private-key') {
        params.value = replaceKeyMaterial()
      } else {
        params.value = replaceValue()
      }
      await props.vaultClient.replaceSecret(params)
      setReplaceTarget(null)
      showToast({
        level: 'success',
        message: `${t('secrets.replace.doneHead', 'Replaced the value of')} "${entry.name}"`,
      })
      void load()
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to replace secret', { message })
      showToast({
        level: 'danger',
        message: `${t('secrets.replace.failedHead', 'Could not replace the value:')} ${message}`,
      })
    } finally {
      setReplaceBusy(false)
    }
  }

  function openRename(entry: InventoryEntry): void {
    renameValidation.reset()
    setRenameTarget(entry)
    setRenameName(entry.name)
  }

  function closeRename(): void {
    if (renameBusy()) return
    setRenameTarget(null)
  }

  async function submitRename(): Promise<void> {
    const entry = renameTarget()
    if (!entry) return
    if (!(await renameGate())) return
    setRenameBusy(true)
    try {
      await props.vaultClient.renameSecret({ id: entry.id, name: renameName().trim() })
      setRenameTarget(null)
      showToast({
        level: 'success',
        message: `${t('secrets.rename.doneHead', 'Renamed to')} "${renameName().trim()}"`,
      })
      void load()
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to rename secret', { message })
      showToast({
        level: 'danger',
        message: `${t('secrets.rename.failedHead', 'Could not rename secret:')} ${message}`,
      })
    } finally {
      setRenameBusy(false)
    }
  }

  function openDelete(entry: InventoryEntry): void {
    setDeleteTarget(entry)
    setDeleteBusy(false)
    setDeleteNamesError(null)
    if (entry.usedBy > 0) {
      // The confirmation must NAME the connections this breaks before
      // anything can be deleted — the count alone is not the feature.
      setDeleteNames(null)
      void loadDeleteNames(entry)
    } else {
      setDeleteNames([])
    }
  }

  async function loadDeleteNames(entry: InventoryEntry): Promise<void> {
    setDeleteNames(null)
    setDeleteNamesError(null)
    const pc = props.profileClient
    if (!pc) {
      setDeleteNamesError('this window cannot check which connections use the secret')
      return
    }
    try {
      const { profiles: refs } = await pc.secretUsage(entry.id)
      setDeleteNames(refs.map((r) => r.profileName).filter(Boolean))
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to load connection usage for the delete confirmation', { message })
      setDeleteNamesError(message)
    }
  }

  function closeDelete(): void {
    if (deleteBusy()) return
    setDeleteTarget(null)
  }

  async function submitDelete(): Promise<void> {
    const entry = deleteTarget()
    if (!entry) return
    setDeleteBusy(true)
    try {
      await props.vaultClient.deleteSecret({ id: entry.id })
      setDeleteTarget(null)
      showToast({
        level: 'success',
        message: `${t('secrets.delete.doneHead', 'Deleted')} "${entry.name}"`,
      })
      // The row is gone from the list without a manual refresh.
      void load()
    } catch (err) {
      const message = (err as Error).message
      log.error('Failed to delete secret', { message })
      showToast({
        level: 'danger',
        message: `${t('secrets.delete.failedHead', 'Could not delete secret:')} ${message}`,
      })
    } finally {
      setDeleteBusy(false)
    }
  }

  return (
    <div class="sr-root">
      {/* A Switch, not nested Shows. The nested form made a missing case
          invisible: `uninitialized` fell through every branch and the page
          rendered nothing at all — a blank panel, no heading, no plate — and
          so did `loading` and `error`. Only `sealed`, `empty` and `loaded`
          were ever named, because before the vault could be reset there was
          no easy way to reach the others with this page open. A Switch makes
          the set of states something you have to look at. */}
      <Switch
        fallback={
          <EmptyState icon={<KeyIcon />} title={t('secrets.loading', 'Loading secrets…')} />
        }
      >
        <Match when={status()?.state === 'uninitialized'}>
          <EmptyState
            icon={<LockIcon />}
            title={t('secrets.unset.title', 'Protection is not set up yet')}
            description={t(
              'secrets.unset.desc',
              'nocx has nowhere to keep passwords until protection is set up. Nothing is stored, and nothing is lost.',
            )}
            action={
              <Button variant="primary" onClick={() => props.vaultController.openSetup()}>
                {t('secrets.unset.action', 'Set up protection')}
              </Button>
            }
          />
        </Match>

        <Match when={status()?.state === 'sealed'}>
          <EmptyState
            icon={<LockIcon />}
            title={t('secrets.locked.title', 'Vault is locked')}
            description={t('secrets.locked.desc', 'Unlock the vault to see what secrets it holds.')}
            action={
              <Button
                variant="primary"
                onClick={() => props.vaultController.openUnlock('view your secrets')}
              >
                {t('secrets.locked.action', 'Unlock vault')}
              </Button>
            }
          />
        </Match>

        <Match when={loadState().kind === 'error'}>
          <EmptyState
            icon={<KeyIcon />}
            title={t('secrets.load.error', 'Could not load secrets')}
            description={(loadState() as Extract<LoadState, { kind: 'error' }>).message}
            action={
              <Button variant="default" onClick={() => void load()}>
                {t('secrets.load.retry', 'Try again')}
              </Button>
            }
          />
        </Match>

        {/* Unsealed, with or without contents: the same surface either way.
            The toolbar has to exist before there is anything to filter, or
            "Add a secret" would appear only once a secret already existed —
            which is the shape of defect this repo has shipped before, where
            the only way to create the first thing was to already have one. */}
        <Match when={loadState().kind === 'empty' || loadState().kind === 'loaded'}>
          <CollectionView
            searchValue={filter()}
            actionsLabel={t('ui.collection.actions', 'Collection actions')}
            onSearch={setFilter}
            searchPlaceholder={t('secrets.filter.aria', 'Filter secrets')}
            searchLabel={t('secrets.filter.aria', 'Filter secrets')}
            actions={
              <Button variant="primary" onClick={() => openAdd()}>
                {t('secrets.empty.add', '+ Add a secret')}
              </Button>
            }
            hasItems={visibleEntries().length > 0}
            empty={
              <Show
                when={loadState().kind === 'loaded'}
                fallback={
                  <EmptyState
                    icon={<KeyIcon />}
                    title={t('secrets.empty.title', 'Vault is empty')}
                    description={t(
                      'secrets.empty.desc',
                      'There are no secrets in the vault yet. Add one here, or save a password on a connection and it appears. Whatever is stored is encrypted and never shown back to you.',
                    )}
                  />
                }
              >
                {/* Contents exist; the filter is what hid them. Saying "vault
                    is empty" here would be a lie the user can disprove by
                    clearing the box. */}
                <EmptyState
                  icon={<KeyIcon />}
                  title={t('secrets.filter.nomatch.title', 'No secret matches that')}
                  description={t(
                    'secrets.filter.nomatch.desc',
                    'Nothing in the vault matches the filter.',
                  )}
                />
              </Show>
            }
          >
            <div role="list" aria-label={t('secrets.list.aria', 'Vault secrets')}>
              <Stack divided dense>
                <For each={visibleEntries()}>
                  {(entry) => (
                    <RecordRow
                      title={entry.name}
                      kind={{ label: kindLabel(entry.kind), tone: 'info' }}
                      meta={rowMeta(entry)}
                      status={
                        entry.reachable
                          ? undefined
                          : {
                              tone: 'error' as const,
                              text: t('secrets.row.unreachable', 'Store unreachable'),
                            }
                      }
                      actions={
                        <>
                          {/* Compact, and the destructive one is calm at rest:
                              three md icon buttons and two badges made the
                              trailing edge louder than the name it belongs
                              to. The kind badge moved beside the name and the
                              store into the meta line (nocx-1lxc5). */}
                          <IconButton
                            size="sm"
                            ariaLabel={`${t('secrets.replace.ariaHead', 'Replace value of')} ${entry.name}`}
                            title={t('secrets.replace.title', 'Replace value')}
                            onClick={() => openReplace(entry)}
                          >
                            <ResetIcon />
                          </IconButton>
                          <IconButton
                            size="sm"
                            ariaLabel={`${t('secrets.rename.aria', 'Rename')} ${entry.name}`}
                            title={t('secrets.rename.title', 'Rename secret')}
                            onClick={() => openRename(entry)}
                          >
                            <PencilIcon />
                          </IconButton>
                          <IconButton
                            size="sm"
                            tone="danger"
                            ariaLabel={`${t('secrets.delete.aria', 'Delete')} ${entry.name}`}
                            title={t('secrets.delete.title', 'Delete secret')}
                            onClick={() => openDelete(entry)}
                          >
                            <TrashIcon />
                          </IconButton>
                        </>
                      }
                    />
                  )}
                </For>
              </Stack>
            </div>
          </CollectionView>
        </Match>
      </Switch>

      {/* Add dialog — the user was asked for the name and the kind, because
          they set out to create a secret (ADR-0016). Mounted only while open:
          the value field is a password input and must not sit in the DOM (or
          the accessibility tree) of a closed page. */}
      <Show when={addOpen()}>
        <Dialog
          open={addOpen()}
          closeAria={t('ui.dialog.closeAria', 'Close dialog')}
          closeTitle={t('ui.dialog.closeTitle', 'Close')}
          onClose={closeAdd}
          title={t('secrets.add.title', 'Add secret')}
          onSubmit={invokeAdd}
          footer={
            <>
              {/* One order in every dialog of the app: [Cancel] [Primary].
                  The primary used to come first, which put the dangerous word
                  on the left edge of every footer in Settings. */}
              <Button variant="default" onClick={closeAdd} disabled={addBusy()}>
                {t('secrets.cancel', 'Cancel')}
              </Button>
              <Button
                variant="primary"
                onClick={invokeAdd}
                disabled={
                  addBusy() ||
                  (addKind() === 'sudo-password' && (sudoValueAction()?.disabled() ?? true))
                }
              >
                {t('secrets.add.title', 'Add secret')}
              </Button>
            </>
          }
        >
          <Stack gap="default">
            <TextField
              id="sr-add-name"
              label={t('secrets.field.name', 'Name')}
              placeholder={t('secrets.add.hintPhrase', 'e.g. prod password')}
              value={addName()}
              onInput={setAddName}
              onBlur={() => addValidation.touch('name')}
              error={addValidation.error('name')}
              required
            />
            <Select
              options={ADD_KINDS.map((k) => ({
                value: k.value,
                label: t(k.tKey, k.tFallback),
              }))}
              value={addKind()}
              onChange={(v) => {
                setSudoValueAction(undefined)
                setAddKind(v as AddKind)
              }}
              ariaLabel={t('secrets.field.kind', 'Kind')}
            />
            <Show when={addKind() === 'sudo-password'}>
              <TextField
                id="sr-sudo-host"
                label={t('secrets.field.host', 'Host')}
                value={sudoHost()}
                onInput={setSudoHost}
                onBlur={() => addValidation.touch('host')}
                error={addValidation.error('host')}
                required
              />
              <TextField
                id="sr-sudo-port"
                label={t('secrets.field.port', 'SSH port')}
                value={sudoPort()}
                onInput={setSudoPort}
                onBlur={() => addValidation.touch('port')}
                error={addValidation.error('port')}
                required
              />
              <TextField
                id="sr-sudo-account"
                label={t('secrets.field.account', 'Account')}
                value={sudoAccount()}
                onInput={setSudoAccount}
                onBlur={() => addValidation.touch('account')}
                error={addValidation.error('account')}
                required
              />
              <SecretValueField
                id="sr-add-value"
                ariaLabel={t('secrets.add.kindSudoPassword', 'Sudo password')}
                placeholder={t('secrets.add.kindSudoPassword', 'Sudo password')}
                title={t('secrets.add.title', 'Add secret')}
                actionPlacement="external"
                onSubmitAction={setSudoValueAction}
                onSubmit={submitAdd}
              />
            </Show>
            <Show when={addKind() === 'password' || addKind() === 'key-passphrase'}>
              <TextField
                id="sr-add-value"
                label={t('secrets.field.value', 'Value')}
                type="password"
                value={addValue()}
                onInput={setAddValue}
                onBlur={() => addValidation.touch('value')}
                error={addValidation.error('value')}
                required
              />
            </Show>
            <Show when={addKind() === 'private-key'}>
              {/* The three-way input, the same vocabulary the connection
                  editor offers. A key in path mode is dereferenced by the
                  backend at save time; file and paste supply material. */}
              <KeyMaterialInput
                id="sr-add-key"
                mode={addKeyMode()}
                onModeChange={setAddKeyMode}
                pathValue={addKeyPath()}
                onPathChange={(v) => {
                  setAddKeyPath(v)
                  addValidation.touch('value')
                }}
                materialValue={addKeyMaterial()}
                onMaterialChange={setAddKeyMaterial}
                error={addValidation.error('value')}
                openFileDialog={props.dialogClient?.openFileDialog.bind(props.dialogClient)}
              />
            </Show>
          </Stack>
        </Dialog>
      </Show>

      {/* Key-passphrase ask — an encrypted private key was just minted; the
          passphrase is asked for right there, verified against the key. */}
      <Show when={keyPassphraseAsk()}>
        {(ask) => (
          <Show when={props.profileClient}>
            <KeyPassphrasePrompt
              open
              keyName={ask().keyName}
              keyRow={ask().keyRow}
              passphraseName={ask().passphraseName}
              client={props.profileClient!}
              onResult={(outcome, row) => {
                const resolve = ask().resolve
                setKeyPassphraseAsk(null)
                resolve(outcome === 'saved' ? { saved: true, row } : { saved: false })
              }}
            />
          </Show>
        )}
      </Show>

      {/* Replace-value dialog — the field is EMPTY and labelled as a
          replacement: the vault never hands the old value back (ADR-0011
          §2), so "edit the value" would be a lie the interface cannot keep.
          Addressed by the row's opaque handle. */}
      <Show when={replaceTarget()}>
        {(target) => (
          <Dialog
            open={true}
            closeAria={t('ui.dialog.closeAria', 'Close dialog')}
            closeTitle={t('ui.dialog.closeTitle', 'Close')}
            onClose={closeReplace}
            title={`${t('secrets.replace.ariaHead', 'Replace value of')} "${target().name}"`}
            onSubmit={() => void submitReplace()}
            footer={
              <>
                <Button variant="default" onClick={closeReplace} disabled={replaceBusy()}>
                  {t('secrets.cancel', 'Cancel')}
                </Button>
                <Button
                  variant="primary"
                  onClick={() => void submitReplace()}
                  disabled={replaceBusy()}
                >
                  {t('secrets.replace.title', 'Replace value')}
                </Button>
              </>
            }
          >
            <Stack gap="default">
              <p class="sr-replace-hint">
                {t(
                  'secrets.replace.hint',
                  'Write a new value. The stored value is never shown and stays in place until you save. Every connection using this secret keeps working.',
                )}
              </p>
              <Show when={target().kind !== 'private-key'}>
                <TextField
                  id="sr-replace-value"
                  label={t('secrets.field.newValue', 'New value')}
                  type="password"
                  value={replaceValue()}
                  onInput={(v) => {
                    setReplaceValue(v)
                    replaceValidation.touch('value')
                  }}
                  onBlur={() => replaceValidation.touch('value')}
                  error={replaceValidation.error('value')}
                  required
                />
              </Show>
              <Show when={target().kind === 'private-key'}>
                <KeyMaterialInput
                  id="sr-replace-key"
                  mode={replaceKeyMode()}
                  onModeChange={setReplaceKeyMode}
                  pathValue={replaceKeyPath()}
                  onPathChange={(v) => {
                    setReplaceKeyPath(v)
                    replaceValidation.touch('value')
                  }}
                  materialValue={replaceKeyMaterial()}
                  onMaterialChange={setReplaceKeyMaterial}
                  error={replaceValidation.error('value')}
                  openFileDialog={props.dialogClient?.openFileDialog.bind(props.dialogClient)}
                />
              </Show>
            </Stack>
          </Dialog>
        )}
      </Show>

      {/* Rename dialog — addressed by the row's opaque handle. */}
      <Show when={renameTarget()}>
        {(target) => (
          <Dialog
            open={true}
            closeAria={t('ui.dialog.closeAria', 'Close dialog')}
            closeTitle={t('ui.dialog.closeTitle', 'Close')}
            onClose={closeRename}
            title={t('secrets.rename.compositeTitle', 'Rename "{name}"', { name: target().name })}
            onSubmit={() => void submitRename()}
            footer={
              <>
                <Button variant="default" onClick={closeRename} disabled={renameBusy()}>
                  {t('secrets.cancel', 'Cancel')}
                </Button>
                <Button
                  variant="primary"
                  onClick={() => void submitRename()}
                  disabled={renameBusy()}
                >
                  {t('secrets.rename.aria', 'Rename')}
                </Button>
              </>
            }
          >
            <Stack gap="default">
              <TextField
                id="sr-rename-name"
                label={t('secrets.field.name', 'Name')}
                value={renameName()}
                onInput={setRenameName}
                onBlur={() => renameValidation.touch('name')}
                error={renameValidation.error('name')}
                required
              />
            </Stack>
          </Dialog>
        )}
      </Show>

      {/* Delete confirmation — addressed by the row's opaque handle. A secret
          that connections still use NAMES them before it can be deleted, and
          the delete button is never the default action: Cancel is autofocused
          so a stray Enter cannot destroy anything (ui/README: "Enter must not
          fire a destructive confirmation"). A secret nothing uses goes with a
          plain confirmation. */}
      <Show when={deleteTarget()}>
        {(target) => (
          <Dialog
            open={true}
            closeAria={t('ui.dialog.closeAria', 'Close dialog')}
            closeTitle={t('ui.dialog.closeTitle', 'Close')}
            onClose={closeDelete}
            title={t('secrets.delete.compositeTitle', 'Delete "{name}"?', { name: target().name })}
            footer={
              <>
                {/* A confirmation is the one dialog where the danger is the
                    primary: [Cancel, focused] then [Delete]. Cancel takes
                    focus so a stray Enter cannot destroy a value. */}
                <Button variant="default" onClick={closeDelete} disabled={deleteBusy()} autofocus>
                  {t('secrets.cancel', 'Cancel')}
                </Button>
                <Button
                  variant="danger"
                  disabled={deleteBusy() || deleteNames() === null || deleteNamesError() !== null}
                  onClick={() => void submitDelete()}
                >
                  {deleteBusy()
                    ? t('secrets.deleting', 'Deleting…')
                    : t('secrets.delete.title', 'Delete secret')}
                </Button>
              </>
            }
          >
            <Stack gap="default">
              <Show when={target().usedBy > 0}>
                <Show when={deleteNames() === null && deleteNamesError() === null}>
                  <p class="sr-delete-hint">
                    {t('secrets.delete.checking', 'Checking which connections use this secret…')}
                  </p>
                </Show>
                <Show when={deleteNamesError() !== null}>
                  <p class="sr-delete-hint" role="alert">
                    {`${t('secrets.delete.checkFailedHead', 'Could not check which connections use this secret:')} ${deleteNamesError()}`}
                  </p>
                  <Button
                    variant="default"
                    disabled={deleteBusy()}
                    onClick={() => void loadDeleteNames(target())}
                  >
                    {t('secrets.load.retry', 'Try again')}
                  </Button>
                </Show>
                <Show when={deleteNames() !== null && deleteNamesError() === null}>
                  <p class="sr-delete-hint">
                    {t(
                      'secrets.delete.usersHead',
                      'These connections use this secret and will stop using it:',
                    )}
                  </p>
                  <Show when={deleteNames()!.length > 0}>
                    <ul class="sr-delete-connections">
                      <For each={deleteNames()}>{(name) => <li>{name}</li>}</For>
                    </ul>
                  </Show>
                  <Show when={deleteNames()!.length === 0}>
                    <p class="sr-delete-hint">
                      {`${target().usedBy} ${t('secrets.row.connectionWord', 'connection')} ${t(
                        'secrets.delete.usersUnresolvedTail',
                        'use it, but the connection name could not be resolved.',
                      )}`}
                    </p>
                  </Show>
                </Show>
              </Show>
              <Show when={target().usedBy === 0}>
                <p class="sr-delete-hint">
                  {deleteOutOfPlay()
                    ? t(
                        'secrets.delete.noUsersOutOfPlay',
                        'No connection uses this secret. nocx forgets the record; a value an earlier version saved in the system keychain stays in the keychain, and this build cannot remove it.',
                      )
                    : t(
                        'secrets.delete.noUsers',
                        'No connection uses this secret. The stored value is destroyed and cannot be recovered.',
                      )}
                </p>
              </Show>
              {/* A store this build does not use cannot be emptied, so the
                  confirmation must not promise the value is destroyed: for a
                  record an earlier version left in the login keychain, nocx
                  only forgets it (ALX-3350). */}
              <Show when={target().usedBy > 0 && deleteOutOfPlay()}>
                <p class="sr-delete-hint">
                  {t(
                    'secrets.delete.outOfPlay',
                    'This build does not use the system keychain: the value an earlier version saved there stays in the keychain, and nocx forgets the record.',
                  )}
                </p>
              </Show>
              <p class="sr-delete-hint">
                {t('secrets.delete.irreversible', 'This cannot be undone.')}
              </p>
            </Stack>
          </Dialog>
        )}
      </Show>
    </div>
  )
}
