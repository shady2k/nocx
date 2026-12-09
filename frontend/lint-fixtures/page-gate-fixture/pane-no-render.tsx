/* renderContent that never calls render() — the contract has nothing to
   check, so it fails closed. */
import { SolidPaneContent } from '../solid-pane-content'

export class GateNoRender extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    root.textContent = 'imperative'
    return () => {}
  }
}
