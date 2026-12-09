import { ActivityRail, type ActivityRailGroup } from '../ui/activity-rail'

const group: ActivityRailGroup = {
  id: 'services',
  data: { 'data-module-group': 'services' },
  buttons: [
    {
      id: 'services',
      title: 'Services',
      icon: 'ActivityIcon',
      data: { 'data-server-module': 'services' },
      onClick: () => {},
    },
  ],
}

export const Fixture = () => <ActivityRail label="Rail" top={[group]} bottom={[]} />
