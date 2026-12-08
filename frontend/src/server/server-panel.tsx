import { createResource, createSignal, Show } from 'solid-js'
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Button } from '../ui/button'
import { EmptyState } from '../ui/empty-state'
import { Spinner } from '../ui/spinner'
import { StatusCard } from '../ui/status-card'
import { ServerIcon } from '../ui/icons'
import { t } from '../i18n/locale-model'
import type { SingletonKey, SurfaceType } from '../pane-content'
import type { ServerpanelBootstrap } from '../generated/serverpanel.bootstrap'
import type { ServerpanelInstall } from '../generated/serverpanel.install'
import { serverModuleById } from './modules'

export const SURFACE_SERVER_PANEL = 'nocx.server-panel' as SurfaceType

export function serverPanelKey(sessionId: string, moduleId: string): SingletonKey {
  return JSON.stringify([SURFACE_SERVER_PANEL, sessionId, moduleId]) as SingletonKey
}

/**
 * What the panel is doing about a component it does not have.
 *
 * `offer` is the state a person can act on; `installing` is work in flight;
 * `failed` names why nothing was started. They are separate states rather than
 * one flag plus a message because the surface draws a different thing for each
 * — an offer, a progress, and a card with the one thing to do next.
 */
type InstallState =
  | { kind: 'offer' }
  | { kind: 'installing' }
  | { kind: 'failed'; reason?: ServerpanelInstall['reason'] }

/** The two refusals whose answer is a download: nothing installed, and an
 *  installed copy that no longer matches its signature. Any other reason is
 *  about the session or the host, and a download would not help. */
const INSTALL_OFFERED_FOR: ReadonlySet<string> = new Set([
  'davish not installed',
  'davish failed verification',
])

export class ServerPanelContent extends SolidPaneContent {
  constructor(
    private readonly sessionId: string,
    private readonly host: string,
    private readonly machine: string,
    private readonly moduleId: string,
    private readonly returnToTerminal: () => void,
    private readonly bootstrap: () => Promise<ServerpanelBootstrap>,
    /** Fetch, verify and activate the component. The panel never sees the
     *  mechanism: one request, one answer, and a bootstrap a moment later that
     *  finds the copy it just installed. */
    private readonly install: (signal: AbortSignal) => Promise<ServerpanelInstall> = () =>
      // A build with no delivery channel: the offer is still the honest thing to
      // draw — the component really is missing — and the answer says why the
      // download cannot happen (ALX-3202/ALX-3227).
      Promise.resolve({ status: 'refused', reason: 'no delivery channel' }),
  ) {
    super()
  }

