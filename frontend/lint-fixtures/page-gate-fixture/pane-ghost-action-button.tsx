/* THE SHAPE THAT SHIPPED (ALX-3494): a transparent Cancel in every action
   slot — the install offer, the working state, and the failure card. All three
   must be caught, including the one written as an expression. */
import { EmptyState } from '../ui/empty-state'
import { StatusCard } from '../ui/status-card'
import { ActionGroup } from '../ui/action-group'
import { Button } from '../ui/button'

export const GateGhostOffer = () => (
  <EmptyState
    title="Install"
    description="A separate component."
    action={
      <Button variant="ghost" onClick={() => undefined}>
        Cancel
      </Button>
    }
  />
)

export const GateGhostFailed = () => (
  <StatusCard
    tone="danger"
    title="Could not install"
    action={
      <ActionGroup ariaLabel="Install actions">
        <Button variant="primary" onClick={() => undefined}>
          Retry
        </Button>
        <Button variant={'ghost'} onClick={() => undefined}>
          Close tab
        </Button>
      </ActionGroup>
    }
  />
)
