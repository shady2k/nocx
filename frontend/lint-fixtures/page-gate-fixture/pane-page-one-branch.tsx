/* Page in one Show branch only — the fallback branch renders a raw div. */
import { Show } from 'solid-js'
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class GateOneBranch extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <Show when={root.clientWidth > 0} fallback={<div class="gate-fallback">nothing yet</div>}>
          <Page title="Gate">
            <div>body</div>
          </Page>
        </Show>
      ),
      root,
    )
  }
}
