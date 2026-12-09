import { render } from 'solid-js/web'
import { BasePaneContent } from '../pane-content'

export class Rogue extends BasePaneContent {
  mount(target: HTMLElement): Promise<void> {
    this.renderContent(target)
    return Promise.resolve()
  }

  renderContent(target: HTMLElement): () => void {
    return render(() => <section />, target)
  }
}
