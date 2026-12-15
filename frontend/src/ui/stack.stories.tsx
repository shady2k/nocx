import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Stack } from './stack'
import { Button } from './button'

const meta = {
  title: 'UI/Stack',
  component: Stack,
  parameters: {
    docs: {
      description: {
        component: 'Vertical rhythm wrapper for kit controls with default, loose or dense spacing.',
      },
    },
  },
  argTypes: {
    gap: { control: 'select', options: ['default', 'loose'] },
    divided: { control: 'boolean' },
    dense: { control: 'boolean' },
  },
  args: {
    gap: 'default',
    divided: false,
    dense: false,
    children: undefined,
  },
  render: (args) => (
    <Stack
      gap={args.gap === 'loose' ? 'loose' : 'default'}
      divided={args.divided === true}
      dense={args.dense === true}
    >
      <Button variant="primary" onClick={() => undefined}>
        Save
      </Button>
      <Button variant="default" onClick={() => undefined}>
        Cancel
      </Button>
    </Stack>
  ),
} satisfies Meta<typeof Stack>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Divided: Story = {
  args: { divided: true },
}

export const Loose: Story = {
  args: { gap: 'loose' },
}
