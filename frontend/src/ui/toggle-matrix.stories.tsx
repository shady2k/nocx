import { createSignal } from 'solid-js'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Checkbox } from './checkbox'
import { ToggleMatrix } from './toggle-matrix'

const rows = [
  { id: 'local', label: 'Local shell' },
  { id: 'ssh', label: 'SSH session' },
]
const columns = [
  { id: 'history', label: 'History' },
  { id: 'files', label: 'Files' },
]

function MatrixPreview(props: {
  hideRemote: boolean
  hideFiles: boolean
  historyChecked: boolean
  readOnly: boolean
}) {
  const [changes, setChanges] = createSignal<Record<string, boolean>>({})
  return (
    <ToggleMatrix
      ariaLabel="Session capabilities"
      rows={rows}
      columns={columns}
      rowHidden={(row) => row.id === 'ssh' && props.hideRemote}
      columnHidden={(column) => column.id === 'files' && props.hideFiles}
      renderCell={(row, column) => {
        if (row.id === 'local' && column.id === 'files') return null
        const key = row.id + ':' + column.id
        return (
          <Checkbox
            ariaLabel={`${column.label} for ${row.label}`}
            checked={changes()[key] ?? (column.id === 'history' && props.historyChecked)}
            disabled={props.readOnly}
            onChange={(checked) => {
              setChanges((previous) => ({ ...previous, [key]: checked }))
            }}
          />
        )
      }}
    />
  )
}

const meta = {
  title: 'UI/ToggleMatrix',
  component: MatrixPreview,
  argTypes: {
    hideRemote: { control: 'boolean' },
    hideFiles: { control: 'boolean' },
    historyChecked: { control: 'boolean' },
    readOnly: { control: 'boolean' },
  },
  args: { hideRemote: false, hideFiles: false, historyChecked: true, readOnly: false },
} satisfies Meta<typeof MatrixPreview>

export default meta
type Story = StoryObj<typeof meta>

export const Capabilities: Story = {}
export const Filtered: Story = { args: { hideRemote: true, hideFiles: true } }
export const ReadOnly: Story = { args: { readOnly: true } }
