/* A targeted suppression leaves the original gate diagnostic visible. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'

/* eslint-disable-next-line nocx/pane-page-root */
export class GateDisabled extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => <div class="gate-disabled">body</div>, root)
  }
}
