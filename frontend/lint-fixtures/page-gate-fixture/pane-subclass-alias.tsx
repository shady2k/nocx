/* The base reached through an import alias — the contract follows symbols. */
import { render } from 'solid-js/web'
import { SolidPaneContent as PaneBase } from '../solid-pane-content'

export class GateAliasSubclass extends PaneBase {
  renderContent(root: HTMLElement): () => void {
    return render(() => <div class="gate-alias">body</div>, root)
  }
}
