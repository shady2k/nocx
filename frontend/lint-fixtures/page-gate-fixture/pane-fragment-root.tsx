/* Page under a fragment is still Page under something. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class GateFragment extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <>
          <Page title="Gate">
            <div>body</div>
          </Page>
        </>
      ),
      root,
    )
  }
}
