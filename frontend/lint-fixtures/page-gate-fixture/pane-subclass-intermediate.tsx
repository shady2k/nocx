/* Two steps of heritage: the contract follows the intermediate class too. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'

abstract class GateMid extends SolidPaneContent {}

export class GateDeepSubclass extends GateMid {
  renderContent(root: HTMLElement): () => void {
    return render(() => <div class="gate-deep">body</div>, root)
  }
}
