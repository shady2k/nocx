import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Button } from '../ui/button'
import { StatusCard } from '../ui/status-card'
import { t } from '../i18n/locale-model'
import type { SingletonKey, SurfaceType } from '../pane-content'
import { serverModuleById } from './modules'

export const SURFACE_SERVER_PANEL = 'nocx.server-panel' as SurfaceType

export function serverPanelKey(endpoint: string, moduleId: string): SingletonKey {
  return JSON.stringify([SURFACE_SERVER_PANEL, endpoint, moduleId]) as SingletonKey
}

export class ServerPanelContent extends SolidPaneContent {
  constructor(
    private readonly endpoint: string,
    private readonly moduleId: string,
    private readonly returnToTerminal: () => void,
  ) {
    super()
  }

  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <section class="server-panel" data-server-panel>
          <header class="server-panel__header">
            <span>
              {this.endpoint} · {serverModuleById(this.moduleId)?.title() ?? this.moduleId}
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
