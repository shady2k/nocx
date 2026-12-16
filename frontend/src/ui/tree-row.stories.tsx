import { createEffect, createSignal, For } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { TreeRow, type TreeRowKind } from './tree-row'

const kinds = ['regular', 'dir', 'symlink', 'other', 'unreadable'] satisfies TreeRowKind[]
const entries = [
  { kind: 'dir', name: 'src' },
  { kind: 'regular', name: 'README.md' },
  { kind: 'symlink', name: 'latest' },
  { kind: 'other', name: 'editor.sock' },
  { kind: 'unreadable', name: 'private' },
] satisfies { kind: TreeRowKind; name: string }[]

function TreeRowPreview(props: {
  kind: TreeRowKind
  name: string
  depth: number
  selected: boolean
  focused: boolean
  expanded: boolean
  linkToDirectory: boolean
  cyclic: boolean
  busy: boolean
}) {
  const [expanded, setExpanded] = createSignal(false)
  createEffect(() => setExpanded(props.expanded))
  return (
    <TreeRow
      kind={props.kind}
      name={props.name}
      depth={props.depth}
      selected={props.selected}
      focused={props.focused}
      expanded={expanded()}
      onToggle={() => setExpanded(!expanded())}
      linkKind={props.linkToDirectory ? 'dir' : undefined}
      cyclic={props.cyclic}
      busy={props.busy}
      disabled={props.kind === 'unreadable'}
    />
  )
}

const meta = {
  title: 'UI/TreeRow',
  component: TreeRowPreview,
  argTypes: {
    kind: { control: 'select', options: kinds },
    name: { control: 'text' },
    depth: { control: { type: 'number', min: 0, max: 6 } },
    selected: { control: 'boolean' },
    focused: { control: 'boolean' },
    expanded: { control: 'boolean' },
    linkToDirectory: { control: 'boolean' },
    cyclic: { control: 'boolean' },
    busy: { control: 'boolean' },
  },
  args: {
    kind: 'dir',
    name: 'src',
    depth: 0,
    selected: false,
    focused: false,
    expanded: false,
    linkToDirectory: false,
    cyclic: false,
    busy: false,
  },
} satisfies Meta<typeof TreeRowPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Directory: Story = {}
export const ExpandedSelected: Story = {
  args: { expanded: true, selected: true, focused: true, depth: 2 },
}
export const CyclicLink: Story = {
  args: { kind: 'symlink', name: 'parent', linkToDirectory: true, cyclic: true },
}
export const EntryKinds: Story = {
  render: (args) => <For each={entries}>{(entry) => <TreeRowPreview {...args} {...entry} />}</For>,
}
