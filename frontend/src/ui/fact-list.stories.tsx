import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { FactList } from './fact-list'

const meta = {
  title: 'UI/FactList',
  component: FactList,
  parameters: {
    docs: {
      description: {
        component: 'Read-only named facts list with optional per-row qualification notes.',
      },
    },
  },
  argTypes: {
    ariaLabel: { control: 'text' },
  },
  args: {
    ariaLabel: 'Command proposal',
    facts: [
      { name: 'Session', value: 'd70a2dd1' },
      { name: 'Command', value: 'git status --short' },
      { name: 'Working directory', value: '~/repos/nocx', note: 'Not confirmed by the shell yet.' },
    ],
  },
} satisfies Meta<typeof FactList>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
