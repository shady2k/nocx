import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { MarkerList } from './marker-list'

const meta = {
  title: 'UI/MarkerList',
  component: MarkerList,
  argTypes: { items: { control: 'object' } },
  args: {
    items: [
      { tone: 'included', text: 'Connection profiles' },
      { tone: 'excluded', text: 'Stored credentials' },
      { tone: 'note', text: 'Existing profiles keep their names.' },
    ],
  },
} satisfies Meta<typeof MarkerList>

export default meta
type Story = StoryObj<typeof meta>

export const ImportSummary: Story = {}
export const Empty: Story = { args: { items: [] } }
