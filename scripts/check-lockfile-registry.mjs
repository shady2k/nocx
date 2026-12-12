#!/usr/bin/env node
// The lockfiles name where npm will fetch from, and CI is the first party that
// cannot reach a private host.
//
// Measured 2026-12-12 (ALX-3842): a pull request rewrote `package-lock.json`
// from a workstation whose npm was pointed at `artifacts.inside.shady2k.ru`,
// and every `resolved` URL in the diff moved to that Nexus. `npm ci` on a
// GitHub runner cannot resolve it, so `ci-pipeline` fell over in 1.4 minutes —
// and the eight `ci-e2e` legs, already started on `needs: changes`, kept
// downloading images and running for 21–27 minutes each. ~185 runner-minutes
// were spent proving what a two-line check answers in a second.
//
// The gate is deterministic and reads the two files npm installs from:
//
//   node scripts/check-lockfile-registry.mjs
//
// Every HTTP(S) `resolved` (and legacy `_resolved`) URL must point at a public
// source a runner can reach — `registry.npmjs.org` for ordinary tarballs, and
// the git hosts npm uses when a dependency is a repository. Anything else is
// refused by name, because the class of defect is "this lockfile was resolved
// against something only one machine can see", not one host: a private mirror,
// a LAN IP, a `.internal` name and `localhost` all fail the same way on a
// runner and all fail here.
//
// A private host anywhere in the file is refused too, not only inside a
// `resolved` value: npm keeps the registry it used in more than one place, and
// a check that reads one of them is a check that misses the next shape.
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

/** The lockfiles `npm ci` installs from. */
export const LOCKFILES = ['package-lock.json', 'frontend/package-lock.json']

/**
 * Hosts a GitHub runner can reach for a tarball or a repository. Extend it
 * deliberately — a new entry is a new public source, which is the thing being
 * promised here — never to admit a mirror.
 */
export const PUBLIC_HOSTS = new Set([
  'registry.npmjs.org',
  'github.com',
  'codeload.github.com',
  'objects.githubusercontent.com',
  'gitlab.com',
  'bitbucket.org',
])

/** True for an address that only exists inside a network nobody else is on. */
export function isPrivateHost(host) {
  const h = host.toLowerCase()
  if (h === 'localhost' || h === '0.0.0.0') return true
  if (/^(?:127|10)\./.test(h)) return true
  if (/^192\.168\./.test(h)) return true
  if (/^172\.(?:1[6-9]|2\d|3[01])\./.test(h)) return true
  if (/^169\.254\./.test(h)) return true
  if (h.startsWith('[') || h.includes(':')) return true // any IPv6 literal
  if (/\.(?:local|localdomain|internal|intranet|lan|corp|home\.arpa)$/.test(h)) return true
  // This workspace's own private services: the Nexus that leaked, its mirror
  // names, and anything else the owner runs under the domain.
  if (/(?:^|\.)shady2k\.(?:ru|local)$/.test(h)) return true
  return false
}

/** Every `"resolved": "<url>"` (and legacy `_resolved`) an HTTP(S) URL names. */
export function resolvedUrls(text) {
  const found = []
  for (const match of text.matchAll(/"(?:_?resolved)":\s*"(https?:\/\/[^"]+)"/g)) {
    found.push(match[1])
  }
  return found
}

/** Every HTTP(S) URL in the file, whatever field it sits in. */
export function httpUrls(text) {
  return [...text.matchAll(/https?:\/\/[^\s"'\\)]+/g)].map((match) => match[0])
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
 * What is wrong with one lockfile's text, as `{ url, reason }` entries. An empty
 * array is a pass.
 */
export function lockfileProblems(text) {
  const problems = []
  for (const url of resolvedUrls(text)) {
    const host = hostOf(url)
    if (!host) {
      problems.push({ url, reason: 'the URL cannot be parsed' })
      continue
    }
    if (isPrivateHost(host)) {
      problems.push({ url, reason: `a GitHub runner cannot reach ${host}` })
      continue
    }
    if (!PUBLIC_HOSTS.has(host.toLowerCase())) {
      problems.push({
        url,
        reason: `${host} is not a public source this repository resolves from`,
      })
    }
  }
  // `resolved` is the field npm installs from; this catches the same private
  // host left in any other field, which is where the next leak will be.
  for (const url of httpUrls(text)) {
    const host = hostOf(url)
    if (host && isPrivateHost(host)) {
      const known = problems.some((problem) => problem.url === url)
      if (!known) problems.push({ url, reason: `a GitHub runner cannot reach ${host}` })
    }
  }
  return problems
}

/** The same answer for the files a checkout has, as one list of lines. */
export function checkLockfiles(root = process.cwd()) {
  const failures = []
  for (const file of LOCKFILES) {
    let text
    try {
      text = readFileSync(join(root, file), 'utf8')
    } catch {
      failures.push({ file, url: '', reason: 'the lockfile is missing' })
      continue
    }
    for (const problem of lockfileProblems(text)) failures.push({ file, ...problem })
  }
  return failures
}

/** The gate's one-line-per-finding report; `null` when it passes. */
export function report(failures) {
  if (failures.length === 0) return null
  const lines = [
    'A lockfile resolves against something a CI runner cannot reach:',
    ...failures.map(({ file, url, reason }) => `  ${file}: ${url || '(none)'} — ${reason}`),
    '',
    'Re-resolve the lockfile against the public registry (npm config set',
    'registry https://registry.npmjs.org/ && rm -rf node_modules && npm install)',
    'and commit the result. Do not hand-edit a URL into the public shape.',
  ]
  return lines.join('\n')
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  const failures = checkLockfiles()
  const text = report(failures)
  if (text) {
    console.error(text)
    process.exit(1)
  }
  console.log(`lockfiles resolve from public sources (${LOCKFILES.join(', ')})`)
}
