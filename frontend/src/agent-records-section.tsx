/**
 * Terminal agents → Installed & Launch.
 *
 * A list of agent records, and one dialog that edits the record you opened —
 * the same manager shape Connections, Endpoints and Snippets use
 * (frontend/src/ui/README.md): `<Stack divided dense>` of `<RecordRow>`, a
 * `<Dialog>` for the form, `showConfirm` for a delete, `Spinner`/`StatusCard`
 * for the states that have no rows.
 *
 * It used to be a wall of always-open forms: one two-textarea card per agent,
 * the Add form permanently open under them, Save glued to Remove in a bare
 * div, and Remove acting on one click. A settings page is scanned before it is
 * edited, so what a person needs at rest is the list, and the form belongs to
 * the gesture that opened it.
 */
import { For, Show, createSignal, onMount } from 'solid-js'
import type { Agent } from './generated/agentRecords.list'
import type { AgentRecordDraft, AgentRecordsClient } from './agent-records-client'
import { Button } from './ui/button'
import { Checkbox } from './ui/checkbox'
import { Dialog, showConfirm } from './ui/dialog'
import { EmptyState } from './ui/empty-state'
import { IconButton } from './ui/icon-button'
import { PencilIcon, TrashIcon } from './ui/icons'
import { PageSection } from './ui/page-section'
import { RecordRow } from './ui/record-row'
import { Spinner } from './ui/spinner'
import { Stack } from './ui/stack'
import { StatusCard } from './ui/status-card'
import { TextField } from './ui/text-field'
import { showToast } from './ui/toast'
import { confirmLabels } from './i18n/kit-labels'
import { t } from './i18n/locale-model'
import { log } from './log'

export interface AgentRecordsSectionProps {
  client: AgentRecordsClient
}

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : t('agents.records.saveFailed', 'Could not save it')
}

function lines(value: string): string[] {
  return value.split('\n').filter((line) => line !== '')
}

function draftFromAgent(agent: Agent): AgentRecordDraft {
  return {
    id: agent.id,
    displayName: agent.displayName,
    command: agent.command,
    args: agent.args,
    icon: agent.icon,
    colour: agent.colour,
    disabled: agent.disabled,
    env: agent.env,
    // Not editable here, but the document is replaced wholesale on save:
    // dropping the list would silently un-mark an agent's maintenance
    // subcommands (nocx-3an1s.1.3).
    nonLaunchSubcommands: agent.nonLaunchSubcommands,
    resume: agent.resume,
  }
}

const agentName = (agent: Pick<Agent, 'displayName' | 'id'>): string =>
  agent.displayName || agent.id

