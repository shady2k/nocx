/** Per-agent model choices. Unassigned roles use the agent's own default.
 *
 * ONE ROLE IS A WORKING FEATURE IN THIS VERSION: `answering`. The other three
 * (`classifier`, `summarizing`, `auditing`) are declared in the backend as a
 * closed set for future consumers (ADR-anntnxdj decision 6), so the wire still
 * lists them — and this surface used to render each as a disabled select with
 * "Declared for a future feature; not used in this version." under it. Three
 * dead controls above the one live control are the stub wall the redesign
 * removed; a role with no consumer is not a choice a person can make, so it is
 * not drawn. The filter is by ROLE, not by position: the backend may list them
 * in any order, and a stored assignment for a future role must simply stay
 * unrendered rather than disappear from the document.
 *
 * THE CHOICE IS THE KIT'S COMBOBOX, not a native `<select>`. A catalogue can be
 * fifty models (a gateway provider lists its whole roster) and a native select
 * makes the person scroll a list they cannot filter. `SuggestionField
 * variant="bound"` is the kit's combobox: it narrows by substring, keeps the
 * field to one row, and commits only an option the catalogue offers — which is
 * exactly the contract here, because the backend refuses a model the agent no
 * longer lists (`profile.ErrRoleModelGone`).
 */
import { For, Show, createSignal, onMount } from 'solid-js'
import { Stack, Button, StatusCard, SuggestionField } from './ui'
import { t } from './i18n/locale-model'
import type { RolesClient, WireRole } from './roles-client'

export interface RolesSectionProps {
  client: RolesClient
  agentId: string
  models: readonly { id: string; name: string }[]
  onModelLoaded?: (model: string | null) => void
  onAssigned?: (model: string | null) => void | Promise<void>
  onSavingChange?: (saving: boolean) => void
  disabled?: boolean
}

/** The role this version actually asks for. */
const ANSWERING = 'answering'

function roleName(role: string): string {
  switch (role) {
    case 'answering':
      return t('roles.answering.name', 'Answering')
    default:
      return role
  }
}

export function RolesSection(props: RolesSectionProps) {
  const [roles, setRoles] = createSignal<WireRole[]>([])
  const [error, setError] = createSignal('')
  const [busy, setBusy] = createSignal(false)
  const load = async () => {
    setBusy(true)
    setError('')
    try {
      const listed = (await props.client.listRoles(props.agentId)).roles
      setRoles(listed)
      props.onModelLoaded?.(listed.find((row) => row.role === ANSWERING)?.model ?? null)
    } catch (err) {
      setError(String(err))
    } finally {
      setBusy(false)
    }
  }
  onMount(() => {
    void load()
  })
  const commit = async (role: string, model: string) => {
    if (busy() || props.disabled) return
    setBusy(true)
    props.onSavingChange?.(true)
    setError('')
    try {
      const assigned = (
        await props.client.assignRole({ agentId: props.agentId, role, model: model || null })
      ).roles
      setRoles(assigned)
      if (role === ANSWERING) {
        await props.onAssigned?.(assigned.find((row) => row.role === ANSWERING)?.model ?? null)
      }
    } catch (err) {
      setError(String(err))
      setRoles((current) => current.map((row) => ({ ...row })))
    } finally {
      props.onSavingChange?.(false)
      setBusy(false)
    }
  }
  /** The roles this surface draws: the ones with a consumer today. */
  const shown = () => roles().filter((row) => row.role === ANSWERING)
  return (
    <Stack>
      <Show when={props.models.length === 0}>
        <StatusCard
          density="compact"
          title={t(
            'roles.noCatalogue',
            'This agent does not offer model choices. It uses its own default.',
          )}
        />
      </Show>
      {/* A failure that arrives after an action is announced, not merely
          drawn: the card is the state, the live region is what tells somebody
          who is not looking at it (the shape agent-installed already uses). */}
      <Show when={error()}>
        <div role="alert">
          <StatusCard
            tone="danger"
            density="compact"
            title={t('roles.failed', 'Could not read or save model roles')}
            description={error()}
            action={
              <Button variant="default" size="sm" disabled={busy()} onClick={() => void load()}>
                {t('roles.retry', 'Retry')}
              </Button>
            }
          />
        </div>
      </Show>
      <For each={shown()}>
        {(row) => {
          const removed = () =>
            row.model !== null && !props.models.some((model) => model.id === row.model)
          // A model the agent no longer lists stays visible so it can be read
          // and cleared; the alert below names it. It is a real option, not a
          // disabled one — clearing it is the action that repairs the row.
          const options = () => [
            { value: '', label: t('roles.agentDefault', 'Agent default') },
            ...props.models.map((model) => ({
              value: model.id,
              // One name when the catalogue repeats itself: a provider whose
              // slug is its display name would otherwise read "gpt-5 (gpt-5)".
              label: model.name === model.id ? model.id : `${model.name} (${model.id})`,
            })),
            ...(removed() ? [{ value: row.model!, label: row.model! }] : []),
          ]
          return (
            <div data-role={row.role}>
              {/* No Field wrapper: SuggestionField composes one itself, and a
                  second one drew the same label twice. */}
              <SuggestionField
                id={`role-${props.agentId}-${row.role}`}
                label={roleName(row.role)}
                description={t(
                  'roles.agentDefault.desc',
                  'Unassigned roles use this agent’s default. A conversation keeps the model from its first turn.',
                )}
                variant="bound"
                value={row.model ?? ''}
                suggestions={options()}
                disabled={busy() || props.disabled}
                onInput={(model) => void commit(row.role, model)}
              />
              <Show when={removed()}>
                <div role="alert">
                  <StatusCard
                    tone="warning"
                    density="compact"
                    title={t('roles.removed', 'The chosen model is no longer listed by this agent')}
                    description={row.model ?? ''}
                  />
                </div>
              </Show>
            </div>
          )
        }}
      </For>
    </Stack>
  )
}
