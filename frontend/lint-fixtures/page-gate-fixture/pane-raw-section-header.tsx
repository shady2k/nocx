/* THE SHAPE THAT SHIPPED (nocx-e6kmg.2): a SolidPaneContent subclass drawing
   its own `<section><header>` shell instead of Page. Both rules must catch it:
   the pane root never reaches Page, and the banner is hand-rolled chrome. */
import { render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'

export class GateRawShell extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () => (
        <section class="gate-panel">
          <header class="gate-panel__header">
            <span>gate · host</span>
          </header>
          <div class="gate-panel__body">body</div>
        </section>
      ),
      root,
    )
  }
}
