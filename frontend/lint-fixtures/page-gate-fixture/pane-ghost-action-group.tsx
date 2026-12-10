/* THE HOLE THE PREVIOUS FIXTURE MASKED (ALX-3512 finding 2): a plain
   <ActionGroup> holding a ghost Button, with NO EmptyState/StatusCard action
   slot above it. Only the group's own check can catch this — the slot walk
   never reaches a bare group, because the group's opening element is a sibling
   of the button's element rather than an ancestor of it. */
import { ActionGroup } from '../ui/action-group'
import { Button } from '../ui/button'

export const GateGhostGroupAlone = () => (
  <ActionGroup ariaLabel="Install actions">
    <Button variant="primary" onClick={() => undefined}>
      Retry
    </Button>
    <Button variant="ghost" onClick={() => undefined}>
      Cancel
    </Button>
  </ActionGroup>
)
