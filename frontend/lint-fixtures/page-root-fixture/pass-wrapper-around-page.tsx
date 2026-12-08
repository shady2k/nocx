// Positive fixture: the surface composes its own shell AROUND Page, in one
// own-return — the settings rail's shape.
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../../src/solid-pane-content'
import { Page } from '../../src/ui/page'

function Surface() {
  return (
    <div class="surface-shell">
      <Page title="Wrapped" titleHidden scrollMode="contained">
        body
      </Page>
    </div>
  )
}

class WrappedPane extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => <Surface />, root)
  }
}

export { WrappedPane }
