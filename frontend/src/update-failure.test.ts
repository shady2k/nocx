import { describe, expect, it } from 'vitest'

import { isStaleOfferFailure, updateFailureMessage } from './update-failure'

/**
 * A reconcile refusal caused by debris (nocx-vh2hr.1.14) used to reach the
 * person as "The update could not finish", which is true of nothing and names
 * nothing: retrying it can never succeed. The backend now sends the blocking
 * path; the toast names it and says which step clears it, and it still says
 * only what the backend's own stable words allow.
 */
describe('updateFailureMessage on a reconcile refusal', () => {
  it('names the blocking path and what to do with it', () => {
    const error = new Error(
      "update apply: reconcile before apply: reconcile: the backup at /Applications/.nocx-backup.app is not nocx's own bundle, and this update will not delete another application's copy — move or remove it, then try again",
    )

    expect(updateFailureMessage(error)).toBe(
      'The update is blocked by /Applications/.nocx-backup.app, which is not nocx’s own. Move or remove it, then try again.',
    )
  })

  it('names the swap path the same way', () => {
    const error = new Error(
      "reconcile: the swap at /Applications/.nocx-swap.app is not nocx's own bundle, and this update will not delete another application's copy — move or remove it, then try again",
    )

    expect(updateFailureMessage(error)).toBe(
      'The update is blocked by /Applications/.nocx-swap.app, which is not nocx’s own. Move or remove it, then try again.',
    )
  })

  it('still hides anything the backend said beyond the managed path', () => {
    const error = new Error(
      "reconcile: the backup at /Applications/.nocx-backup.app is not nocx's own bundle — move or remove it, then try again: read /private/var Errno 13",
    )

    expect(updateFailureMessage(error)).toBe(
      'The update is blocked by /Applications/.nocx-backup.app, which is not nocx’s own. Move or remove it, then try again.',
    )
  })

  it('falls back to the generic sentence when no managed path is named', () => {
    const error = new Error("reconcile: the backup at elsewhere is not nocx's own bundle")

    expect(updateFailureMessage(error)).toBe(
      'The update could not finish. Try again, or install the latest release manually.',
    )
  })
})

/**
 * An offer the backend no longer holds (nocx-vh2hr.1.35). The refusal says "the
 * verified update offer changed", and the signature pattern below used to read
 * the word "verified" in it: the person was told their download could not be
 * trusted when the truth was that their offer was older than their check, and
 * the remedy for a signature failure — download it again — is not the remedy
 * for a stale id.
 */
describe('updateFailureMessage on an offer the backend no longer holds', () => {
  const STALE = new Error('the verified update offer changed — check for updates again')

  it('treats it as a recoverable offer, not a verification failure', () => {
    const message = updateFailureMessage(STALE)
    expect(message).toBe(
      'The update you were offered is no longer available. Check for updates again to get the current one.',
    )
    expect(message).not.toMatch(/could not be verified/i)
  })

  it('is recognisable by the controller that offers the fresh check', () => {
    expect(isStaleOfferFailure(STALE)).toBe(true)
    expect(isStaleOfferFailure(new Error('download sha256 mismatch'))).toBe(false)
  })

  it('still maps a real verification refusal to the verify remedy', () => {
    expect(updateFailureMessage(new Error('apply: signature verification failed'))).toBe(
      'The update could not be verified. Check for updates and download it again.',
    )
    expect(updateFailureMessage(new Error('checksum mismatch: expected a1b2'))).toBe(
      'The update could not be verified. Check for updates and download it again.',
    )
  })
})
