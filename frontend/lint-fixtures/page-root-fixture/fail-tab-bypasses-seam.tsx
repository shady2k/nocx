// Negative fixture: an application tab that opens its own Solid root inside
// `mount(target, …)` instead of going through the SolidPaneContent seam.
// Nothing here spells `renderContent`, which is exactly how a surface used to
// pass the rule by not having the method it looks for.
import { render } from 'solid-js/web'
import { BasePaneContent } from '../../src/pane-content'
import { StatusCard } from '../../src/ui/status-card'

class RogueTab extends BasePaneContent {
  mount(target: HTMLElement): Promise<void> {
    target.className = 'surface-host'
    render(() => <StatusCard title="Note" />, target)
    return Promise.resolve()
  }
}

export { RogueTab }
