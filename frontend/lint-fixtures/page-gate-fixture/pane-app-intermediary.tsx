/* The entry component may be application code; a SECOND application shell
   between the entry and Page may not. Entry renders AppShell (application,
   outside src/ui/), which renders a div — the chain stops without Page. */
import { createComponent } from 'solid-js'
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'

function AppShell(): JSX.Element {
  return <div class="gate-shell">shell</div>
}

function GateEntry(): JSX.Element {
  return createComponent(AppShell, {})
}

export class GateIntermediary extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => createComponent(GateEntry, {}), root)
  }
}
