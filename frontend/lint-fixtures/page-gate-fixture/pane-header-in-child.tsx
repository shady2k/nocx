/* The pane root is honest Page; the self-made banner lives in a child the
   surface renders — and the child's own file is the application surface the
   header rule addresses. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'
import { GateBannerChild } from './pane-child-header'

export class GatePageWithChild extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <Page title="Gate">
          <GateBannerChild />
        </Page>
      ),
      root,
    )
  }
}
