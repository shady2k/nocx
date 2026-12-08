// Negative fixture: an application tab that escapes the SolidPaneContent
// seam — a class with its own renderContent, no base class.
import { render } from 'solid-js/web'
import { Page } from '../../src/ui/page'

class RoguePane {
  renderContent(root: HTMLElement): () => void {
    return render(() => <Page title="Rogue">body</Page>, root)
  }
}

export { RoguePane }
