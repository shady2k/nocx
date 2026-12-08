// Negative fixture: the root is a component from the kit that does NOT compose
// `Page`. Importing from `src/ui/` is not the same as being built on the page
// skeleton, and a centred card is not a page.
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../../src/solid-pane-content'
import { StatusCard } from '../../src/ui/status-card'

class CardPane extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => <StatusCard title="Nothing to show" />, root)
  }
}

export { CardPane }
