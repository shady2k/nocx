/* The gate may not be silenced inline: the violation is suppressed on the
   line the disable names, and the disable itself is the report. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'

/* eslint-disable-next-line nocx/pane-page-root */
export class GateDisabled extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => <div class="gate-disabled">body</div>, root)
  }
}
