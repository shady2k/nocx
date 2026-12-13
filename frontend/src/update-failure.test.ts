import { afterEach, describe, expect, it } from 'vitest'

import { en } from './i18n/catalogues/en'
import { setActiveLocale } from './i18n/locale-model'
import { isStaleOfferFailure, updateFailureMessage } from './update-failure'

/** The English copy of the two remedies asserted below, read from the catalogue
 *  rather than repeated here, so changing the wording changes one file. */
const VERIFY = en['update.failure.verify']
const UNPACK = en['update.failure.unpack']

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
    expect(updateFailureMessage(new Error('apply: signature verification failed'))).toBe(VERIFY)
    expect(updateFailureMessage(new Error('checksum mismatch: expected a1b2'))).toBe(VERIFY)
  })
})

/**
 * The report behind ALX-3815. The update ran `/usr/bin/lipo`, which on a Mac is
 * an Xcode Command Line Tools shim and answered `exit status 69, You have not
 * agreed to the Xcode license agreements`. The word "verify" is in the failing
 * step's NAME, `verify extracted:`, so the verification row claimed the message
 * and told the person to download the update again — which re-runs the same
 * unlicensed tool. Nothing they can do in the product ends that loop, and what
 * they have to do instead is one command in Terminal.
 */
const LIPO_LICENCE = new Error(
  "update apply: verify extracted: lipo -archs /Applications/.nocx-update-0.10.0/stage/nocx.app/Contents/MacOS/nocx failed: exit status 69\nYou have not agreed to the Xcode license agreements. Please run 'sudo xcodebuild -license' from within a Terminal window to review and agree to the Xcode and Apple SDKs license.",
)

describe('updateFailureMessage on a tool this machine would not run', () => {
  it('names the Xcode licence command instead of a re-download', () => {
    const message = updateFailureMessage(LIPO_LICENCE)

    expect(message).toContain('sudo xcodebuild -license accept')
    expect(message).not.toMatch(/download it again/i)
    expect(message).not.toMatch(/could not be verified/i)
  })

  // The two review cases (ALX-3818, rounds 2 and 3): the install directory is
  // part of the path codesign prints, so any folder whose NAME contains the
  // words lands in the message of an unrelated seal failure. Both were answered
  // with "accept a compiler toolchain's licence" for a bundle that was simply
  // damaged — which is the wrong person, the wrong machine and the wrong fix.
  it.each([
    '/Users/ana/Applications/Xcode License/nocx.app',
    '/Users/ana/Applications/Xcode and Apple SDKs License/nocx.app',
    '/Users/ana/Applications/License/nocx.app',
  ])('is not fooled by a path in %s', (bundle) => {
    const message = updateFailureMessage(
      new Error(
        `update apply: verify extracted: codesign verification of ${bundle} failed (the bundle's signature may have been damaged in transit or extraction): exit status 1`,
      ),
    )

    expect(message).not.toContain('xcodebuild -license accept')
    expect(message).toBe(VERIFY)
  })

  // The sentence Apple's own tool prints, in the two shapes a person meets.
  it.each([
    "You have not agreed to the Xcode license agreements. Please run 'sudo xcodebuild -license' from within a Terminal window.",
    'error: sudo xcodebuild -license accept was never run on this machine',
  ])('recognises the toolchain sentence: %s', (stderr) => {
    const message = updateFailureMessage(new Error(`update apply: verify extracted: ${stderr}`))

    expect(message).toContain('sudo xcodebuild -license accept')
  })

  it('leaves a real verification refusal on the verification remedy', () => {
    expect(updateFailureMessage(new Error('apply: verification failed: sha256 mismatch'))).toBe(
      VERIFY,
    )
  })
})

/**
 * The remedies are copy, so they are only delivered if the Russian catalogue
 * carries them: a key absent from `ru` renders the English fallback silently,
 * and "локали en/ru" would be a claim about a file rather than about what a
 * Russian-speaking person reads. One case per new sentence, in the locale.
 */
describe('the remedies in Russian', () => {
  afterEach(() => setActiveLocale('en'))

  it('tells a Russian-speaking person the Xcode licence command', () => {
    setActiveLocale('ru')
    const message = updateFailureMessage(LIPO_LICENCE)

    expect(message).toContain('sudo xcodebuild -license accept')
    expect(message).not.toMatch(/Xcode tool/i)
    expect(message).toContain('Терминал')
  })

  it('names the releases page when the package cannot be verified or unpacked', () => {
    setActiveLocale('ru')

    expect(updateFailureMessage(new Error('apply: signature verification failed'))).toContain(
      'страницы релизов',
    )
    expect(updateFailureMessage(new Error('update apply: extract: ditto failed'))).toContain(
      'страницы релизов',
    )
  })
})

/**
 * The backend's own sentence for bytes that arrived intact and wrong:
 * `update apply: download artefact: download sha256 mismatch` (internal/update/
 * download.go). The download row claimed it on the word "download" — advising a
 * connection check about a hash mismatch, and hiding the manual install that is
 * the only way out of it.
 */
describe('updateFailureMessage on a hash mismatch', () => {
  it('is a verification failure, not a download one', () => {
    const message = updateFailureMessage(
      new Error('update apply: download artefact: download sha256 mismatch: got a1b2 want c3d4'),
    )

    expect(message).toBe(VERIFY)
    expect(message).not.toMatch(/connection/i)
  })

  it('leaves a genuine download fault on the download remedy', () => {
    expect(updateFailureMessage(new Error('download /tmp/update Errno 5'))).toBe(
      'The update could not be downloaded. Check your connection and try again.',
    )
  })

  // Review round 3: matching the hash by the word "digest" also caught a path
  // in an unrelated failure and moved its hint. The phrase is the backend's.
  it('is not triggered by a path that happens to contain "Digest"', () => {
    const message = updateFailureMessage(
      new Error(
        'update apply: create download file /Users/ana/Library/Updates/Daily Digest/nocx.zip: no space left on device',
      ),
    )

    expect(message).not.toBe(VERIFY)
  })
})

/**
 * A verification or unpack failure is not the person's download being wrong on
 * the first try, so the remedy offers the way out that does not depend on the
 * downloader at all — the releases page (owner, ALX-3815).
 */
describe('the exit every failure offers', () => {
  it('offers a manual install when the package cannot be verified', () => {
    expect(VERIFY).toContain('releases page')
    expect(VERIFY).not.toMatch(/check for updates and download it again/i)
  })

  it('offers a manual install when the package cannot be unpacked', () => {
    const message = updateFailureMessage(new Error('update apply: extract: ditto failed'))

    expect(message).toBe(UNPACK)
    expect(message).toContain('releases page')
  })
})
