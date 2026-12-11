/** Recorded remote installations, grouped by the destination they belong to. */
import { For, Show, createMemo, createSignal, onMount } from 'solid-js'
import { formatDateTime, t, tPlural } from './i18n/locale-model'
import { Button } from './ui/button'
import { RecordRow } from './ui/record-row'
import { EmptyState } from './ui/empty-state'
import { PageSection } from './ui/page-section'
import { ActionGroup } from './ui/action-group'
import { FactList, type Fact } from './ui/fact-list'
import { IconButton } from './ui/icon-button'
import { StatusCard } from './ui/status-card'
import { Spinner } from './ui/spinner'
import { Stack } from './ui/stack'
import { showConfirm } from './ui/dialog'
import { confirmLabels } from './i18n/kit-labels'
import { showToast } from './ui/toast'
import { RefreshIcon, TrashIcon } from './ui/icons'
import type { FootprintClient } from './footprint-client'
import type { ShellFootprintStatusResult } from './generated/shell.footprint.status'

/** One destination's footprint row — the generated result's element type. */
type FootprintDestination = ShellFootprintStatusResult['destinations'][number]

/** One helper install row — the generated result's element type. */
type HelperInstall = NonNullable<ShellFootprintStatusResult['helpers']>[number]

export interface FootprintSectionProps {
  /** Absent in the dev-web harness and in surfaces that predate the RPC;
   *  without a client the section shows nothing rather than offering an
   *  action that cannot run. */
  client?: FootprintClient
}

interface HostFootprint {
  identity: string
  destination?: FootprintDestination
  helperMachines: Map<string, HelperInstall[]>
}

function groupFootprint(status: ShellFootprintStatusResult): HostFootprint[] {
  const hosts = new Map<string, HostFootprint>()
  const host = (identity: string) => {
    const existing = hosts.get(identity)
    if (existing) return existing
    const row: HostFootprint = { identity, helperMachines: new Map() }
    hosts.set(identity, row)
    return row
  }
  for (const destination of status.destinations)
    host(destination.identity).destination = destination
  // The install store orders observations newest first within each identity.
  for (const helper of status.helpers ?? []) {
    const machines = host(helper.identity).helperMachines
    const installs = machines.get(helper.fingerprint)
    if (installs) installs.push(helper)
    else machines.set(helper.fingerprint, [helper])
  }
  return [...hosts.values()].sort((a, b) => a.identity.localeCompare(b.identity))
}

function helperVersion(install: HelperInstall): string {
  const directory = install.path.split('/').filter(Boolean).pop()
  const version = directory?.match(/^v?(\d+)-/u)?.[1]
  return version
    ? t('footprint.helper.version', 'Helper v{version}', { version })
    : t('footprint.helper.title', 'Remote helper')
}

function shellFacts(shell: FootprintDestination | undefined): Fact[] {
  const facts: Fact[] = []
  if (shell) {
    facts.push(
      { name: t('footprint.fact.shellPath', 'Shell integration path'), value: shell.path },
      { name: t('footprint.fact.protocol', 'Protocol'), value: shell.protocolVersion },
    )
    if (shell.scriptVersion) {
      facts.push({ name: t('footprint.fact.scripts', 'Scripts'), value: shell.scriptVersion })
    }
    facts.push({ name: t('footprint.fact.lastSeen', 'Last seen'), value: shell.lastObservedAt })
  }
  return facts
}

function helperFacts(installs: HelperInstall[]): Fact[] {
  const facts: Fact[] = [
    {
      name: t('footprint.fact.hostKey', 'SSH host key fingerprint'),
      value: installs[0].fingerprint,
    },
  ]
  for (const install of installs) {
    facts.push(
      { name: helperVersion(install), value: install.path },
      { name: t('footprint.fact.hash', 'SHA-256'), value: install.hash },
      { name: t('footprint.fact.recordedAt', 'Installation observed'), value: install.installedAt },
    )
  }
  return facts
}

