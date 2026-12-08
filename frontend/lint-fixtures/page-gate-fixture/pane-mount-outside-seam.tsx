import { render } from 'solid-js/web'
import { BasePaneContent } from '../pane-content'
import { Page } from '../ui/page'

export class Probe extends BasePaneContent {
  async mount(target: HTMLElement): Promise<void> {
    render(() => <Page title="Review" />, target)
  }
}
