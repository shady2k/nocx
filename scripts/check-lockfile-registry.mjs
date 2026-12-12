#!/usr/bin/env node
// The lockfiles name where npm will fetch from, and CI is the first party that
// cannot reach this workspace's private host.
//
// Measured 2026-12-12 (ALX-3842): a pull request rewrote `package-lock.json`
// from a workstation whose npm was pointed at `artifacts.inside.shady2k.ru`,
// and every `resolved` URL in the diff moved to that Nexus. `npm ci` on a
// GitHub runner cannot resolve it, so `ci-pipeline` fell over in 1.4 minutes —
// and the eight `ci-e2e` legs, already started on `needs: changes`, kept
// downloading images and running for 21–27 minutes each. ~185 runner-minutes
// were spent proving what a two-line check answers in a second.
//
// THE RULE IS EXACTLY ONE: no URL in either lockfile may name
// `inside.shady2k.ru` or a subdomain of it. That is the host a GitHub runner
// cannot reach, and the one this workspace's npm resolves against by default.
// Every other source passes — `registry.npmjs.org`, `registry.yarnpkg.com`, a
// GitHub tarball, any other public registry — because this gate does not own
// what a dependency pins: `npm ci` answers that, and a list of blessed hosts
// here would refuse a tree for being unusual rather than for being
// unreachable. Measured 2026-12-12 (ALX-3859): a public `registry.yarnpkg.com`
// tarball exited 1 under the first version of this file, which had a
// `PUBLIC_HOSTS` allowlist.
//
// THE VALUES, NOT THE RAW TEXT (ALX-3859): the lockfile is parsed and every
// string in it is read, so `https:\/\/nexus.inside.shady2k.ru\/...` and
// `https://nexus.inside.shady2k.ru/...` are one address. A regex over the
// source text read the first spelling as a different string and passed it.
//
// THE INDEX, NOT THE WORKING TREE, under `--staged` (ALX-3859): what ships is
// what git staged, and a lockfile fixed in the editor after `git add` without
// restaging it still lands with the private host in it. `git show :<path>` is
// what the commit will carry, which is why `.githooks/pre-commit` runs that
// mode. Without it the gate reads the two files `npm ci` installs from, which
// is what CI wants.
//
//   node scripts/check-lockfile-registry.mjs            # the working tree
//   node scripts/check-lockfile-registry.mjs --staged   # the commit's index
import { execFileSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { basename, dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

/** The lockfiles `npm ci` installs from. */
export const LOCKFILES = ['package-lock.json', 'frontend/package-lock.json']

/** The host, with everything under it, that a GitHub runner cannot reach. */
export const PRIVATE_HOST = 'inside.shady2k.ru'

/**
 * True for the private host and its subdomains. This is the gate's whole
 * refusal rule — a lockfile naming anything else is `npm ci`'s business.
 */
export function isPrivateHost(host) {
  const h = String(host).toLowerCase().replace(/\.$/, '')
  return h === PRIVATE_HOST || h.endsWith(`.${PRIVATE_HOST}`)
}

/** The host of a URL, or '' when it cannot be read. */
export function hostOf(url) {
  try {
    return new URL(url).hostname
  } catch {
    return ''
  }
}

/**
 * Every HTTP(S) URL a parsed lockfile holds, in any string field: `resolved`
 * and `_resolved` are where npm installs from, and `from`, `link` and whatever
 * npm adds next are where the same private host will turn up next.
 */
export function lockfileUrls(lockfile) {
  const found = []
  const walk = (value) => {
    if (typeof value === 'string') {
      for (const match of value.matchAll(/https?:\/\/[^\s"'\\]+/g)) found.push(match[0])
    } else if (Array.isArray(value)) {
      for (const item of value) walk(item)
    } else if (value && typeof value === 'object') {
      for (const item of Object.values(value)) walk(item)
    }
  }
  walk(lockfile)
  return [...new Set(found)]
}

/**
 * What is wrong with one lockfile's text, as `{ url, reason }` entries. An empty
 * array is a pass.
 */
export function lockfileProblems(text) {
  let lockfile
  try {
    lockfile = JSON.parse(text)
  } catch {
    return [{ url: '', reason: 'the lockfile is not valid JSON' }]
  }
  const problems = []
  for (const url of lockfileUrls(lockfile)) {
    const host = hostOf(url)
    if (!host) {
      problems.push({ url, reason: 'the URL cannot be parsed' })
    } else if (isPrivateHost(host)) {
      problems.push({ url, reason: `a GitHub runner cannot reach ${host}` })
    }
  }
  return problems
}

/** One lockfile's text: from the index under `--staged`, else from disk. */
function lockfileText(root, file, { staged }) {
  if (!staged) return readFileSync(join(root, file), 'utf8')
  return execFileSync('git', ['show', `:${file}`], {
    cwd: root,
    encoding: 'utf8',
    maxBuffer: 256 * 1024 * 1024,
    stdio: ['ignore', 'pipe', 'ignore'],
  })
}

/** The same answer for the files this checkout holds, as one list of findings. */
export function checkLockfiles(root = process.cwd(), { staged = false } = {}) {
  const failures = []
  for (const file of LOCKFILES) {
    let text
    try {
      text = lockfileText(root, file, { staged })
    } catch {
      failures.push({ file, url: '', reason: 'the lockfile is missing' })
      continue
    }
    for (const problem of lockfileProblems(text)) failures.push({ file, ...problem })
  }
  return failures
}

export function reResolveCommand(file) {
  const dir = dirname(file)
  const name = basename(file)
  // Both stores of a recorded URL go, and this is the whole point: npm answers
  // "up to date" from the lockfile alone, and reuses `node_modules/.package-lock.json`
  // when it is there — measured 2026-12-12 (ALX-3867): the Nexus survived a
  // command that removed only the lockfile, and survived one that removed only
  // `node_modules`. The old lockfile is in git, so deleting it costs nothing.
  const command = `rm -rf node_modules ${name} && npm install --package-lock-only --registry=https://registry.npmjs.org`
  return dir === '.' ? command : `(cd ${dir} && ${command})`
}

/** The gate's one-line-per-finding report; `null` when it passes. */
export function report(failures) {
  if (failures.length === 0) return null
  const files = [...new Set(failures.map(({ file }) => file))]
  return [
    'A lockfile names something a GitHub runner cannot reach:',
    ...failures.map(({ file, url, reason }) => `  ${file}: ${url || '(none)'} — ${reason}`),
    '',
    'Rebuild it against the public registry, from the directory that holds it:',
    'the URLs npm resolves through are recorded both in the lockfile and in',
    'node_modules/.package-lock.json, so both have to go.',
    ...files.map((file) => `  ${reResolveCommand(file)}`),
    'Read the diff before committing: a clean build can move versions.',
    'Do not hand-edit a URL into the public shape.',
  ].join('\n')
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  const args = process.argv.slice(2)
  const unknown = args.filter((arg) => arg !== '--staged')
  if (unknown.length > 0) {
    console.error(`check-lockfile-registry: unknown argument: ${unknown[0]}`)
    process.exit(2)
  }
  const staged = args.includes('--staged')
  const failures = checkLockfiles(process.cwd(), { staged })
  const text = report(failures)
  if (text) {
    console.error(text)
    process.exit(1)
  }
  console.log(
    `${staged ? 'staged l' : 'l'}ockfiles resolve from public sources (${LOCKFILES.join(', ')})`,
  )
}
