import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { SidebarView } from './sidebar-view'

function SidebarPreview(props: {
  title: string
  titleCase: 'uppercase' | 'natural'
  content: string
  filter: string
}) {
  return (
    <div style={{ width: '300px', height: '300px' }}>
      <SidebarView
        title={props.title}
        titleCase={props.titleCase}
        filter={props.filter || undefined}
      >
        {props.content}
      </SidebarView>
    </div>
  )
}
const meta = {
  title: 'UI/SidebarView',
  component: SidebarPreview,
  args: {
    title: 'Connections',
    titleCase: 'uppercase',
    content: 'Development server',
    filter: 'Filter connections',
  },
  argTypes: {
    title: { control: 'text' },
    titleCase: { control: 'select', options: ['uppercase', 'natural'] },
    content: { control: 'text' },
    filter: { control: 'text' },
  },
} satisfies Meta<typeof SidebarPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Default: Story = {}
export const Empty: Story = { args: { content: '', filter: '' } }
