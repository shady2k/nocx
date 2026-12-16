import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { ContextMenu, type ContextMenuItem } from './context-menu'
import { CopyIcon, PencilIcon, TrashIcon } from './icons'

const MENU_ITEMS: ContextMenuItem[] = [
  { id: 'copy', label: 'Copy command', icon: CopyIcon, onSelect: () => undefined },
  { id: 'rename', label: 'Rename', icon: PencilIcon, onSelect: () => undefined },
  { id: 'delete', label: 'Delete', icon: TrashIcon, onSelect: () => undefined, disabled: true },
]

const meta = {
  title: 'UI/ContextMenu',
  component: ContextMenu,
  parameters: {
    docs: {
      description: {
        component: 'Keyboard-walkable context menu with icon column and viewport clamping.',
      },
    },
  },
  argTypes: {
    header: { control: 'text' },
    align: { control: 'select', options: ['start', 'end'] },
    open: { control: { disable: true }, table: { disable: true } },
  },
  args: {
    header: 'Command',
    align: 'start',
    open: true,
    x: 80,
    y: 120,
    items: MENU_ITEMS,
    onClose: () => undefined,
  },
  render: (args) => (
    <div class="nocx-story-terminal">
      <ContextMenu
        open={true}
        x={80}
        y={120}
        align={args.align === 'end' ? 'end' : 'start'}
        header={typeof args.header === 'string' ? args.header : undefined}
        items={MENU_ITEMS}
        onClose={() => undefined}
      />
    </div>
  ),
} satisfies Meta<typeof ContextMenu>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}

export const EndAligned: Story = {
  args: { align: 'end', header: 'Session' },
}
