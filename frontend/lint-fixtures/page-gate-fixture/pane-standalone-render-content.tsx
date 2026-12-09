import { render } from 'solid-js/web'
import { Page } from '../ui/page'

export class RoguePane {
  renderContent(root: HTMLElement): () => void {
    return render(() => <Page title="Rogue">body</Page>, root)
  }
}
