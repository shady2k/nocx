/* role="banner" impersonates the page banner Page owns. The pane root is
   honest; the impersonation inside is what fires. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class GateBannerRole extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <Page title="Gate">
          <div role="banner" class="gate-banner">
            body
          </div>
        </Page>
      ),
      root,
    )
  }
}
