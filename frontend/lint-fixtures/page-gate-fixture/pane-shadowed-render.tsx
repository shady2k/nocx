/* A local function named `render` that ignores its factory and mounts a raw
   section — the review's major 3: the rule read the NAME, so it read the
   wrong root. */
import { SolidPaneContent } from '../solid-pane-content'

function render(factory: () => unknown, root: HTMLElement): () => void {
  void factory
  root.append(document.createElement('section'))
  return () => {}
}

export class GateShadowedRender extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(() => <div class="gate-shadowed">body</div>, root)
  }
}
