/* POSITIVE: every branch of the pane's own control flow reaches Page. */
import { Show, render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class GateEveryBranch extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <Show when={true} fallback={<Page title="Gate waiting">soon</Page>}>
          <Page title="Gate">
            <div class="gate-body">body</div>
          </Page>
        </Show>
      ),
      root,
    )
  }
}
