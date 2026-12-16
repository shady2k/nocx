import { createSignal, For } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { CollectionRow, CollectionView } from './collection-view'
import { EmptyState } from './empty-state'

const names = ['Staging registry', 'Build mirror']

function CollectionPreview(props: {
  searchPlaceholder: string
  showAfter: boolean
  empty: boolean
}) {
  const [search, setSearch] = createSignal('')
  const [selected, setSelected] = createSignal('')
  const visible = () =>
    props.empty ? [] : names.filter((name) => name.toLowerCase().includes(search().toLowerCase()))
  return (
    <CollectionView
      searchValue={search()}
      onSearch={setSearch}
      searchLabel="Filter credentials"
      searchPlaceholder={props.searchPlaceholder}
      actionsLabel="Credential actions"
      actions={<Button onClick={() => setSearch('')}>Clear filter</Button>}
      hasItems={visible().length > 0}
      empty={<EmptyState title="No matching credentials" />}
      after={props.showAfter ? <p>Credentials are stored in the local vault.</p> : undefined}
    >
      <div role="list" aria-label="Credentials">
        <For each={visible()}>
          {(name) => (
            <CollectionRow
              selected={selected() === name}
              onActivate={() => setSelected(name)}
              info={<span>{name}</span>}
              actions={null}
            />
          )}
        </For>
      </div>
    </CollectionView>
  )
}

const meta = {
  title: 'UI/CollectionView',
  component: CollectionPreview,
  argTypes: {
    searchPlaceholder: { control: 'text' },
    showAfter: { control: 'boolean' },
    empty: { control: 'boolean' },
  },
  args: { searchPlaceholder: 'Filter credentials', showAfter: true, empty: false },
} satisfies Meta<typeof CollectionPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Default: Story = {}
export const Empty: Story = { args: { empty: true } }
