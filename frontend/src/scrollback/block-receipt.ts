// The one line a command block says about a shell TRANSITION (nocx-1el2h).
//
// `> ssh dev@host` and `> exit` are the two commands whose whole effect is
// that the person is now somewhere else. Neither prints anything — the remote
// shell takes the screen for the first, and the local prompt returns for the
// second — so the block used to end with an empty body and the kit's
// "This command printed no output.", which reads as a broken command rather
// than as the one fact that matters: this line moved you.
//
// THE RECEIPT IS DERIVED, NEVER RECORDED. Everything it needs is already on
// the block: `ssh` names its destination in its own command text (the
// ssh-transition parser is the owner of what counts as an interactive login,
// and it refuses everything it cannot state faithfully), and `exit` is read in
// the location the block was built in — the remote `user@host` — because a
// local `exit` closes a pane rather than returning from anywhere.
//
// One owner, so a surface that showed the line twice, or worded it two ways,
// cannot exist: block-rows.ts places the sentence and blocks.ts asks the same
// function for nothing else.

import { t } from '../i18n/locale-model'
import { extractDestination } from '../ssh-transition'

/** The block's command as text. The header shows the MASKED command and
 *  `data-recorded-command` holds the full stored text, so this reads the same
 *  source the block displays (ADR-0021) — never a second derivation. */
export function blockCommandTextOf(block: HTMLElement): string {
  const recorded = block.getAttribute('data-recorded-command')
  if (recorded) return recorded
  return block.querySelector('.cmd-header-text')?.textContent ?? ''
}

/** Where the block was built: `user@host` for a remote shell, empty for this
 *  machine. The header is the block's own record of it (blocks.ts's
 *  createHeader), not a value re-read from the pane. */
function blockLocationOf(block: HTMLElement): string {
  return block.querySelector<HTMLElement>(':scope > .cmd-header')?.dataset.location ?? ''
}

/**
 * The receipt this block earns, or null when it is an ordinary command whose
 * empty body really does mean it printed nothing.
 *
 * `Connected to <destination>` for an interactive ssh login. An unsuccessful
 * transition earns no receipt, even if it ended without producing any rows.
 *
 * `Disconnected from <location>` for `exit` inside a remote shell: the block
 * was built while the pane was on the remote host, which is the host the
 * person has just left.
 */
export function blockReceipt(block: HTMLElement): string | null {
  const outcome = block.dataset.outcome
  if (outcome === 'failure' || outcome === 'cancelled') return null

  const command = blockCommandTextOf(block).trim()
  const destination = extractDestination(command)
  if (destination !== '') {
    return t('block.receipt.connected', 'Connected to {destination}', { destination })
  }
  if (command === 'exit') {
    const location = blockLocationOf(block)
    if (location !== '') {
      return t('block.receipt.disconnected', 'Disconnected from {location}', { location })
    }
  }
  return null
}
