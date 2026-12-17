import { For, type Component } from 'solid-js'
import { Dynamic } from 'solid-js/web'
import type { Meta, StoryObj } from 'storybook-solidjs-vite'
import * as icons from './icons'

function IconGallery(props: { size: number; className: string }) {
  const entries = Object.entries(icons).filter(([name]) => name.endsWith('Icon'))
  return (
    <div style={{ display: 'flex', 'flex-wrap': 'wrap', gap: '20px' }}>
      <For each={entries}>
        {([name, icon]) => (
          <div style={{ width: '140px', display: 'grid', gap: '8px' }}>
            <span
              class={props.className}
              style={{
                width: `${props.size}px`,
                height: `${props.size}px`,
                display: 'inline-flex',
              }}
            >
              <Dynamic component={icon as Component} />
            </span>
            <span>{name}</span>
          </div>
        )}
      </For>
    </div>
  )
}
const meta = {
  title: 'UI/Icons',
  component: IconGallery,
  args: { size: 24, className: '' },
  argTypes: {
    size: { control: { type: 'number', min: 8, max: 96 } },
    className: { control: 'text' },
  },
} satisfies Meta<typeof IconGallery>
export default meta
type Story = StoryObj<typeof meta>
export const Gallery: Story = {}
