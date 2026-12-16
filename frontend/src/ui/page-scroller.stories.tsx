import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Page } from './page'

function ScrollerPreview(props: { lines: number; text: string }) {
  return (
    <div style={{ height: '300px' }}>
      <Page title="Page scroller">
        {Array.from({ length: props.lines }, (_, i) => (
          <p>
            {i + 1}. {props.text}
          </p>
        ))}
      </Page>
    </div>
  )
}
const meta = {
  title: 'UI/PageScroller',
  component: ScrollerPreview,
  args: { lines: 20, text: 'Scrollable content' },
  argTypes: { lines: { control: { type: 'number', min: 0, max: 100 } }, text: { control: 'text' } },
} satisfies Meta<typeof ScrollerPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Overflow: Story = {}
export const Empty: Story = { args: { lines: 0 } }
