import { t } from './i18n/locale-model'

/** Backend refusals are safe sentences; match only their stable text so a
 * wrapped path or platform errno never reaches the person. Detailed operation
 * failures use a remedy rather than leaking filesystem or verifier details. */
const REFUSALS = [
  'cannot install the update; allow writes to Applications and try again',
  'cannot find your home folder — check your account settings and try again',
  'the Applications folder is not writable — allow writes to Applications and try again',
  'the AppImage directory is not writable — move the AppImage to a directory you can write to, launch it there, and try again',
  'this is a development build; self-update is not available',
  'this is not a distributed AppImage build',
  'rollback: this was a first installation, with no previous target to restore',
  'the update install target is unavailable',
  'this window cannot quit the application',
  'state directory is not configured',
] as const

/**
 * A tool the update ran on THIS machine refused, rather than the download being
 * wrong (ALX-3815). The remedy is the tool's own step, because retrying re-runs
 * the same tool: told to "download it again" the person loops, and nothing they
 * do in nocx ends it.
 *
 * Matched BEFORE the failure patterns below, and that order is the fix.
 * `verify extracted: lipo -archs … exit status 69 — You have not agreed to the
 * Xcode license agreements` contains the word "verify", so the verification row
 * claimed it and answered with a re-download that could never succeed. The word
 * is the operation's name, not a diagnosis.
 *
 * What is matched is the TOOLCHAIN'S OWN SENTENCE, never the words that name it
 * anywhere in the message. Both patterns are things only that diagnostic says:
 * a sentence ("You have not agreed to the Xcode …") and a command it tells you to
 * run (`xcodebuild -license`). Two review rounds proved why that distinction is
 * load-bearing and not pedantry — a plain word match also fires on the install
 * directory, and `~/Applications/Xcode and Apple SDKs License/` or
 * `~/Applications/Xcode License/` is a folder a person can have, whose name then
 * appears in every path codesign prints. A damaged seal would have been answered
 * with "accept a compiler toolchain's licence" in exactly the case where the
 * bundle is the thing at fault.
 */
const TOOLCHAIN_REFUSALS: readonly { pattern: RegExp; key: string; fallback: string }[] = [
  {
    pattern: /have not agreed to the xcode|xcodebuild -license/i,
    key: 'update.failure.xcodeLicense',
    fallback:
      'macOS would not run the Xcode tool that checks the downloaded app, because its licence has not been accepted. Run `sudo xcodebuild -license accept` in Terminal, then check for updates again.',
  },
]

const FAILURES: readonly { pattern: RegExp; key: string; fallback: string }[] = [
  {
    // The hash check's own sentence, before the download row: the backend says
    // `update apply: download artefact: download sha256 mismatch` (download.go),
    // so the word "download" is in it and used to win — telling the person to
    // check their connection about bytes that arrived intact and wrong, and
    // hiding the manual install. The phrase is the one Go emits, not the words
    // around it: a bare "digest" also matched a path such as `…/Daily Digest/…`
    // in an unrelated download failure, and moved that hint for no reason.
    pattern: /download sha256 mismatch/i,
    key: 'update.failure.verify',
    fallback:
      'The update could not be verified, so it was not installed. Try the download again, and if it fails the same way, install the latest release from the releases page.',
  },
  {
    pattern: /download|fetch/i,
    key: 'update.failure.download',
    fallback: 'The update could not be downloaded. Check your connection and try again.',
  },
  {
    // Everything else that names the seal or the bytes directly. It sits after
    // the download row on purpose: a failure that says "download" is a download
    // failure unless it is the hash sentence recognised above.
    pattern: /verif|signature|checksum|sha-?256|digest|hash mismatch/i,
    key: 'update.failure.verify',
    fallback:
      'The update could not be verified, so it was not installed. Try the download again, and if it fails the same way, install the latest release from the releases page.',
  },
  {
    pattern: /extract|unpack|archive/i,
    key: 'update.failure.unpack',
    fallback:
      'The update could not be unpacked, so it was not installed. Check that there is free space on the disk and try again, or install the latest release from the releases page.',
  },
  {
    pattern: /exchange|rename|permission|not writable|read.only/i,
    key: 'update.failure.replace',
    fallback:
      'The update could not replace the app. Allow writes to the app’s folder and try again.',
  },
  {
    pattern: /not installed|install target|app bundle/i,
    key: 'update.failure.notInstalled',
    fallback:
      'This copy of nocx cannot be updated here. Install the latest release in a folder you can write to, then try again.',
  },
]

