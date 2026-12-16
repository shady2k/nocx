import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import { Button } from './button'
import { PageHeader } from './page-header'

function HeaderPreview(props: {
  title: string
  description: string
  titleHidden: boolean
  meta: string
  actions: boolean
}) {
  return (
    <PageHeader
      title={props.title}
      description={props.description}
      titleHidden={props.titleHidden}
      meta={props.meta || undefined}
      actions={props.actions ? <Button onClick={() => {}}>Save</Button> : undefined}
    />
  )
}

const meta = {
  title: 'UI/PageHeader',
  component: HeaderPreview,
  args: {
    title: 'Connections',
    description: 'Manage your connections',
    titleHidden: false,
    meta: '3 connections',
    actions: true,
  },
  argTypes: {
    title: { control: 'text' },
    description: { control: 'text' },
    titleHidden: { control: 'boolean' },
    meta: { control: 'text' },
    actions: { control: 'boolean' },
  },
} satisfies Meta<typeof HeaderPreview>
export default meta
type Story = StoryObj<typeof meta>
export const Default: Story = {}
export const HiddenTitle: Story = { args: { titleHidden: true, description: '', meta: '' } }
