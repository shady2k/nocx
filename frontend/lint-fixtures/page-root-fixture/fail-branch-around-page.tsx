// Negative fixture: one branch of the surface renders around Page — an
// early return that is surface chrome, with the Page behind the branch.
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../../src/solid-pane-content'
import { Page } from '../../src/ui/page'

function Surface(props: { ready: boolean }) {
  if (!props.ready) {
    return <section class="custom-loading">loading</section>
  }
  return (
    <Page title="Branchy" titleHidden>
      body
    </Page>
  )
}

class BranchyPane extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => <Surface ready={false} />, root)
  }
}

export { BranchyPane }
