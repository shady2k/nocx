import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Toolbar } from './toolbar'
import { Button } from './button'
import { IconButton } from './icon-button'
import { PlusIcon } from './icons'

const meta = {
  title: 'UI/Toolbar',
  component: Toolbar,
  parameters: {
    docs: {
      description: {
        component: 'Semantic toolbar row with a single tab stop and arrow-key navigation.',
      },
    },
  },
  argTypes: {
    ariaLabel: { control: 'text' },
  },
  args: {
    ariaLabel: 'Connection actions',
    children: undefined,
  },
  render: (args) => (
    <Toolbar ariaLabel={typeof args.ariaLabel === 'string' ? args.ariaLabel : 'Actions'}>
      <Button variant="primary" onClick={() => undefined}>
        New connection
      </Button>
      <IconButton ariaLabel="Add folder" title="Add folder" onClick={() => undefined}>
        <PlusIcon />
      </IconButton>
    </Toolbar>
  ),
} satisfies Meta<typeof Toolbar>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
