import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { ActionGroup } from './action-group'
import { Button } from './button'

const meta = {
  title: 'UI/ActionGroup',
  component: ActionGroup,
  parameters: {
    docs: {
      description: {
        component: 'Groups peer choices under one accessible group name without a focus trap.',
      },
    },
  },
  argTypes: {
    ariaLabel: { control: 'text' },
  },
  args: {
    ariaLabel: 'Approval decision',
    children: undefined,
  },
  render: (args) => (
    <ActionGroup ariaLabel={typeof args.ariaLabel === 'string' ? args.ariaLabel : 'Actions'}>
      <Button variant="primary" onClick={() => undefined}>
        Allow once
      </Button>
      <Button variant="default" onClick={() => undefined}>
        Deny
      </Button>
    </ActionGroup>
  ),
} satisfies Meta<typeof ActionGroup>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
