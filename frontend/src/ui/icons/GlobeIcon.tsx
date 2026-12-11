import type { Component } from 'solid-js'

/**
 * Globe — Lucide `globe` under ISC.
 * A public face of the host: the Nginx module's rail entry in the server rail
 * (nocx-e6kmg.9), which reads the sites that host serves. `PlugIcon` is the
 * Ports panel's and says "a socket", not "a site".
 */
const GlobeIcon: Component = () => (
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
    <circle cx="12" cy="12" r="10" />
    <path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20" />
    <path d="M2 12h20" />
  </svg>
)

export default GlobeIcon
