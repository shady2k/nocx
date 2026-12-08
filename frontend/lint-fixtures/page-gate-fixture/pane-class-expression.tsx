import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export const Probe = class extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => <section />, root)
  }
}