function siblingCopies(installs: HelperInstall[]): number {
  const parent = (path: string) => path.slice(0, path.lastIndexOf('/'))
  return installs.slice(1).filter((install) => parent(install.path) === parent(installs[0].path))
    .length
}

function summary(row: HostFootprint, installs: HelperInstall[] = []): string {
  const parts: string[] = []
  const shell = row.destination
  const [latest] = installs
  if (shell?.scriptVersion && latest) {
    parts.push(t('footprint.shell.version', 'Shell {version}', { version: shell.generation }))
  }
  const oldCopies = siblingCopies(installs)
  if (oldCopies > 0) {
    parts.push(tPlural('footprint.oldCopies', oldCopies, '(+{count} old copies)'))
  }
  if (row.helperMachines.size > 1) {
    parts.push(t('footprint.otherHostKeys', 'Other SSH host keys recorded'))
  }
  const dates = [shell?.lastObservedAt, latest?.installedAt]
    .filter((date) => date !== undefined)
    .map((date) => Date.parse(date))
    .filter(Number.isFinite)
  if (dates.length > 0) {
    parts.push(
      t('footprint.updated', 'Updated {date}', {
        date: formatDateTime(Math.max(...dates), {
          day: '2-digit',
          month: '2-digit',
          year: 'numeric',
        }),
      }),
    )
  }
  return parts.join(' · ')
}

