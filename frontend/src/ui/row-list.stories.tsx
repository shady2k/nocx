import { createEffect, createSignal, Show } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { EditableRowList } from './row-list'
import { TextField } from './text-field'

type Forward = { from: string; to: string }
const initialRows: Forward[] = [
  { from: '8080', to: 'localhost:80' },
  { from: '8443', to: 'localhost:443' },
]

function RowListPreview(props: {
  variant: 'cards' | 'table'
  empty: boolean
  error: string
  readOnly: boolean
  disabled: boolean
}) {
  const [rows, setRows] = createSignal<Forward[]>([])
  createEffect(() => setRows(props.empty ? [] : initialRows))
  const edit = (index: number, key: keyof Forward, value: string) =>
    setRows((current) => current.map((row, i) => (i === index ? { ...row, [key]: value } : row)))
  return (
    <EditableRowList
      variant={props.variant}
      columns={[{ label: 'Local port' }, { label: 'Destination' }]}
      rows={rows()}
      renderRow={(row, index) => {
        const cell = (key: keyof Forward, label: string) => {
          const field = () => (
            <TextField
              id={`forward-${key}-${index}`}
              ariaLabel={`${label} ${index + 1}`}
              label={props.variant === 'cards' ? label : undefined}
              value={row()[key]}
              onInput={(value) => edit(index, key, value)}
              disabled={props.readOnly || props.disabled}
            />
          )
          return (
            <Show when={props.variant === 'table'} fallback={field()}>
              <td>{field()}</td>
            </Show>
          )
        }
        return (
          <>
            {cell('from', 'Local port')}
            {cell('to', 'Destination')}
          </>
        )
      }}
      onAdd={() => setRows((current) => [...current, { from: '', to: '' }])}
      onRemove={(index) => setRows((current) => current.filter((_, i) => i !== index))}
      addLabel="Add forward"
      removeLabel={(index) => `Remove forward ${index + 1}`}
      removeTitle="Remove forward"
      emptyLabel="No port forwards"
      ariaLabel="Port forwards"
      readOnly={props.readOnly}
      disabled={props.disabled}
      error={props.error || undefined}
    />
  )
}

const meta = {
  title: 'UI/EditableRowList',
  component: RowListPreview,
  argTypes: {
    variant: { control: 'select', options: ['cards', 'table'] },
    empty: { control: 'boolean' },
    error: { control: 'text' },
    readOnly: { control: 'boolean' },
    disabled: { control: 'boolean' },
  },
  args: { variant: 'cards', empty: false, error: '', readOnly: false, disabled: false },
} satisfies Meta<typeof RowListPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Cards: Story = {}
export const Table: Story = { args: { variant: 'table' } }
export const Empty: Story = { args: { empty: true } }
export const ErrorState: Story = { args: { error: 'The local port is already in use.' } }
export const ReadOnly: Story = { args: { readOnly: true, variant: 'table' } }
