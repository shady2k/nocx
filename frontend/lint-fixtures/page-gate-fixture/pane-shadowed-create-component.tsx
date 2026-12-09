import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { Page } from '../ui/page'

export class Probe extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    const createComponent = () => <section />
    return render(() => createComponent(Page, { title: 'Review' }), root)
  }
}
