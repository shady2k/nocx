/* POSITIVE: the pane root is an official wrapper declared under src/ui/,
   and the wrapper itself statically reaches Page. */
import { createComponent, render } from 'solid-js/web'
import { SolidPaneContent } from '../solid-pane-content'
import { GateWrapper } from '../ui/__gate/ui-wrapper-basic'

export class GateWrappedPage extends SolidPaneContent {
  renderContent(root: HTMLElement): () => void {
    return render(
      () =>
        createComponent(GateWrapper, {
          children: <div class="gate-body">body</div>,
        }),
      root,
    )
  }
}