  renderContent(root: HTMLElement): () => void {
    // The panel's identity IS the pair the key names, so the DOM carries both
    // halves: a reader that reconstructs the session from a pane id would be
    // reading a second answer to the same question.
    return render(() => {
      const [result, { refetch }] = createResource(() => this.bootstrap().catch(() => null))
      const [installState, setInstallState] = createSignal<InstallState>({ kind: 'offer' })
      const title = () => serverModuleById(this.moduleId)?.title() ?? this.moduleId

      // One controller per attempt, so "Cancel" aborts the request that is
      // actually in flight rather than a later one: the install's own context
      // is the tab's, and cancelling it is what makes the download stop.
      let attempt: AbortController | undefined

      const startInstall = () => {
        attempt?.abort()
        attempt = new AbortController()
        const controller = attempt
        setInstallState({ kind: 'installing' })
        this.install(controller.signal)
          .then((answer) => {
            if (answer.status === 'installed') {
              setInstallState({ kind: 'offer' })
              // ASK AGAIN: the launcher resolves the executable at every
              // bootstrap, so the copy installed a moment ago is what it finds
              // now — no restart, and no cached "not installed".
              void refetch()
              return
            }
            setInstallState({ kind: 'failed', reason: answer.reason })
          })
          .catch(() => {
            if (controller.signal.aborted) {
              setInstallState({ kind: 'offer' })
              return
            }
            setInstallState({ kind: 'failed' })
          })
      }

      const cancelInstall = () => {
        attempt?.abort()
        attempt = undefined
        setInstallState({ kind: 'offer' })
      }

      // The discriminant is a closed union from the contract, never a sentence:
      // the panel asks the backend which of four states it reached and never
      // decides anything by reading text (ADR-ba6xet1b).
      const installSentence = (code?: ServerpanelInstall['reason']) => {
        switch (code) {
          case 'no delivery channel':
            return t(
              'serverPanel.install.reason.noChannel',
              'This build has no delivery channel for the panel component.',
            )
          case 'install already running':
            return t(
              'serverPanel.install.reason.running',
              'A download is already running. Wait for it to finish.',
            )
          case 'component refused':
            return t(
              'serverPanel.install.reason.refused',
              'The downloaded component did not pass its signature, compatibility or SHA-256 check, so nothing was started.',
            )
          default:
            return t(
              'serverPanel.install.reason.unavailable',
              'The component could not be downloaded. Check your connection and try again.',
            )
        }
      }

      const unavailableSentence = (code: string) => {
        switch (code) {
          case 'helper required':
            return t('helper.connection', 'The nocx helper is unavailable for this connection.')
          case 'tool missing':
            return t('serverPanel.toolMissing', 'Service manager unavailable on this host')
          default:
            return t('serverPanel.openFailed', 'Could not open the server panel')
        }
      }

      /** The first-run offer: what the component is, what it costs, and the two
       *  things a person can do about it. */
      const offer = () => (
        <EmptyState
          icon={<ServerIcon />}
          title={t('serverPanel.install.title', 'Install Server Panel component')}
          description={t(
            'serverPanel.install.desc',
            'Server Panel is distributed as a separate signed GPL-3.0 component. It downloads once, verifies its signature and SHA-256, and then works offline from the cache. Your SSH secrets stay in nocx.',
          )}
          action={
            <div class="server-panel__actions">
              <Button variant="primary" size="sm" onClick={startInstall}>
                {t('serverPanel.install.action', 'Download and open')}
              </Button>
              <Button variant="ghost" size="sm" onClick={this.returnToTerminal}>
                {t('serverPanel.install.cancel', 'Cancel')}
              </Button>
            </div>
          }
        />
      )

      const installing = () => (
        <div class="server-panel__installing">
          <Spinner
            label={t('serverPanel.install.installing', 'Installing the Server Panel component…')}
          />
          <p class="server-panel__installing-text">
            {t('serverPanel.install.installing', 'Installing the Server Panel component…')}
          </p>
          <Button variant="ghost" size="sm" onClick={cancelInstall}>
            {t('serverPanel.install.cancel', 'Cancel')}
          </Button>
        </div>
      )

      const installFailed = (code?: ServerpanelInstall['reason']) => (
        <StatusCard
          tone="danger"
          title={installSentence(code)}
          description={t(
            'serverPanel.install.failedNote',
            'Nothing was started and your terminal is unaffected.',
          )}
          action={
            <div class="server-panel__actions">
              <Button variant="primary" size="sm" onClick={startInstall}>
                {t('serverPanel.install.retry', 'Retry')}
              </Button>
              <Button variant="ghost" size="sm" onClick={this.returnToTerminal}>
                {t('serverPanel.action.closeTab', 'Close tab')}
              </Button>
            </div>
          }
        />
      )

      return (
        <section class="server-panel" data-server-panel data-session-id={this.sessionId}>
          <header class="server-panel__header">
            <span title={this.machine}>
              {title()} · {this.host}
            </span>
            <Button variant="ghost" size="sm" onClick={this.returnToTerminal}>
              {t('serverPanel.terminal', 'Terminal')}
            </Button>
          </header>
          <Show when={!result.loading}>
            <Show
              when={result()?.url}
              fallback={
                <Show
                  when={INSTALL_OFFERED_FOR.has(result()?.reason ?? '')}
                  fallback={
                    <StatusCard
                      band
                      tone="warning"
                      title={unavailableSentence(result()?.reason ?? '')}
                    />
                  }
                >
                  <Show
                    when={installState().kind === 'installing'}
                    fallback={
                      <Show when={installState().kind === 'failed'} fallback={offer()}>
                        {installFailed(
                          (installState() as { reason?: ServerpanelInstall['reason'] }).reason,
                        )}
                      </Show>
                    }
                  >
                    {installing()}
                  </Show>
                </Show>
              }
            >
              {(url) => (
                <iframe
                  class="server-panel__frame"
                  title={title()}
                  src={url()}
                  sandbox={result()?.sandbox ?? ''}
                  referrerpolicy="no-referrer"
                />
              )}
            </Show>
          </Show>
        </section>
      )
    }, root)
  }
}
