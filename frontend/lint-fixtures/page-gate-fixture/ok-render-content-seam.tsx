import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class Pane extends SolidPaneContent {
  renderContent(target: HTMLElement): () => void {
    return render(() => <Page title="Real pane">body</Page>, target)
  }
}
