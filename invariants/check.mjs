import console from 'node:console'
import { execFileSync, spawnSync } from 'node:child_process'
import { existsSync, mkdtempSync, rmSync } from 'node:fs'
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
const goPaths =
  mode === '--staged'
    ? git([
        'diff',
        '--cached',
        '--name-only',
        '--no-renames',
        '--diff-filter=ACM',
        '-z',
        '--',
        'cmd/',
        'internal/',
      ])
        .toString()
        .split('\0')
        .filter((file) => file.endsWith('.go'))
    : []
if (mode === '--staged' && !rulesChanged && goPaths.length === 0) process.exit(0)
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

const scanTargets = (cwd) => ['cmd', 'internal'].filter((dir) => existsSync(join(cwd, dir)))
const scanArgs = (targets) => [
  'scan',
  '--no-ignore',
  'dot',
  '--no-ignore',
  'global',
  '--no-ignore',
  'exclude',
  '--no-ignore',
  'vcs',
  ...targets,
]

if (!process.exitCode && !mode) {
  const targets = scanTargets(process.cwd())
  if (targets.length !== 0) run(scanArgs(targets))
}
if (!process.exitCode && mode === '--staged' && goPaths.length !== 0) {
  const index = mkdtempSync(join(tmpdir(), 'nocx-invariants-'))
  try {
    git(['checkout-index', '--stdin', '-z', `--prefix=${index}${sep}`], {
      input: `${goPaths.join('\0')}\0`,
    })
    const targets = scanTargets(index)
    if (targets.length !== 0) run(scanArgs(targets), index)
  } finally {
    rmSync(index, { recursive: true, force: true })
  }
}