export function AgentRecordsSection(props: AgentRecordsSectionProps) {
  const [agents, setAgents] = createSignal<Agent[]>([])
  const [loading, setLoading] = createSignal(true)
  const [loadError, setLoadError] = createSignal('')

  /** The dialog. `editing` is the record being edited, or null for a new one. */
  const [dialogOpen, setDialogOpen] = createSignal(false)
  const [editing, setEditing] = createSignal<Agent | null>(null)
  const [editId, setEditId] = createSignal('')
  const [editName, setEditName] = createSignal('')
  const [editCommand, setEditCommand] = createSignal('')
  const [editArgs, setEditArgs] = createSignal('')
  const [editEnv, setEditEnv] = createSignal('')
  const [saving, setSaving] = createSignal(false)
  const [saveError, setSaveError] = createSignal('')

  const refresh = async (): Promise<void> => {
    setLoading(true)
    setLoadError('')
    try {
      setAgents((await props.client.list()).agents)
    } catch (err) {
      // The reason alone: the card's title already says what failed, and the
      // same sentence twice over one description reads like a stutter.
      setLoadError(errorMessage(err))
    } finally {
      setLoading(false)
    }
  }

  onMount(() => {
    void refresh()
  })

  /** Replace one record in the list, or add it, keeping the id order the
   *  backend lists in. */
  const keep = (saved: Agent): void => {
    setAgents((current) =>
      [...current.filter((agent) => agent.id !== saved.id), saved].sort((a, b) =>
        a.id.localeCompare(b.id),
      ),
    )
  }

  const openNew = (): void => {
    setEditing(null)
    setEditId('')
    setEditName('')
    setEditCommand('')
    setEditArgs('')
    setEditEnv('')
    setSaveError('')
    setDialogOpen(true)
  }

  const openEdit = (agent: Agent): void => {
    setEditing(agent)
    setEditId(agent.id)
    setEditName(agent.displayName)
    setEditCommand(agent.command)
    setEditArgs(agent.args.join('\n'))
    setEditEnv(agent.env.join('\n'))
    setSaveError('')
    setDialogOpen(true)
  }

  const closeDialog = (): void => {
    setDialogOpen(false)
    setEditing(null)
    setSaveError('')
  }

  const save = async (): Promise<void> => {
    const original = editing()
    setSaving(true)
    setSaveError('')
    try {
      const result = original
        ? await props.client.save({
            ...draftFromAgent(original),
            displayName: editName(),
            command: editCommand(),
            args: lines(editArgs()),
            env: lines(editEnv()),
          })
        : await props.client.save({
            id: editId().trim(),
            displayName: editName(),
            command: editCommand(),
            args: lines(editArgs()),
            icon: '',
            colour: '',
            disabled: false,
            env: lines(editEnv()),
            resume: { sessionIdArgs: [], resumeIdArgs: [], resumeCwdArgs: [] },
          })
      keep(result.agent)
      closeDialog()
      showToast({
        level: 'success',
        message: t('agents.records.saved', 'Saved. The next launch will use these settings.'),
      })
    } catch (err) {
      // Stays on the dialog, beside the draft it is about.
      setSaveError(errorMessage(err))
    } finally {
      setSaving(false)
    }
  }

  const changeOffering = async (agent: Agent, enabled: boolean): Promise<void> => {
    try {
      const result = await props.client.save({ ...draftFromAgent(agent), disabled: !enabled })
      keep(result.agent)
    } catch (err) {
      log.error('Failed to change whether an agent is offered', {
        id: agent.id,
        message: errorMessage(err),
      })
      showToast({
        level: 'danger',
        message: `${t('agents.records.offerFailed', 'Could not change this agent:')} ${errorMessage(err)}`,
      })
    }
  }

  /** True when the record is gone — the dialog closes on the outcome, not on
   *  the click, so a declined confirmation leaves it open. */
  const remove = async (agent: Agent): Promise<boolean> => {
    const name = agentName(agent)
    const confirmed = await showConfirm(
      t('agents.records.remove.confirm', 'Remove "{name}" from the agents nocx offers?', {
        name,
      }),
      confirmLabels(t('agents.records.remove.ok', 'Remove'), t('ui.confirm.cancel', 'Cancel'), {
        danger: true,
      }),
    )
    if (!confirmed) return false
    try {
      await props.client.remove(agent.id)
      setAgents((current) => current.filter((item) => item.id !== agent.id))
      showToast({
        level: 'success',
        message: t('agents.records.removed', '"{name}" was removed.', { name }),
      })
      return true
    } catch (err) {
      showToast({
        level: 'danger',
        message: `${t('agents.records.removeFailed', 'Could not remove it:')} ${errorMessage(err)}`,
      })
      return false
    }
  }

  return (
    <PageSection
      title={t('agents.records.title', 'Installed & Launch')}
      description={t(
        'agents.records.desc',
        'Edit the commands nocx offers in new shells. Changes apply to the next agent launch; built-in agents can be edited but not removed.',
      )}
      actions={
        <Button variant="primary" onClick={openNew}>
          {t('agents.records.add', '+ Add agent')}
        </Button>
      }
    >
      <Show when={loading()}>
        <Spinner size="sm" label={t('agents.records.loading', 'Loading agent records…')} />
      </Show>
      <Show when={loadError() !== ''}>
        <StatusCard
          tone="danger"
          title={t('agents.records.readFailedTitle', 'The agent records could not be read')}
          description={loadError()}
          action={
            <Button variant="default" onClick={() => void refresh()}>
              {t('agents.records.retry', 'Try again')}
            </Button>
          }
        />
      </Show>
      <Show when={!loading() && loadError() === '' && agents().length === 0}>
        <EmptyState
          title={t('agents.records.emptyTitle', 'No agents yet')}
          description={t(
            'agents.records.emptyDesc',
            'Add the command of a coding agent and it will be offered in new shells.',
          )}
          action={
            <Button variant="primary" onClick={openNew}>
              {t('agents.records.add', '+ Add agent')}
            </Button>
          }
        />
      </Show>
      <Show when={agents().length > 0}>
        <div role="list" aria-label={t('agents.records.listAria', 'Agent records')}>
          <Stack divided dense>
            <For each={agents()}>
              {(agent) => (
                <RecordRow
                  title={agentName(agent)}
                  kind={
                    agent.builtin
                      ? { label: t('agents.records.builtin', 'Built-in'), tone: 'neutral' }
                      : { label: t('agents.records.custom', 'Custom'), tone: 'info' }
                  }
                  meta={agent.command}
                  status={
                    agent.state === 'unreadable'
                      ? {
                          tone: 'error' as const,
                          text: t('agents.records.unreadableStatus', 'Cannot be read'),
                        }
                      : agent.disabled
                        ? {
                            tone: 'neutral' as const,
                            text: t('agents.records.notOffered', 'Not offered'),
                          }
                        : undefined
                  }
                  detail={
                    agent.state === 'unreadable'
                      ? `${t('agents.records.unreadable', 'This record could not be read:')} ${agent.problem}`
                      : undefined
                  }
                  state={
                    <Checkbox
                      variant="switch"
                      ariaLabel={`${t('agents.records.offer', 'Offer this agent in new shells')} — ${agentName(agent)}`}
                      checked={agent.state !== 'unreadable' && !agent.disabled}
                      disabled={agent.state === 'unreadable'}
                      onChange={(enabled) => changeOffering(agent, enabled)}
                    />
                  }
                  actions={
                    <>
                      <IconButton
                        size="sm"
                        ariaLabel={`${t('agents.records.edit', 'Edit')} ${agentName(agent)}`}
                        title={t('agents.records.edit', 'Edit')}
                        onClick={() => openEdit(agent)}
                      >
                        <PencilIcon />
                      </IconButton>
                      <Show when={!agent.builtin}>
                        <IconButton
                          size="sm"
                          tone="danger"
                          ariaLabel={`${t('agents.records.removeAction', 'Remove')} ${agentName(agent)}`}
                          title={t('agents.records.removeAction', 'Remove')}
                          onClick={() => void remove(agent)}
                        >
                          <TrashIcon />
                        </IconButton>
                      </Show>
                    </>
                  }
                />
              )}
            </For>
          </Stack>
        </div>
      </Show>

      <Dialog
        open={dialogOpen()}
        closeAria={t('ui.dialog.closeAria', 'Close dialog')}
        closeTitle={t('ui.dialog.closeTitle', 'Close')}
        onClose={closeDialog}
        onSubmit={() => void save()}
        title={
          editing() === null
            ? t('agents.records.add.title', 'Add an agent')
            : t('agents.records.edit.title', 'Edit {name}', { name: agentName(editing()!) })
        }
        size="lg"
        // A conditional ELEMENT, not a <Show>: a Show is truthy whether or not
        // its condition holds, so the leading slot would exist as an empty
        // strip on the add dialog too.
        footerStart={
          editing() !== null && !editing()!.builtin ? (
            <Button
              variant="danger"
              disabled={saving()}
              onClick={() => {
                const agent = editing()
                if (agent)
                  void remove(agent).then((gone) => {
                    if (gone) closeDialog()
                  })
              }}
            >
              {t('agents.records.removeAction', 'Remove')}
            </Button>
          ) : undefined
        }
        footer={
          <>
            <Button variant="default" onClick={closeDialog}>
              {t('agents.records.cancel', 'Cancel')}
            </Button>
            <Button variant="primary" disabled={saving()} onClick={() => void save()}>
              {editing() === null
                ? t('agents.records.add.submit', 'Add agent')
                : t('agents.records.save', 'Save agent')}
            </Button>
          </>
        }
      >
        <Stack>
          <TextField
            id="agent-record-id"
            label={t('agents.records.id', 'Agent ID')}
            value={editId()}
            onInput={setEditId}
            disabled={editing() !== null}
            required
          />
          <TextField
            id="agent-record-name"
            label={t('agents.records.displayName', 'Display name')}
            value={editName()}
            onInput={setEditName}
          />
          <TextField
            id="agent-record-command"
            label={t('agents.records.command', 'Command')}
            value={editCommand()}
            onInput={setEditCommand}
            required
          />
          <TextField
            id="agent-record-args"
            label={t('agents.records.args', 'Arguments (one per line)')}
            value={editArgs()}
            onInput={setEditArgs}
            multiline
            rows={4}
          />
          <TextField
            id="agent-record-env"
            label={t('agents.records.env', 'Environment (KEY=VALUE, one per line)')}
            value={editEnv()}
            onInput={setEditEnv}
            multiline
            rows={4}
          />
          <Show when={saveError() !== ''}>
            <StatusCard
              tone="danger"
              title={t('agents.records.saveFailedTitle', 'The agent record was not saved')}
              description={saveError()}
            />
          </Show>
        </Stack>
      </Dialog>
    </PageSection>
  )
}
