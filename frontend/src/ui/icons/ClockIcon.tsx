import type { Component } from 'solid-js'

/**
 * Clock — Lucide `clock` under ISC.
 * A time, not a refresh: the Cron module's rail entry in the server rail
 * (nocx-e6kmg.9), where the module lists scheduled jobs and their last run.
 * `RefreshIcon` means "ask again", which is a different promise.
 */
const ClockIcon: Component = () => (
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
    <path d="M12 6v6l4 2" />
  </svg>
)

export default ClockIcon
