// Positive fixture: the mounted root IS Page.
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../../src/solid-pane-content'
import { Page } from '../../src/ui/page'

class GoodPane extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <Page title="Good" titleHidden scrollMode="contained">
          body
        </Page>
      ),
      root,
    )
  }
}

export { GoodPane }
