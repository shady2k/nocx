// Negative fixture: Page imported, never rendered.
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../../src/solid-pane-content'
import { Page } from '../../src/ui/page'

class UnusedImportPane extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <section class="custom-surface">
          <header>Custom</header>
        </section>
      ),
      root,
    )
  }
}

export { UnusedImportPane }
