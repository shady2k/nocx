import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { SearchField } from './search-field'

const meta = {
  title: 'UI/SearchField',
  component: SearchField,
  parameters: {
    docs: {
      description: {
        component: 'Search input with the kit magnifier icon and accessible name support.',
      },
    },
  },
  argTypes: {
    value: { control: 'text' },
    placeholder: { control: 'text' },
    ariaLabel: { control: 'text' },
    disabled: { control: 'boolean' },
  },
  args: {
    value: 'ssh',
    placeholder: 'Filter connections',
    ariaLabel: 'Filter connections',
    disabled: false,
    onInput: () => undefined,
  },
} satisfies Meta<typeof SearchField>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const Disabled: Story = {
  args: { disabled: true, value: '' },
}
