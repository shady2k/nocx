import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Page } from './page'

function BodyPreview(props: { content: string }) {
  return (
    <div style={{ height: '300px' }}>
      <Page title="Page body">{props.content}</Page>
    </div>
  )
}
const meta = {
  title: 'UI/PageBody',
  component: BodyPreview,
  args: { content: 'Page content' },
  argTypes: { content: { control: 'text' } },
} satisfies Meta<typeof BodyPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Default: Story = {}
export const Empty: Story = { args: { content: '' } }
