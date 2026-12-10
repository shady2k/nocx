import type { Component } from 'solid-js'

/**
 * Network — Lucide `network` under ISC.
 * Machines wired together: the Ports module's rail entry in the server rail
 * (nocx-e6kmg.9), which reads listening ports and open connections. `PlugIcon`
 * is the Ports SIDE PANEL's, and this module is the host's own wiring.
 */
const NetworkIcon: Component = () => (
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
    <rect x="16" y="16" width="6" height="6" rx="1" />
    <rect x="2" y="16" width="6" height="6" rx="1" />
    <rect x="9" y="2" width="6" height="6" rx="1" />
    <path d="M5 16v-3a1 1 0 0 1 1-1h12a1 1 0 0 1 1 1v3" />
    <path d="M12 12V8" />
  </svg>
)

export default NetworkIcon
