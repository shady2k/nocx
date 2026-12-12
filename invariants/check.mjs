import console from 'node:console'
import { execFileSync, spawnSync } from 'node:child_process'
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, sep } from 'node:path'
import process from 'node:process'
import { URL, fileURLToPath } from 'node:url'

const config = fileURLToPath(new URL('sgconfig.yml', import.meta.url))
const bin = fileURLToPath(
  new URL(
    `../node_modules/.bin/ast-grep${process.platform === 'win32' ? '.cmd' : ''}`,
    import.meta.url,
  ),
)
const [mode, ...extra] = process.argv.slice(2)
if (extra.length || (mode && mode !== '--staged' && mode !== '--fixtures')) {
  console.error('usage: node invariants/check.mjs [--staged | --fixtures]')
  process.exit(2)
}

const git = (args, options) => execFileSync('git', args, options)
const staged =
  mode === '--staged'
    ? git(['diff', '--cached', '--name-only', '--no-renames', '-z']).toString().split('\0')
    : []
const rulesChanged = staged.some((file) => file.startsWith('invariants/'))
const assistantPaths =
  mode === '--staged'
    ? git([
        'diff',
        '--cached',
        '--name-only',
        '--no-renames',
        '--diff-filter=ACM',
        '-z',
        '--',
        'internal/assistant/',
      ])
        .toString()
        .split('\0')
        .filter((file) => file.endsWith('.go'))
    : []
// Lock files are checked before the analyzer runs, and need none of it: a
// registry the runner cannot reach stops `npm ci` before any check starts.
const LOCK_FILES = ['package-lock.json', 'frontend/package-lock.json']
const PUBLIC_REGISTRY_HOST = 'registry.npmjs.org'

function resolvedThroughOtherRegistry(path, fromIndex) {
  const text = fromIndex
    ? spawnSync('git', ['show', `:0:${path}`], { encoding: 'utf8' }).stdout
    : existsSync(path)
      ? readFileSync(path, 'utf8')
      : ''
  if (!text) return []
  let lock
  try {
    lock = JSON.parse(text)
  } catch {
    return []
  }
  const found = []
  const visit = (node) => {
    if (Array.isArray(node)) {
      for (const item of node) visit(item)
      return
    }
    if (!node || typeof node !== 'object') return
    for (const [key, value] of Object.entries(node)) {
      if (key === 'resolved' && typeof value === 'string') {
        // `git+…`, `file:…` and friends are not registry fetches.
        if (/^https?:\/\//.test(value) && new URL(value).host !== PUBLIC_REGISTRY_HOST) {
          found.push(value)
        }
      } else if (value && typeof value === 'object') {
        visit(value)
      }
    }
  }
  visit(lock)
  return found
}

const lockFiles =
  mode === '--staged' ? staged.filter((file) => LOCK_FILES.includes(file)) : mode ? [] : LOCK_FILES
const unroutable = lockFiles.flatMap((file) =>
  resolvedThroughOtherRegistry(file, mode === '--staged').map((url) => ({ file, url })),
)
if (unroutable.length !== 0) {
  const shown = unroutable.slice(0, 5).map(({ file, url }) => `  ${file}: ${url}`)
  if (unroutable.length > shown.length)
    shown.push(`  … and ${unroutable.length - shown.length} more`)
  console.error(
    [
      `${unroutable.length} package(s) resolve from a registry that is not public:`,
      ...shown,
      '',
      'A GitHub-hosted runner has no route to an internal registry, so `npm ci` stops',
      'with ENOTFOUND before any check runs — the whole job is red for an address.',
      'Replace the base URL and keep the package path, for every `resolved` above:',
      '  https://registry.npmjs.org/<path>',
      'The `integrity` value is the content hash, not the address, so it stays as it is.',
    ].join('\n'),
  )
  process.exit(1)
}

if (mode === '--staged' && !rulesChanged && assistantPaths.length === 0) process.exit(0)
if (!existsSync(bin)) {
  console.error('The invariant checks require ast-grep. Run npm ci at the repository root.')
  process.exit(2)
}

function run(args, cwd = process.cwd()) {
  const result = spawnSync(bin, [...args, '--config', config, '--color', 'never'], {
    cwd,
    encoding: 'utf8',
    shell: process.platform === 'win32',
  })
  if (result.status === 0) return
  process.stderr.write(result.stderr ?? '')
  process.stderr.write(result.stdout ?? '')
  if (result.error) console.error(result.error.message)
  process.exitCode = result.status || 2
}

if (mode === '--fixtures' || rulesChanged) run(['test', '--skip-snapshot-tests'])

const scan = [
  'scan',
  '--no-ignore',
  'dot',
  '--no-ignore',
  'global',
  '--no-ignore',
  'exclude',
  '--no-ignore',
  'vcs',
  'internal/assistant',
]
if (!process.exitCode && !mode) run(scan)
if (!process.exitCode && mode === '--staged' && assistantPaths.length !== 0) {
  const index = mkdtempSync(join(tmpdir(), 'nocx-invariants-'))
  try {
    git(['checkout-index', '--stdin', '-z', `--prefix=${index}${sep}`], {
      input: `${assistantPaths.join('\0')}\0`,
    })
    run(scan, index)
  } finally {
    rmSync(index, { recursive: true, force: true })
  }
}
