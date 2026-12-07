import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Button } from '../ui/button'
import { StatusCard } from '../ui/status-card'
import { t } from '../i18n/locale-model'
import type { SingletonKey, SurfaceType } from '../pane-content'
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
  ) {
    super()
  }

  renderContent(root: HTMLElement): () => void {
    // The panel's identity IS the pair the key names, so the DOM carries both
    // halves: a reader that reconstructs the session from a pane id would be
    // reading a second answer to the same question.
    return render(
      () => (
        <section class="server-panel" data-server-panel data-session-id={this.sessionId}>
          <header class="server-panel__header">
            <span title={this.machine}>
              {serverModuleById(this.moduleId)?.title() ?? this.moduleId} · {this.host}
            </span>
            <Button variant="ghost" size="sm" onClick={this.returnToTerminal}>
              {t('serverPanel.terminal', 'Terminal')}
            </Button>
          </header>
          <StatusCard
            band
            tone="warning"
            title={t('serverPanel.unavailable', 'Applet not installed')}
          />
        </section>
      ),
      root,
    )
  }
}
