import type { Component } from 'solid-js'

/** Monitor — Lucide `monitor` under ISC; the glyph a host-bound tab's header
 *  wears for the LOCAL machine (nocx-y5jx1). `Server` stays the remote
 *  host's: one glyph per answer, and "this computer" is not a server. */
const MonitorIcon: Component = () => (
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
    <rect width="20" height="14" x="2" y="3" rx="2" />
    <line x1="8" x2="16" y1="21" y2="21" />
    <line x1="12" x2="12" y1="17" y2="21" />
  </svg>
)

export default MonitorIcon
