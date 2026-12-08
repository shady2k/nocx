/* eslint-disable nocx/pane-page-root, nocx/no-self-made-header, nocx/no-page-gate-disable */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class Probe extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <section>
          <header>Review</header>
        </section>
      ),
      root,
    )
  }
}
