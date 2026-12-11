import type { Component } from 'solid-js'

/**
 * Database — Lucide `database` under ISC.
 * Rows kept in one place: the Database module's rail entry in the server rail
 * (nocx-e6kmg.9), which reads databases and their schemas.
 */
const DatabaseIcon: Component = () => (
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
    <ellipse cx="12" cy="5" rx="9" ry="3" />
    <path d="M3 5v14a9 3 0 0 0 18 0V5" />
    <path d="M3 12a9 3 0 0 0 18 0" />
  </svg>
)

export default DatabaseIcon
