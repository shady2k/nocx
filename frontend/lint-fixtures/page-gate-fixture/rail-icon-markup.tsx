import type { ActivityRailButton } from '../ui/activity-rail'
import { IconButton } from '../ui/icon-button'

function WrappedIcon() {
  return (
    <div class="activity-bar-x">
      <IconButton title="Nested" />
    </div>
  )
}

export const slot: ActivityRailButton = {
  id: 'module',
  title: 'Module',
  icon: WrappedIcon,
  onClick: () => {},
}
