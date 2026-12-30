/**
 * WHICH OF THE AGENTS THE ASSISTANT CAN RUN ARE ON THIS COMPUTER
 * (nocx-a62cl.12.2, ADR-anntnxdj decision 6; regrouped for v0.9.1).
 *
 * The backend reports installed agents, readiness and each connector's catalogue.
 * Each connector row carries its model roles. Choices are stored per agent;
 * an unassigned role uses that agent's default for new conversations.
 *
 * A PULL, and the request is the whole of the interval. The page reads when it
 * opens and when the person presses Refresh, and asks nothing while it is not
 * open. Refresh asks with `refresh: true` because the backend caches one
 * detection pass: a plain second read would redraw the answer already on
 * screen, which is what pressing the control was meant to escape.
 *
 * THE ROWS ARE THE BACKEND'S, INCLUDING THEIR NAMES. The record of the five
 * agents is `internal/agentrecord/detect.go`, and the frontend iterates the
 * answer rather than knowing an id, a display name or a command. That is the
 * stage's constraint stated as a surface: nothing names an agent outside the
 * detection's own data record. It is also why this page cannot go stale by
 * itself when a sixth agent is added.
 *
 * NOTHING IS CLAIMED FROM A READ THAT FAILED. A detection pass that could not
 * run — a login shell that exited, a socket that refused — is an error on the
 * page beside the rows already there, never an empty list: "nothing is
 * installed" and "nocx could not look" are different facts, and drawing the
 * first over the second is the silent degrade AGENTS.md names.
 *
 * THE READ STATES ONLY APPEAR WHEN THERE IS ONE TO REPORT. "Agent check
 * complete." was a banner that said nothing while the rows below it said
 * everything, and it took the height of the first thing on the page. The card
 * now exists only while a read is in flight or after one failed; a finished
 * read is read off the rows.
 *
 * THE MODEL CATALOGUE IS COUNTED, NOT DUMPED. Under a ready connector the page
 * used to print every model id and name — fifty lines of the provider's
 * catalogue on a settings page. The row says how many are available; the
 * choice itself is the combobox inside the connector's own card, and its
 * options are the catalogue.
 */
import { For, Show, createEffect, createMemo, createSignal, onCleanup, onMount } from 'solid-js'
import type { Agent } from './generated/agentRecords.detect'
import type { AgentRecordsCatalogueResult } from './generated/agentRecords.catalogue'
import type { AgentRecordsClient } from './agent-records-client'
import type { AgentClient } from './agent'
import { AgentReadiness } from './agent-readiness'
import { Badge } from './ui/badge'
import { Button } from './ui/button'
import { PageSection } from './ui/page-section'
import { RecordRow } from './ui/record-row'
import { Stack } from './ui/stack'
import { StatusCard } from './ui/status-card'
import type { StatusDotTone } from './ui/status-dot'
import { RolesSection } from './roles-section'
import type { RolesClient } from './roles-client'
import { t, tPlural } from './i18n/locale-model'

type ConnectorAgent = AgentRecordsCatalogueResult['agents'][number]

export interface AgentInstalledSectionProps {
  client: AgentRecordsClient
  rolesClient?: RolesClient
  agentClient?: AgentClient
}

/**
 * One readiness state, in the kit's dot vocabulary and the product's words.
 *
 * The switch is exhaustive over the contract's closed set on purpose: a state
 * added to the wire without a branch here fails the type check rather than
 * landing in whichever branch was written last, which is the whole reason the
 * backend declares a closed set (`agentrecord.Readiness`).
 */
function readinessStatus(readiness: Agent['readiness']): {
  tone: StatusDotTone
  text: string
} {
  switch (readiness) {
    case 'not_installed':
      return { tone: 'neutral', text: t('agents.installed.notInstalled', 'Not installed') }
    case 'installed':
      // A green dot for a program that is on disk and found: it is the state
      // between "not here" and "answered its probe", and a neutral dot made it
      // read as a fourth kind of absent.
      return { tone: 'ok', text: t('agents.installed.installed', 'Installed') }
    case 'ready':
      return { tone: 'ok', text: t('agents.installed.ready', 'Ready') }
    case 'not_ready':
      return { tone: 'warning', text: t('agents.installed.notReady', 'Not ready') }
    case 'invalid':
      return { tone: 'error', text: t('agents.installed.invalid', 'Not usable') }
    case 'unknown':
      return { tone: 'warning', text: t('agents.installed.unknown', 'Could not tell') }
  }
}

function connectorStatus(readiness: ConnectorAgent['readiness']): {
  tone: StatusDotTone
  text: string
} {
  switch (readiness.state) {
    case 'not_installed':
      return readinessStatus('not_installed')
    case 'not_configured':
      return { tone: 'warning', text: t('agents.installed.notConfigured', 'Not configured') }
    case 'ready':
      return readinessStatus('ready')
  }
}

