import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Select } from './select'

const meta = {
  title: 'UI/Select',
  component: Select,
  parameters: {
    docs: {
      description: {
        component: 'Native select with kit chrome, placeholder support and validation state.',
      },
    },
  },
  argTypes: {
    value: { control: 'text' },
    ariaLabel: { control: 'text' },
    placeholder: { control: 'text' },
    disabled: { control: 'boolean' },
    invalid: { control: 'boolean' },
  },
  args: {
    value: 'key',
    ariaLabel: 'Authentication method',
    placeholder: 'Choose method',
    placeholderValue: '',
    disabled: false,
    invalid: false,
    options: [
      { value: 'key', label: 'Private key' },
      { value: 'password', label: 'Password' },
      { value: 'agent', label: 'SSH agent' },
    ],
    onChange: () => undefined,
  },
} satisfies Meta<typeof Select>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Invalid: Story = {
  args: { invalid: true, value: '', ariaLabel: 'Authentication method' },
}

export const Disabled: Story = {
  args: { disabled: true },
}
