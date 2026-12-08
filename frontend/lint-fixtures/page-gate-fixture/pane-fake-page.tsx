/* A local symbol named Page is not Page from ui/page.tsx. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'

const Page = (): JSX.Element => <div class="gate-fake-page">pretending</div>

export class GateFakePage extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <Page title="Gate">
          <div>body</div>
        </Page>
      ),
      root,
    )
  }
}