/**
 * The connector's own words, plus HOW MANY models it offers — never their
 * names. A model name is the combobox's option, and printing the catalogue
 * here as well made the same list exist twice, one of them unreadable.
 *
 * Only a READY connector has a catalogue to count: a not-configured one has a
 * message instead, and its models are what the message says are missing.
 *
 * `not_installed` is the one state whose sentence the SURFACE owns. The
 * backend's message for it is one fixed sentence (`Install <agent> to use this
 * agent.`), it rendered raw under `ru` beside a Russian status dot, and the
 * state — not the prose — is the fact the wire types (ALX-3739). The agent
 * name is interpolated from the row so each connector asks for itself rather
 * than hardcoding `pi`. A `not_configured` message is a diagnosis naming what
 * the connector actually answered (no provider, a model it does not offer, a
 * check that failed), so it stays the backend's sentence: the frontend cannot
 * compose it without inventing a second reading of the same state.
 */
function connectorDetail(agent: ConnectorAgent | undefined, agentName: string): string[] {
  if (agent === undefined) return []
  const lines =
    agent.readiness.state === 'not_installed'
      ? [
          t('agents.installed.hint.notInstalled', 'Install {agent} to use this agent.', {
            agent: agentName,
          }),
        ]
      : agent.readiness.message
        ? [agent.readiness.message]
        : []
  if (agent.readiness.state === 'ready' && agent.models.length > 0) {
    lines.push(
      tPlural('agents.installed.modelsAvailable', agent.models.length, '{count} models available'),
    )
  }
  if (agent.toolBoundary === 'nocx_tools_by_instruction') {
    lines.push(
      t(
        'agents.installed.toolBoundary.byInstruction',
        'Only tools reached through the nocx bridge follow nocx approval rules; this agent’s built-in tools and its own MCP servers are not governed by them.',
      ),
    )
  }
  return lines
}

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export function AgentInstalledSection(props: AgentInstalledSectionProps) {
  const [agents, setAgents] = createSignal<readonly Agent[]>([])
  const [connectors, setConnectors] = createSignal<readonly ConnectorAgent[]>([])
  const connector = (id: string) => connectors().find((agent) => agent.id === id)
  /** True until the first answer arrives — the placeholder, never a claim. */
  const [loading, setLoading] = createSignal(true)
  /** True while a read is in flight, so Refresh cannot stack passes. */
  const [busy, setBusy] = createSignal(false)
  const [selecting, setSelecting] = createSignal('')
  const [savingModels, setSavingModels] = createSignal<Record<string, boolean>>({})
  const [error, setError] = createSignal('')
  const [answeringAgentId, setAnsweringAgentId] = createSignal<string | null>(null)
  const [savedModels, setSavedModels] = createSignal<Record<string, string | null>>({})
  const readiness = createMemo(() => {
    const client = props.agentClient
    return client ? new AgentReadiness({ status: () => client.status() }) : null
  })
  createEffect(() => {
    const store = readiness()
    if (!store) return
    onCleanup(store.subscribe((status) => setAnsweringAgentId(status?.answering.agentId ?? null)))
  })

  /** A status read issued before a role write is still in flight; the write's
   *  read waits it out so the dispatcher cannot merge into the stale reply. */
  const readStatus = async (afterPending = false): Promise<void> => {
    const store = readiness()
    if (!store) return
    try {
      await (afterPending ? store.refreshAfterPending() : store.refresh())
    } catch {
      // Leave the previous active indicator intact if status could not be read.
    }
  }

  /** Whether this agent's stored model is known from a successful roles.list.
   *  Before the read answers — or when it failed — sending `model: null` would
   *  erase a saved selection the page has not seen yet. */
  const knowsModel = (agentId: string) => savedModels()[agentId] !== undefined

  const selectAnswering = async (agentId: string): Promise<void> => {
    if (
      !props.rolesClient ||
      busy() ||
      selecting() !== '' ||
      savingModels()[agentId] ||
      !knowsModel(agentId)
    )
      return
    setSelecting(agentId)
    setError('')
    try {
      await props.rolesClient.assignRole({
        agentId,
        role: 'answering',
        model: savedModels()[agentId] ?? null,
      })
      // A status read issued before the write is in flight; the dispatcher
      // would merge the post-write read into it and keep the old pair.
      await readStatus(true)
    } catch (err) {
      setError(`${t('roles.assign.failedHead', 'Could not assign the role:')} ${message(err)}`)
    } finally {
      setSelecting('')
    }
  }

  const read = async (refresh: boolean): Promise<void> => {
    setBusy(true)
    setError('')
    try {
      const [detected, catalogue] = await Promise.all([
        props.client.detect(refresh),
        props.client.catalogue(refresh),
      ])
      setAgents(detected.agents)
      setConnectors(catalogue.agents)
      await readStatus()
    } catch (err) {
      setError(
        `${t('agents.installed.failedHead', 'Could not look for the agents:')} ${message(err)}`,
      )
    } finally {
      setLoading(false)
      setBusy(false)
    }
  }

  // Opening Settings is a person looking at what the agents offer NOW: the
  // catalogue is asked for fresh here rather than served from the last answer,
  // which is what made a model added in pi wait for a manual Refresh
  // (ALX-2605). The Refresh button stays for a second look in the same visit.
  onMount(() => {
    void read(true)
  })

  /** The card states exist only while they have something to say: a read is
   *  in flight, or a read failed. A finished read is read off the rows. */
  const reading = () => loading() || busy()

  return (
    <PageSection
      title={t('agents.installed.title', 'Agents on this computer')}
      description={t(
        'agents.installed.desc',
        'Which agents are installed and ready to answer. Choose role models from each agent’s catalogue; changes apply to new conversations.',
      )}
      actions={
        <Button variant="default" disabled={busy()} onClick={() => void read(true)}>
          {t('agents.installed.refresh', 'Refresh')}
        </Button>
      }
    >
      <div role="status" aria-live="polite" aria-atomic="true">
        <Show when={reading()}>
          <StatusCard
            title={
              loading()
                ? t(
                    'agents.installed.loading',
                    'Looking for the agents on your login shell’s PATH…',
                  )
                : t(
                    'agents.installed.refreshing',
                    'Refreshing… Shown agents are from the previous result.',
                  )
            }
          />
        </Show>
      </div>
      <Show when={error() !== ''}>
        <div role="alert">
          <StatusCard tone="danger" title={error()} />
        </div>
      </Show>
      <Show when={agents().length > 0}>
        <div
          role="list"
          aria-label={t('agents.installed.listAria', 'Agents on this computer')}
          aria-busy={busy()}
        >
          <Stack divided dense>
            <For each={agents()}>
              {(agent) => {
                const entry = () => connector(agent.id)
                /** The models this agent OFFERS, or undefined when it offers none.
                 *  A length check rather than the bare array: an empty array is
                 *  truthy, and an empty combobox is a control that cannot do what
                 *  it looks like it does. */
                const offered = () => {
                  if (!props.rolesClient) return undefined
                  const models = entry()?.models
                  return models !== undefined && models.length > 0 ? models : undefined
                }
                return (
                  // The wrapper carries the row's identity for a test and for a
                  // person reading the DOM; the appearance stays the kit's.
                  <div data-agent={agent.id}>
                    <Stack>
                      <RecordRow
                        title={agent.displayName}
                        // One badge says what the record IS: the connector nocx
                        // speaks to, or a terminal program the assistant can run.
                        // Both are found by the same detection pass, and only the
                        // connector has models to choose from.
                        kind={
                          entry()
                            ? {
                                label: t('agents.installed.connector', 'Assistant connector'),
                                tone: 'info',
                              }
                            : {
                                label: t('agents.installed.terminalAgent', 'Terminal agent'),
                                tone: 'neutral',
                              }
                        }
                        meta={agent.version === '' ? undefined : agent.version}
                        status={
                          entry()
                            ? connectorStatus(entry()!.readiness)
                            : readinessStatus(agent.readiness)
                        }
                        detail={connectorDetail(entry(), agent.displayName)}
                        // The row is a record: nothing about it is clickable, and
                        // the only controls inside it are the answering choice
                        // and the model field. A hover that lights the whole row
                        // advertises a click it cannot deliver.
                        static
                        actions={
                          props.agentClient &&
                          props.rolesClient &&
                          answeringAgentId() !== null &&
                          offered() ? (
                            answeringAgentId() === agent.id ? (
                              <Badge tone="info">
                                {t('agents.installed.activeAnswering', 'Answering')}
                              </Badge>
                            ) : knowsModel(agent.id) ? (
                              <Button
                                size="sm"
                                variant="default"
                                disabled={busy() || selecting() !== '' || savingModels()[agent.id]}
                                onClick={() => void selectAnswering(agent.id)}
                              >
                                {t('agents.installed.useForAnswering', 'Use for answering')}
                              </Button>
                            ) : null
                          ) : null
                        }
                      />
                      {/* The ANSWERING choice lives in the connector's own card,
                      and only where the connector can actually offer models:
                      a not-installed or not-configured agent has no catalogue
                      to choose from, and a field with nothing in it is a
                      control that cannot do what it looks like it does. The
                      per-agent request is keyed by THIS row's id, so one
                      agent's saved model can never render in another's card. */}
                      {/* The choice is drawn whenever the agent OFFERS models, not
                      only when its default model is ready: a not-configured
                      default is precisely the state in which the person needs
                      the other models (ALX-2605). The backend asks each
                      connector for its models independently of the verdict. */}
                      <Show when={offered()}>
                        {(models) => (
                          <RolesSection
                            client={props.rolesClient!}
                            agentId={agent.id}
                            models={models()}
                            onModelLoaded={(model) =>
                              setSavedModels((current) => ({ ...current, [agent.id]: model }))
                            }
                            disabled={selecting() === agent.id}
                            onSavingChange={(saving) =>
                              setSavingModels((current) => ({ ...current, [agent.id]: saving }))
                            }
                            onAssigned={(model) => {
                              setSavedModels((current) => ({ ...current, [agent.id]: model }))
                              return readStatus(true)
                            }}
                          />
                        )}
                      </Show>
                    </Stack>
                  </div>
                )
              }}
            </For>
          </Stack>
        </div>
      </Show>
    </PageSection>
  )
}
