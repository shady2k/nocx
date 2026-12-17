import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { FileReadout, type FileReadoutOutcome } from './file-readout'

function ReadoutPreview(props: {
  kind: 'text' | 'not-text' | 'too-large' | 'unreadable'
  text: string
}) {
  const outcome = (): FileReadoutOutcome =>
    props.kind === 'text'
      ? { kind: 'text', text: props.text }
      : props.kind === 'not-text'
        ? { kind: 'not-text' }
        : props.kind === 'too-large'
          ? { kind: 'too-large', maxBytes: 1024 }
          : { kind: 'unreadable', message: 'Permission denied' }
  return (
    <FileReadout
      facts={[]}
      ariaLabel="File contents"
      outcome={outcome()}
      labels={{
        whatAria: 'File details',
        notText: 'Not a text file',
        tooLarge: 'File too large',
        readFailed: 'Could not read file',
        scanNotice: 'Matches',
        notTextDesc: 'This file is not text.',
        tooLargeDesc: (size) => `Maximum size: ${size}`,
        scanDesc: (words) => words,
      }}
    />
  )
}
const meta = {
  title: 'UI/FileReadout',
  component: ReadoutPreview,
  args: { kind: 'text', text: 'Hello, world!\n' },
  argTypes: {
    kind: { control: 'select', options: ['text', 'not-text', 'too-large', 'unreadable'] },
    text: { control: 'text' },
  },
} satisfies Meta<typeof ReadoutPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Text: Story = {}
export const Empty: Story = { args: { text: '' } }
export const NotText: Story = { args: { kind: 'not-text' } }
export const TooLarge: Story = { args: { kind: 'too-large' } }
export const Unreadable: Story = { args: { kind: 'unreadable' } }
