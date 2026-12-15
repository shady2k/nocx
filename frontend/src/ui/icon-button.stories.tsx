import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { IconButton } from './icon-button'
import { PlusIcon } from './icons'

const meta = {
  title: 'UI/IconButton',
  component: IconButton,
  parameters: {
    docs: {
      description: {
        component: 'Icon-only action control; requires an accessible label and a real kit icon.',
      },
    },
  },
  argTypes: {
    size: { control: 'select', options: ['xs', 'sm', 'md', 'lg'] },
    appearance: { control: 'select', options: ['default', 'primary', 'submit'] },
    disabled: { control: 'boolean' },
    selected: { control: 'boolean' },
    square: { control: 'boolean' },
    railIndicator: { control: 'boolean' },
    ariaLabel: { control: 'text' },
    title: { control: 'text' },
  },
  args: {
    ariaLabel: 'Add connection',
    title: 'Add connection',
    size: 'md',
    disabled: false,
    selected: false,
    square: false,
    railIndicator: false,
    onClick: () => undefined,
    children: undefined,
  },
  render: (args) => (
    <IconButton {...args}>
      <PlusIcon />
    </IconButton>
  ),
} satisfies Meta<typeof IconButton>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Primary: Story = {
  args: { appearance: 'primary', ariaLabel: 'Submit', title: 'Submit' },
}

export const RailSelected: Story = {
  args: { size: 'lg', selected: true, railIndicator: true, ariaLabel: 'Terminal view' },
}
