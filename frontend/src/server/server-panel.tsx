import { createResource, Show } from 'solid-js'
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Button } from '../ui/button'
import { Page } from '../ui/page'
import { StatusCard } from '../ui/status-card'
import { t } from '../i18n/locale-model'
import type { SingletonKey, SurfaceType } from '../pane-content'
import type { ServerpanelBootstrap } from '../generated/serverpanel.bootstrap'
import { serverModuleById } from './modules'

export const SURFACE_SERVER_PANEL = 'nocx.server-panel' as SurfaceType

export function serverPanelKey(sessionId: string, moduleId: string): SingletonKey {
  return JSON.stringify([SURFACE_SERVER_PANEL, sessionId, moduleId]) as SingletonKey
}

export class ServerPanelContent extends SolidPaneContent {
  constructor(
    private readonly sessionId: string,
    private readonly host: string,
    private readonly machine: string,
    private readonly moduleId: string,
    private readonly returnToTerminal: () => void,
    private readonly bootstrap: () => Promise<ServerpanelBootstrap>,
  ) {
    super()
  }

  renderContent(root: HTMLElement): () => void {
    // The panel's identity IS the pair the key names, so the DOM carries both
    // halves: a reader that reconstructs the session from a pane id would be
    // reading a second answer to the same question.
    return render(() => {
      const [result] = createResource(() => this.bootstrap().catch(() => null))
      const title = () => serverModuleById(this.moduleId)?.title() ?? this.moduleId
      const status = () => {
        switch (result()?.reason) {
          case 'davish not installed':
            return t('serverPanel.unavailable', 'davish not installed')
          case 'helper required':
            return t('helper.connection', 'The nocx helper is unavailable for this connection.')
          case 'tool missing':
            return t('serverPanel.toolMissing', 'Service manager unavailable on this host')
          default:
            return t('serverPanel.openFailed', 'Could not open the server panel')
        }
      }
      // The pane root IS Page (nocx-e6kmg.2): the surface drew its own
      // `<section><header>` shell before, which is page chrome the kit owns.
      // The module title and host move into Page's header, the Terminal
      // action into its actions slot; scrollMode is contained because the
      // iframe owns its own scrolling.
      return (
        <Page
          title={`${title()} · ${this.host}`}
          scrollMode="contained"
          actions={
            <Button variant="ghost" size="sm" onClick={this.returnToTerminal}>
              {t('serverPanel.terminal', 'Terminal')}
            </Button>
          }
        >
          <div class="server-panel" data-server-panel data-session-id={this.sessionId}>
            <Show when={!result.loading}>
              <Show
                when={result()?.url}
                fallback={<StatusCard band tone="warning" title={status()} />}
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
          </div>
        </Page>
      )
    }, root)
  }
}
