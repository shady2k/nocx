/**
 * ServerPanelContent — a server module opened in its own tab (nocx-y5jx1).
 *
 * THE SURFACE IS THE KIT'S. The panel is built on the base `Page`
 * (frontend/src/ui/page.tsx) — `scrollMode="contained"` so the iframe and
 * every centered state live inside one bounded body — with the host context
 * in the header's `meta` slot and the way back to the terminal in `actions`.
 * There is no surface-owned header: the pane's tab already carries the
 * module and host names, so the page's title is visually hidden and its
 * accessible name does the work (the same shape Settings is built on).
 *
 * THE STATES, all drawn from the kit and all centered in the body:
 * - not installed / helper unavailable / no service manager → a centered
 *   EmptyState or StatusCard naming the reason, with the way back;
 * - opening → a centered EmptyState carrying the kit's Spinner;
 * - running → the module's iframe, inside the same sandbox and
 *   `referrerpolicy` the bootstrap contract declares. Nothing else about the
 *   frame is this file's business.
 *
 * The identity rule is unchanged: the panel IS the (session, module) pair
 * its key names, so the DOM carries both halves.
 */

import { createResource, Show } from 'solid-js'
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Button } from '../ui/button'
import { EmptyState } from '../ui/empty-state'
import { MonitorIcon, ServerIcon } from '../ui/icons'
import { Page } from '../ui/page'
import { Spinner } from '../ui/spinner'
import { StatusCard } from '../ui/status-card'
import { t } from '../i18n/locale-model'
import type { SingletonKey, SurfaceType } from '../pane-content'
import type { ServerpanelBootstrap } from '../generated/serverpanel.bootstrap'
import { serverModuleById } from './modules'

export const SURFACE_SERVER_PANEL = 'nocx.server-panel' as SurfaceType

/**
 * The tab's identity. Two SSH panels are the same panel only for the SAME
 * session and module; a LOCAL panel is the same panel for the machine, so
 * every local terminal shares one `(local, module)` tab — the session id it
 * was first opened with answers `serverpanel.bootstrap` and the way back to
 * a terminal, and it is not part of what makes a second tab.
 */
export function serverPanelKey(
  kind: 'ssh' | 'local',
  sessionId: string,
  moduleId: string,
): SingletonKey {
  const host = kind === 'local' ? 'local' : sessionId
  return JSON.stringify([SURFACE_SERVER_PANEL, host, moduleId]) as SingletonKey
}

export class ServerPanelContent extends SolidPaneContent {
  constructor(
    private readonly sessionId: string,
    private readonly host: string,
    private readonly machine: string,
    /** How the session was opened: the header names the host with the right
     *  glyph, and a refusal never becomes the other kind of host. */
    private readonly kind: 'ssh' | 'local',
    private readonly moduleId: string,
    private readonly returnToTerminal: () => void,
    private readonly bootstrap: () => Promise<ServerpanelBootstrap>,
  ) {
    super()
  }

  renderContent(root: HTMLElement): () => void {
    return render(() => {
      const [result] = createResource(() => this.bootstrap().catch(() => null))
      const title = () => serverModuleById(this.moduleId)?.title() ?? this.moduleId
      // Three refusal shapes and one failure shape, each with its own
      // sentence: the wire's reason when it gave one, the generic sentence
      // when the bootstrap itself failed, and a frame when it did not.
      const failed = () => result() === null
      const reason = () => result()?.reason
      const backAction = (
        <Button variant="ghost" size="sm" onClick={this.returnToTerminal}>
          {t('serverPanel.terminal', 'Terminal')}
        </Button>
      )
      const hostGlyph = () => (this.kind === 'local' ? <MonitorIcon /> : <ServerIcon />)
      return (
        <Page
          title={title()}
          titleHidden
          scrollMode="contained"
          actions={backAction}
          meta={
            <span class="server-panel__host" title={this.machine} data-server-host={this.host}>
              {hostGlyph()}
              <span>{this.machine}</span>
            </span>
          }
        >
          {/* The panel's identity IS the pair the key names, so the DOM
              carries both halves: a reader that reconstructs the session
              from a pane id would be reading a second answer to the same
              question. */}
          <div class="server-panel__body" data-server-panel data-session-id={this.sessionId}>
            <Show when={!result.loading}>
              <Show
                when={result()?.url}
                fallback={
                  <div
                    class="server-panel__state"
                    data-server-state={failed() ? 'error' : (reason() ?? 'error')}
                  >
                    <Show
                      when={reason() === 'davish not installed'}
                      fallback={
                        <StatusCard
                          tone={failed() ? 'danger' : 'warning'}
                          title={
                            failed()
                              ? t('serverPanel.openFailed', 'Could not open the server panel')
                              : reason() === 'tool missing'
                                ? t(
                                    'serverPanel.toolMissing',
                                    'Service manager unavailable on this host',
                                  )
                                : t(
                                    'helper.connection',
                                    'The nocx helper is unavailable for this connection.',
                                  )
                          }
                          description={t(
                            'serverPanel.unavailableHint',
                            'Nothing is broken in this tab — the panel needs its helper on the host before it can open.',
                          )}
                          action={backAction}
                        />
                      }
                    >
                      <EmptyState
                        icon={<ServerIcon />}
                        title={t('serverPanel.notInstalled', 'davish not installed')}
                        description={t(
                          'serverPanel.installHint',
                          'The services panel needs davish on this host. Installing it is offered from here when the host has the helper.',
                        )}
                        action={backAction}
                      />
                    </Show>
                  </div>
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
            <Show when={result.loading}>
              <div class="server-panel__state" data-server-state="opening">
                <EmptyState
                  icon={<Spinner label={t('serverPanel.opening', 'Opening the services panel…')} />}
                  title={t('serverPanel.opening', 'Opening the services panel…')}
                />
              </div>
            </Show>
          </div>
        </Page>
      )
    }, root)
  }
}
