/* A dynamic root cannot be resolved statically — banned, not skipped. */
import { Dynamic, render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'

export class GateDynamic extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => <Dynamic component={GateShell} />, root)
  }
}

function GateShell(): JSX.Element {
  return <div class="gate-dynamic">body</div>
}
