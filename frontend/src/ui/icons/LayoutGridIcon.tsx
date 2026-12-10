import type { Component } from 'solid-js'

/**
 * LayoutGrid — Lucide `layout-grid` under ISC.
 * Several small panels side by side: the Widgets module's rail entry in the
 * server rail (nocx-e6kmg.9), which shows read-only cards about the host.
 * `SlidersHorizontalIcon` is arrangement, and this is content already arranged.
 */
const LayoutGridIcon: Component = () => (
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
    <rect width="7" height="7" x="3" y="3" rx="1" />
    <rect width="7" height="7" x="14" y="3" rx="1" />
    <rect width="7" height="7" x="14" y="14" rx="1" />
    <rect width="7" height="7" x="3" y="14" rx="1" />
  </svg>
)

export default LayoutGridIcon
