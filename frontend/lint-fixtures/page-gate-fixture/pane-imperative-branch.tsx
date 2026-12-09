import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class Probe extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    if (root.clientWidth > 0) return render(() => <Page title="Review" />, root)
    root.appendChild(document.createElement('section'))
    return () => {}
  }
}
