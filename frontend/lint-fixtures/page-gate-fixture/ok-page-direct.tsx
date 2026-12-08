/* POSITIVE: the pane root IS Page from ui/page.tsx. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class GateDirectPage extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <Page title="Gate">
          <div class="gate-body">body</div>
        </Page>
      ),
      root,
    )
  }
}
