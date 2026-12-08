import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class Probe extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <Page title="Review">
          <div role={root.clientWidth > 0 ? 'banner' : 'region'} />
        </Page>
      ),
      root,
    )
  }
}
