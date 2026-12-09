/* A branch that renders nothing — every branch must reach Page. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class GateEmptyBranch extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => (true ? <Page title="Gate">body</Page> : null), root)
  }
}
