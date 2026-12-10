/* POSITIVE: actions use the variants the kit gives actions, and ghost stays
   where it belongs — a navigation row and a list row. */
import { EmptyState } from '../ui/empty-state'
import { StatusCard } from '../ui/status-card'
import { ActionGroup } from '../ui/action-group'
import { Button } from '../ui/button'

export const GateActionOffer = () => (
  <EmptyState
    title="Install"
    description="A separate component."
    action={
      <ActionGroup ariaLabel="Install actions">
        <Button variant="primary" onClick={() => undefined}>
          Download and open
        </Button>
        <Button variant="default" onClick={() => undefined}>
          Cancel
        </Button>
      </ActionGroup>
    }
  />
)

export const GateActionFailed = () => (
  <StatusCard
    tone="danger"
    title="Could not install"
    action={
      <Button variant="default" onClick={() => undefined}>
        Close tab
      </Button>
    }
  />
)

export const GateNavigationRow = () => (
  <Button variant="ghost" selected onClick={() => undefined}>
    Settings
  </Button>
)
