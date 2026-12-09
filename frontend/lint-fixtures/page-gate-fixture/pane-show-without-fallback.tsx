import { Show } from 'solid-js'
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class Probe extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    const ready = root.clientWidth > 0
    return render(
      () => (
        <Show when={ready}>
          <Page title="Review" />
        </Show>
      ),
      root,
    )
  }
}
