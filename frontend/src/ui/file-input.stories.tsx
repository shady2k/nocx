import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { FileInput } from './file-input'

const meta = {
  title: 'UI/FileInput',
  component: FileInput,
  argTypes: {
    accept: { control: 'text' },
    buttonLabel: { control: 'text' },
    emptyLabel: { control: 'text' },
    disabled: { control: 'boolean' },
    resetKey: { control: 'number' },
  },
  args: {
    accept: '.json',
    ariaLabel: 'Connection settings file',
    buttonLabel: 'Choose settings file',
    emptyLabel: 'No settings file selected',
    disabled: false,
    resetKey: 0,
  },
} satisfies Meta<typeof FileInput>

export default meta
type Story = StoryObj<typeof meta>

export const ChooseFile: Story = {}
export const Disabled: Story = { args: { disabled: true } }

export const SelectedFile: Story = {
  play: ({ canvasElement }) => {
    const input = canvasElement.querySelector<HTMLInputElement>('input[type=file]')
    if (!input) throw new Error('FileInput did not mount its native input')
    const files = new DataTransfer()
    files.items.add(new File(['{}'], 'connections.json', { type: 'application/json' }))
    input.files = files.files
    input.dispatchEvent(new Event('change', { bubbles: true }))
  },
}
