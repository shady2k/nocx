/* POSITIVE: Page reached through an import alias is still Page. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page as SurfacePage } from '../ui/page'

export class GateAliasPage extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <SurfacePage title="Gate">
          <div class="gate-body">body</div>
        </SurfacePage>
      ),
      root,
    )
  }
}
