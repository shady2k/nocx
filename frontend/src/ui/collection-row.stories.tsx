import { createSignal, Show } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { CollectionRow, type CollectionRowProps } from './collection-view'

type PreviewProps = Pick<
  CollectionRowProps,
  'density' | 'focused' | 'selected' | 'static' | 'activationInInfo'
> & {
  name: string
  showActions: boolean
}

function CollectionRowPreview(props: PreviewProps) {
  const [activated, setActivated] = createSignal(false)
  const [archived, setArchived] = createSignal(false)
  const activate = () => setActivated(true)
  return (
    <div role="list" aria-label="Credentials">
      <CollectionRow
        density={props.density}
        selected={props.selected || activated()}
        focused={props.focused}
        static={props.static}
        activationInInfo={props.activationInInfo}
        onActivate={props.static ? undefined : activate}
        info={
          <Show when={props.activationInInfo && !props.static} fallback={<span>{props.name}</span>}>
            <Button onClick={activate}>{props.name}</Button>
          </Show>
        }
        actions={
          <Show when={props.showActions}>
            <Button onClick={() => setArchived(!archived())}>
              {archived() ? 'Restore' : 'Archive'}
            </Button>
          </Show>
        }
      />
    </div>
  )
}

const meta = {
  title: 'UI/CollectionRow',
  component: CollectionRowPreview,
  argTypes: {
    name: { control: 'text' },
    density: { control: 'select', options: ['default', 'dense'] },
    selected: { control: 'boolean' },
    focused: { control: 'boolean' },
    static: { control: 'boolean' },
    activationInInfo: { control: 'boolean' },
    showActions: { control: 'boolean' },
  },
  args: {
    name: 'Staging registry',
    density: 'default',
    selected: false,
    focused: false,
    static: false,
    activationInInfo: false,
    showActions: true,
  },
} satisfies Meta<typeof CollectionRowPreview>

export default meta
type Story = StoryObj<typeof meta>

export const RowActivation: Story = {}
export const DenseFocused: Story = { args: { density: 'dense', selected: true, focused: true } }
export const InfoActivation: Story = { args: { activationInInfo: true } }
export const Static: Story = { args: { static: true, showActions: false } }
