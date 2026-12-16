import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { OperationRow } from './operation-row'

const meta = {
  title: 'UI/OperationRow',
  component: OperationRow,
  args: {
    kind: 'upload',
    title: 'notes.txt',
    destination: '/srv/data',
    phase: 'running',
    done: 100,
    total: 400,
    speedBytesPerSecond: 50,
    labels: {
      queued: 'Queued',
      progressOf: (title: string) => `Progress: ${title}`,
      cancelOf: (title: string) => `Cancel ${title}`,
    },
  },
  argTypes: {
    kind: { control: 'select', options: ['upload', 'download', 'call', 'install'] },
    phase: {
      control: 'select',
      options: [
        'queued',
        'running',
        'unsettled',
        'written',
        'sent',
        'skipped',
        'cancelled',
        'failed',
        'outcome-unknown',
      ],
    },
    title: { control: 'text' },
    destination: { control: 'text' },
    done: { control: 'number' },
    total: { control: 'number' },
    error: { control: 'text' },
  },
} satisfies Meta<typeof OperationRow>
export default meta
type Story = StoryObj<typeof meta>
export const Running: Story = {}
export const Queued: Story = { args: { phase: 'queued', done: null } }
export const Failed: Story = { args: { phase: 'failed', error: 'Transfer failed' } }
export const Complete: Story = { args: { phase: 'written', done: 400 } }
export const Unknown: Story = { args: { phase: 'outcome-unknown' } }
