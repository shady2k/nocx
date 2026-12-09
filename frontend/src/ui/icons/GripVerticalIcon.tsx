import type { Component } from 'solid-js'

/**
 * Six dots in two columns — Lucide `grip-vertical` under ISC. A HANDLE: the
 * thing you grab to drag a row, and nothing else.
 *
 * It exists because the rearrangement dialog used `ArrowDownUpIcon` for the
 * grip, which is the activity bar's Operations glyph — so the row read
 * `↕ ↕ Operations` and the same mark meant two things one line apart
 * (ALX-3291). A grab handle is a grip, not an arrow: arrows say something
 * moves, a grip says THIS is what you move.
 *
 * Uses currentColor so it follows the container's text colour.
 */
const GripVerticalIcon: Component = () => (
  <svg
    xmlns="http://www.w3.org/2000/svg"
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    stroke-width="2"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
  >
    <circle cx="9" cy="12" r="1" />
    <circle cx="9" cy="5" r="1" />
    <circle cx="9" cy="19" r="1" />
    <circle cx="15" cy="12" r="1" />
    <circle cx="15" cy="5" r="1" />
    <circle cx="15" cy="19" r="1" />
  </svg>
)

export default GripVerticalIcon