export function FootprintSection(props: FootprintSectionProps) {
  const [status, setStatus] = createSignal<ShellFootprintStatusResult>()
  const [readError, setReadError] = createSignal<string>()
  const [expanded, setExpanded] = createSignal<ReadonlySet<string>>(new Set())
  const [busy, setBusy] = createSignal<string | null>(null)
  const rows = createMemo(() => {
    const result = status()
    return result ? groupFootprint(result) : []
  })

  const load = async (): Promise<void> => {
    if (!props.client) return
    setReadError(undefined)
    try {
      setStatus(await props.client.status())
    } catch (e) {
      setReadError(e instanceof Error ? e.message : String(e))
    }
  }

  onMount(() => {
    void load()
  })

  const uninstall = async (d: FootprintDestination): Promise<void> => {
    if (!props.client || !d.removableProfileId) return
    const ok = await showConfirm(
      t(
        'footprint.confirm.uninstallShell',
        "Remove nocx's shell integration from {identity}? Only manifest-owned, unmodified files are removed; anything you changed stays and is reported.",
        { identity: d.identity },
      ),
      confirmLabels(
        t('footprint.confirm.uninstall', 'Uninstall'),
        t('ui.confirm.cancel', 'Cancel'),
      ),
    )
    if (!ok || busy() !== null) return
    setBusy(d.identity)
    try {
      const res = await props.client.uninstall(d.removableProfileId)
      showToast({
        level: 'success',
        message: `${t('footprint.removed.head', 'Removed')} ${res.removed.length} ${t('footprint.removed.files', 'file(s) from')} ${d.identity}`,
      })
      if (res.conflicts.length > 0) {
        showToast({
          level: 'warning',
          message: `${res.conflicts.length} ${t('footprint.kept.head', 'modified file(s) kept:')} ${res.conflicts.join(', ')}`,
        })
      }
      await load()
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e)
      showToast({
        level: 'danger',
        message: `${t('footprint.uninstall.failedHead', 'Uninstall failed:')} ${msg}`,
      })
    } finally {
      setBusy(null)
    }
  }

  const cleanOld = async (install: HelperInstall): Promise<void> => {
    const client = props.client
    const profileId = install.removableProfileId
    if (!client || !profileId || busy() !== null) return
    const ok = await showConfirm(
      t(
        'footprint.clean.confirm',
        'Clean old helper copies on {identity}?\nIf this home directory is shared with another machine, a live session there can lose access to its helper.',
        { identity: install.identity },
      ),
      confirmLabels(
        t('footprint.clean.action', 'Clean old copies'),
        t('ui.confirm.cancel', 'Cancel'),
        { danger: true },
      ),
    )
    if (!ok || busy() !== null) return
    setBusy(install.identity)
    try {
      const { removed, busy: held } = await client.helperPrune(
        profileId,
        install.fingerprint,
        install.path,
      )
      showToast({
        level: held > 0 ? 'warning' : 'success',
        message: t('footprint.clean.result', 'Removed {removed}, busy {busy}', {
          removed,
          busy: held,
        }),
      })
    } catch {
      showToast({
        level: 'danger',
        message: t('footprint.clean.failed', 'Could not finish cleaning old helper copies'),
      })
    } finally {
      await load()
      setBusy(null)
    }
  }

  const uninstallHelper = async (h: HelperInstall): Promise<void> => {
    if (!props.client || !h.removableProfileId) return
    const ok = await showConfirm(
      t(
        'footprint.confirm.uninstallHelper',
        'Remove the remote helper from {identity} (SSH host key {fingerprint})? All helper copies in the remote account are removed, every live helper-hosted session is ended, and consent for this machine is revoked. This cannot be undone.',
        { identity: h.identity, fingerprint: h.fingerprint },
      ),
      confirmLabels(
        t('footprint.confirm.uninstall', 'Uninstall'),
        t('ui.confirm.cancel', 'Cancel'),
      ),
    )
    if (!ok || busy() !== null) return
    setBusy(h.identity)
    try {
      const res = await props.client.helperUninstall(h.removableProfileId, h.fingerprint, h.path)
      showToast({
        level: 'success',
        message: res.removed
          ? t('footprint.removed', 'Removed the helper from {where}', { where: h.identity })
          : t('footprint.nothingInstalled', 'Nothing was installed on {where}', {
              where: h.identity,
            }),
      })
      await load()
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e)
      showToast({
        level: 'danger',
        message: `${t('footprint.uninstall.failedHead', 'Uninstall failed:')} ${msg}`,
      })
    } finally {
      setBusy(null)
    }
  }

  const toggle = (identity: string) => {
    const next = new Set(expanded())
    if (next.has(identity)) next.delete(identity)
    else next.add(identity)
    setExpanded(next)
  }

  const refresh = () => (
    <Button variant="default" size="sm" onClick={() => void load()}>
      <RefreshIcon />
      {t('footprint.refresh', 'Refresh')}
    </Button>
  )

  return (
    <Show when={props.client}>
      <PageSection
        id="remote-footprint"
        title={t('footprint.title', 'Remote footprint')}
        description={t(
          'footprint.desc',
          'Last observed shell integration and helper installations. Viewing this list does not connect to remote hosts.',
        )}
      >
        <Show when={readError() !== undefined}>
          <StatusCard
            tone="danger"
            title={t('footprint.read.failed', 'Could not read the remote footprint')}
            description={readError()}
            action={refresh()}
          />
        </Show>
        <Show when={!status() && readError() === undefined}>
          <Spinner label={t('footprint.loading', 'Loading the remote footprint')} size="sm" />
        </Show>
        <Show when={status() && rows().length === 0 && readError() === undefined}>
          <EmptyState
            title={t('footprint.nothing.title', 'Nothing installed')}
            description={t(
              'footprint.nothing.desc',
              'nocx has not observed shell integration or a helper installation on any host.',
            )}
            action={refresh()}
          />
        </Show>
        <Show when={rows().length > 0}>
          <Stack divided dense>
            <For each={rows()}>
              {(row) => {
                const shell = row.destination
                const machines = [...row.helperMachines.values()]
                const primary =
                  machines.find((installs) => installs[0].removableProfileId) ?? machines[0]
                const helper = primary?.[0]
                const removeHelper = Boolean(helper?.removableProfileId)
                const oldCopies = primary ? siblingCopies(primary) : 0
                const removeShell = Boolean(shell?.removableProfileId)
                const shellLabel = () => t('footprint.uninstall.shell', 'Remove shell integration')
                const helperLabel = () => t('footprint.uninstall.helper', 'Uninstall helper')
                return (
                  <RecordRow
                    static
                    title={row.identity}
                    kind={
                      helper
                        ? { label: helperVersion(helper), tone: 'info' }
                        : {
                            label: t('footprint.shell.version', 'Shell {version}', {
                              version: shell?.generation ?? '',
                            }),
                            tone: 'neutral',
                          }
                    }
                    meta={summary(row, primary)}
                    metaLayout="wrap"
                    status={
                      !removeHelper && !removeShell
                        ? {
                            tone: 'neutral',
                            text: t('footprint.manual.only', 'Manual removal only'),
                          }
                        : undefined
                    }
                    expandable
                    expanded={expanded().has(row.identity)}
                    onToggle={() => toggle(row.identity)}
                    actions={
                      <>
                        <Show when={removeHelper && oldCopies > 0 && helper} keyed>
                          {(install) => (
                            <Button
                              variant="default"
                              size="sm"
                              disabled={busy() !== null}
                              onClick={() => void cleanOld(install)}
                            >
                              {t('footprint.clean.count', 'Clean old ({count})', {
                                count: oldCopies,
                              })}
                            </Button>
                          )}
                        </Show>
                        <Show when={removeHelper || removeShell}>
                          <IconButton
                            size="sm"
                            tone="danger"
                            disabled={busy() !== null}
                            title={
                              busy() === row.identity
                                ? t('footprint.removing', 'Removing…')
                                : removeHelper
                                  ? helperLabel()
                                  : shellLabel()
                            }
                            ariaLabel={
                              removeHelper
                                ? t('footprint.helper.aria', 'Uninstall helper from {identity}', {
                                    identity: row.identity,
                                  })
                                : t(
                                    'footprint.shell.aria',
                                    'Remove shell integration from {identity}',
                                    { identity: row.identity },
                                  )
                            }
                            onClick={() => {
                              if (helper && removeHelper) void uninstallHelper(helper)
                              else if (shell && removeShell) void uninstall(shell)
                            }}
                          >
                            <TrashIcon />
                          </IconButton>
                        </Show>
                      </>
                    }
                  >
                    <Stack>
                      <FactList facts={shellFacts(shell)} />
                      <Show when={removeShell && shell} keyed>
                        {(target) => (
                          <ActionGroup ariaLabel={t('footprint.actions', 'Removal actions')}>
                            <Button
                              variant="default"
                              size="sm"
                              disabled={busy() !== null}
                              onClick={() => void uninstall(target)}
                            >
                              {shellLabel()}
                            </Button>
                          </ActionGroup>
                        )}
                      </Show>
                      <For each={machines}>
                        {(installs) => (
                          <Stack>
                            <FactList facts={helperFacts(installs)} />
                            <Show
                              when={installs[0].removableProfileId}
                              fallback={
                                <StatusCard
                                  tone="neutral"
                                  title={t(
                                    'footprint.hostKey.noRoute',
                                    'No saved connection trusts this SSH host key',
                                  )}
                                  description={t(
                                    'footprint.hostKey.manual',
                                    'Use the recorded paths on the machine with this key for manual removal.',
                                  )}
                                />
                              }
                            >
                              <ActionGroup ariaLabel={t('footprint.actions', 'Removal actions')}>
                                <Show when={siblingCopies(installs) > 0}>
                                  <Button
                                    variant="default"
                                    size="sm"
                                    disabled={busy() !== null}
                                    onClick={() => void cleanOld(installs[0])}
                                  >
                                    {t('footprint.clean.action', 'Clean old copies')}
                                  </Button>
                                </Show>
                                <Button
                                  variant="default"
                                  size="sm"
                                  disabled={busy() !== null}
                                  ariaLabel={t(
                                    'footprint.helper.ariaKey',
                                    'Uninstall helper for SSH host key {fingerprint}',
                                    {
                                      fingerprint: installs[0].fingerprint,
                                    },
                                  )}
                                  onClick={() => void uninstallHelper(installs[0])}
                                >
                                  {helperLabel()}
                                </Button>
                              </ActionGroup>
                            </Show>
                          </Stack>
                        )}
                      </For>
                    </Stack>
                  </RecordRow>
                )
              }}
            </For>
          </Stack>
        </Show>
      </PageSection>
    </Show>
  )
}