/**
 * Two refusals whose backend sentence is a STATEMENT rather than a remedy:
 * "self-update is not available" and "not a distributed AppImage build" say
 * what cannot happen and leave the person with nothing to do (review,
 * nocx-1ebrs.66.1.1). These keep the backend's own words and add the step.
 * They are matched before the plain refusals because both start with one.
 */
const REFUSAL_REMEDIES: readonly { match: string; key: string; fallback: string }[] = [
  {
    match: 'this is a development build; self-update is not available',
    key: 'update.failure.devBuild',
    fallback:
      'this is a development build; self-update is not available — run a release build, or use the package manager that installed nocx',
  },
  {
    match: 'this is not a distributed AppImage build',
    key: 'update.failure.appImage',
    fallback:
      'this is not a distributed AppImage build — download the AppImage from the releases page, or use the package manager that installed nocx',
  },
]

/**
 * The two names reconcile owns, and the only refusal that names an exact path
 * (nocx-vh2hr.1.14). A managed name holding somebody else's bundle stops every
 * update, and retrying changes nothing; the person needs the path to clear it.
 * The path is captured from its leading slash up to the fixed suffix — the
 * backend builds it from the install directory, and everything around it stays
 * the toast's own words, so no errno or plist detail reaches the person.
 */
const MANAGED_DEBRIS_PATH = /(\/[^\n]*?\.nocx-(?:swap|backup)\.app)/

const MANAGED_DEBRIS_REFUSAL = "is not nocx's own"

/** The managed bundle a refusal names, or null when it names none. ONE OWNER
 *  for the pattern: the toast names the path inside its remedy and the copied
 *  details list it as a field (nocx-vh2hr.1.16). */
export function managedDebrisPath(text: string): string | null {
  return MANAGED_DEBRIS_PATH.exec(text)?.[1] ?? null
}

/**
 * The refusal a stale offer earns (nocx-vh2hr.1.35): the backend no longer
 * holds the offer whose id the person clicked (main.go's ApplyUpdate). It used
 * to be read as a signature failure, because the sentence contains the word
 * "verified" — so somebody whose offer was merely older than their check was
 * told their download could not be trusted, and told to download it again.
 *
 * ONE OWNER for the recognition: [updateFailureMessage] words it, and the
 * controller asks [isStaleOfferFailure] whether to offer the fresh check that
 * is the actual remedy.
 */
const STALE_OFFER_REFUSAL = /the verified update offer changed/i

/** True when [error] is the backend refusing an offer it no longer holds.
 *  Recoverable by asking again — never a verification failure. */
export function isStaleOfferFailure(error: unknown): boolean {
  return STALE_OFFER_REFUSAL.test(error instanceof Error ? error.message : String(error))
}

export function updateFailureMessage(error: unknown): string {
  const text = error instanceof Error ? error.message : String(error)
  // Before the patterns below: "verified" is in this sentence and is a false
  // friend, and the remedy is a fresh check rather than a new download.
  if (STALE_OFFER_REFUSAL.test(text)) {
    return t(
      'update.failure.offerChanged',
      'The update you were offered is no longer available. Check for updates again to get the current one.',
    )
  }
  if (text.includes(MANAGED_DEBRIS_REFUSAL)) {
    const blocked = managedDebrisPath(text)
    if (blocked) {
      return t(
        'update.failure.blocked',
        'The update is blocked by {path}, which is not nocx’s own. Move or remove it, then try again.',
        { path: blocked },
      )
    }
  }
  const remedied = REFUSAL_REMEDIES.find((row) => text.includes(row.match))
  if (remedied) return t(remedied.key, remedied.fallback)
  const refusal = REFUSALS.find((message) => text.includes(message))
  if (refusal) return refusal
  const toolchain = TOOLCHAIN_REFUSALS.find((row) => row.pattern.test(text))
  if (toolchain) return t(toolchain.key, toolchain.fallback)
  const failure = FAILURES.find((row) => row.pattern.test(text))
  if (failure) return t(failure.key, failure.fallback)
  return t(
    'update.failure.generic',
    'The update could not finish. Try again, or install the latest release manually.',
  )
}
