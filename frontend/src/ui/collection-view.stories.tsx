import { createSignal, For, Show } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { CollectionRow, CollectionView } from './collection-view'
import { EmptyState } from './empty-state'

const names = ['Staging registry', 'Build mirror']

function CollectionPreview(props: {
  density: 'default' | 'dense'
  selected: boolean
  focused: boolean
  staticRow: boolean
  activationInInfo: boolean
  showActions: boolean
  showAfter: boolean
  empty: boolean
}) {
  const [search, setSearch] = createSignal('')
  const [activated, setActivated] = createSignal('')
  const [copied, setCopied] = createSignal('')
  const visible = () =>
    props.empty ? [] : names.filter((name) => name.toLowerCase().includes(search().toLowerCase()))
  return (
    <CollectionView
      searchValue={search()}
      onSearch={setSearch}
      searchLabel="Filter credentials"
      searchPlaceholder="Filter credentials"
      actionsLabel="Credential actions"
      actions={<Button onClick={() => setSearch('')}>Clear filter</Button>}
      hasItems={visible().length > 0}
      empty={<EmptyState title="No matching credentials" />}
      after={props.showAfter ? <p>Credentials are stored in the local vault.</p> : undefined}
    >
      <For each={visible()}>
        {(name, index) => (
          <CollectionRow
            density={props.density}
            selected={(props.selected && index() === 0) || activated() === name}
            focused={props.focused && index() === 0}
            static={props.staticRow}
            activationInInfo={!props.staticRow && props.activationInInfo}
            onActivate={props.staticRow ? undefined : () => setActivated(name)}
            info={
              <Show
                when={!props.staticRow && props.activationInInfo}
                fallback={<span>{name}</span>}
              >
                <Button onClick={() => setActivated(name)}>{name}</Button>
              </Show>
            }
            actions={
              <Show when={props.showActions}>
                <Button onClick={() => setCopied(name)}>
                  {copied() === name ? 'Selected for copying' : 'Select to copy'}
                </Button>
              </Show>
            }
          />
        )}
      </For>
    </CollectionView>
  )
}

const meta = {
  title: 'UI/CollectionView',
  component: CollectionPreview,
  argTypes: {
    density: { control: 'select', options: ['default', 'dense'] },
    selected: { control: 'boolean' },
    focused: { control: 'boolean' },
    staticRow: { control: 'boolean' },
    activationInInfo: { control: 'boolean' },
    showActions: { control: 'boolean' },
    showAfter: { control: 'boolean' },
    empty: { control: 'boolean' },
  },
  args: {
    density: 'default',
    selected: false,
    focused: false,
    staticRow: false,
    activationInInfo: false,
    showActions: true,
    showAfter: true,
    empty: false,
  },
} satisfies Meta<typeof CollectionPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
export const DenseFocused: Story = { args: { density: 'dense', selected: true, focused: true } }
export const InfoActivation: Story = { args: { activationInInfo: true } }
export const StaticRows: Story = { args: { staticRow: true, showActions: false } }
export const Empty: Story = { args: { empty: true } }
