// Negative fixture: the surface draws its own chrome BESIDE the page — a
// header of its own above a perfectly good <Page>. A nested element named Page
// must not be enough, or every hand-made header gets to keep its Page for show.
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../../src/solid-pane-content'
import { Page } from '../../src/ui/page'

class ChromePane extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <div class="chrome-pane">
          <header class="chrome-pane__header">Chrome</header>
          <Page title="Chrome" titleHidden>
            body
          </Page>
        </div>
      ),
      root,
    )
  }
}

export { ChromePane }
