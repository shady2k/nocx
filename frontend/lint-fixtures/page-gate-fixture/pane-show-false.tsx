/* A Show whose only content is a statically false branch: nothing renders,
   so the pane root is empty — the review's blocker 2. */
import { Show } from 'solid-js'
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class GateShowFalse extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <Show when={false}>
          <Page title="Gate">body</Page>
        </Show>
      ),
      root,
    )
  }
}
