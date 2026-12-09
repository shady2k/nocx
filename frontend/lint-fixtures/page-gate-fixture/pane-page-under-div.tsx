/* Page present but under a wrapper — the root must BE Page, not contain it. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class GatePageUnderDiv extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <div class="gate-wrap">
          <Page title="Gate">
            <div>body</div>
          </Page>
        </div>
      ),
      root,
    )
  }
}
