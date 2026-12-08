// Negative fixture: surface-owned chrome instead of Page.
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../../src/solid-pane-content'

class HeaderPane extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <section class="custom-surface">
          <header class="custom-surface__header">Custom</header>
        </section>
      ),
      root,
    )
  }
}

export { HeaderPane }
