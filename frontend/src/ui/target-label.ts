/**
 * Shared target-label classification for C4b (nocx-zdme4.4, AD-8).
 *
 * One owner for answering "where does this action run?" across the unified
 * Run/Ask composer (`ComposerFrame`) and assistant/server-panel approval cards
 * (`AgentApprovalPrompt`). Environment tiers are always rendered as explicit
 * visible text (`LOCAL`, `STAGE`, `PROD`, `SSH`) — never conveyed by color alone.
 */

export type TargetTier = 'local' | 'stage' | 'prod' | 'ssh'

export interface TargetLabel {
  readonly tier: TargetTier
  readonly badge: 'LOCAL' | 'STAGE' | 'PROD' | 'SSH'
  readonly host: string
  /** Visible text combining tier and host (e.g. `PROD · prod-eu-1`, `LOCAL`). */
  readonly text: string
}

const PROD_TOKEN_RE = /(^|[._-])(prod|prd|production)([._-]|$)/i
const STAGE_TOKEN_RE = /(^|[._-])(stage|stg|staging)([._-]|$)/i

function hostPart(raw: string): string {
  const withoutUser = raw.includes('@') ? raw.slice(raw.lastIndexOf('@') + 1) : raw
  // Strip trailing :port for non-IPv6 hostnames.
  if (withoutUser.startsWith('[')) {
    const end = withoutUser.indexOf(']')
    return end >= 0 ? withoutUser.slice(1, end) : withoutUser
  }
  const colon = withoutUser.lastIndexOf(':')
  return colon >= 0 ? withoutUser.slice(0, colon) : withoutUser
}

/**
 * Classify a machine string (`''`/`undefined` for local, `user@host`, or `host`)
 * into a C4b target tier. Falls back to `'ssh'` for remote hosts that do not
 * carry an explicit stage/prod token so a host is never mislabeled.
 */
export function classifyTargetTier(host?: string): TargetTier {
  const trimmed = (host ?? '').trim()
  if (trimmed === '') return 'local'
  const hostname = hostPart(trimmed)
  if (PROD_TOKEN_RE.test(hostname)) return 'prod'
  if (STAGE_TOKEN_RE.test(hostname)) return 'stage'
  return 'ssh'
}

/**
 * Build the explicit visible target label for a local or remote host.
 */
export function describeTarget(host?: string): TargetLabel {
  const trimmed = (host ?? '').trim()
  const tier = classifyTargetTier(trimmed)
  if (tier === 'local') {
    return { tier: 'local', badge: 'LOCAL', host: '', text: 'LOCAL' }
  }
  const badge = tier === 'prod' ? 'PROD' : tier === 'stage' ? 'STAGE' : 'SSH'
  return {
    tier,
    badge,
    host: trimmed,
    text: `${badge} · ${trimmed}`,
  }
}

/**
 * Map a target tier to the UI Kit Badge tone. Always paired with explicit text.
 */
export function targetTierBadgeTone(tier: TargetTier): 'neutral' | 'info' | 'warning' {
  if (tier === 'prod') return 'warning'
  if (tier === 'stage' || tier === 'ssh') return 'info'
  return 'neutral'
}
