import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class Probe extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    const ready = root.clientWidth > 0
    return render(() => {
      if (ready) return <Page title="Review" />
    }, root)
  }
}
