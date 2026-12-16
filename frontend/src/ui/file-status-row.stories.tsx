import { For } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { FileStatusRow, type FileStatus } from './file-status-row'

const meta = {
  title: 'UI/FileStatusRow',
  component: FileStatusRow,
  args: {
    path: 'src/example.ts',
    status: 'M',
    added: 12,
    deleted: 3,
    selected: false,
    focused: false,
  },
  argTypes: {
    path: { control: 'text' },
    status: { control: 'select', options: ['M', 'A', 'D', 'R', 'C', 'U', '?'] },
    added: { control: 'number' },
    deleted: { control: 'number' },
    selected: { control: 'boolean' },
    focused: { control: 'boolean' },
  },
} satisfies Meta<typeof FileStatusRow>
export default meta
type Story = StoryObj<typeof meta>
export const Default: Story = {}
export const AllStatuses: Story = {
  argTypes: { status: { control: false } },
  render: (args) => (
    <div>
      <For each={['M', 'A', 'D', 'R', 'C', 'U', '?'] as FileStatus[]}>
        {(status) => <FileStatusRow {...args} status={status} />}
      </For>
    </div>
  ),
}
