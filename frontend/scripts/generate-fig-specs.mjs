#!/usr/bin/env node
/**
 * Build-time static extractor for withfig/autocomplete (MIT).
 *
 * Parses TypeScript spec files with the TypeScript compiler AST ONLY — it
 * NEVER imports, evaluates, or executes any upstream spec or generator.
 *
 * Output schema (v1):
 *   {
 *     schemaVersion: 1,
 *     source: 'withfig/autocomplete',
 *     commit: '<40-char sha>',
 *     license: 'MIT',
 *     commands: {
 *       [commandName]: {
 *         description?: string,
 *         options?: Array<{ names: string[], description?: string }>,
 *         subcommands?: Record<string, SpecNode>,
 *       }
 *     }
 *   }
 *
 * Usage:
 *   node scripts/generate-fig-specs.mjs --source <path-to-withfig-autocomplete>
 *   node scripts/generate-fig-specs.mjs --fetch
 */
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { execFileSync } from 'node:child_process'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { tmpdir } from 'node:os'
import { gzipSync } from 'node:zlib'
import ts from 'typescript'

export const PINNED_COMMIT = 'aef52acff84c45edde61ae610cc2c964802b9a38'
export const UPSTREAM_REPO = 'withfig/autocomplete'
export const SCHEMA_VERSION = 1

const MAX_DESCRIPTION_LENGTH = 120
const MAX_SUBCOMMAND_DEPTH = 2
const MAX_OPTIONS_PER_NODE = 60
const MAX_SUBCOMMANDS_PER_NODE = 40
const MAX_NAME_LENGTH = 64

/** Curated starter list of up to 100 widely used CLI tools. */
export const STARTER_COMMANDS = [
  'git',
  'docker',
  'kubectl',
  'npm',
  'yarn',
  'pnpm',
  'node',
  'npx',
  'go',
  'cargo',
  'rustc',
  'python',
  'python3',
  'pip',
  'pip3',
  'uv',
  'pytest',
  'ruff',
  'curl',
  'wget',
  'ssh',
  'scp',
  'rsync',
  'tar',
  'zip',
  'unzip',
  'gzip',
  'ls',
  'cd',
  'cp',
  'mv',
  'rm',
  'mkdir',
  'rmdir',
  'touch',
  'ln',
  'chmod',
  'chown',
  'find',
  'grep',
  'rg',
  'sed',
  'awk',
  'cat',
  'head',
  'tail',
  'less',
  'wc',
  'sort',
  'uniq',
  'cut',
  'tr',
  'diff',
  'patch',
  'xargs',
  'tee',
  'jq',
  'yq',
  'make',
  'cmake',
  'systemctl',
  'journalctl',
  'ps',
  'kill',
  'df',
  'du',
  'mount',
  'umount',
  'ip',
  'ping',
  'dig',
  'nslookup',
  'ss',
  'gh',
  'aws',
  'gcloud',
  'az',
  'terraform',
  'helm',
  'ansible',
  'ansible-playbook',
  'nginx',
  'tmux',
  'crontab',
  'env',
  'date',
  'uname',
  'whoami',
  'brew',
  'apt',
  'apt-get',
  'dnf',
  'pacman',
  'bun',
  'deno',
  'sqlite3',
  'psql',
  'mysql',
  'redis-cli',
  'podman',
]

function sanitizeDescription(raw) {
  if (typeof raw !== 'string') return undefined
  const cleaned = raw
    .replace(/[\r\n\t]+/g, ' ')
    .replace(/\s+/g, ' ')
    .trim()
  if (!cleaned) return undefined
  if (cleaned.length <= MAX_DESCRIPTION_LENGTH) return cleaned
  return `${cleaned.slice(0, MAX_DESCRIPTION_LENGTH - 1).trimEnd()}…`
}

function getPropertyName(nameNode) {
  if (ts.isIdentifier(nameNode)) return nameNode.text
  if (ts.isStringLiteral(nameNode) || ts.isNoSubstitutionTemplateLiteral(nameNode)) {
    return nameNode.text
  }
  return undefined
}

function extractStringLiteral(node) {
  if (!node) return undefined
  if (
    ts.isAsExpression(node) ||
    ts.isTypeAssertionExpression(node) ||
    ts.isParenthesizedExpression(node)
  ) {
    return extractStringLiteral(node.expression)
  }
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
    return node.text
  }
  return undefined
}

function extractStringOrStringArray(node) {
  const single = extractStringLiteral(node)
  if (single !== undefined) return [single]
  if (
    ts.isAsExpression(node) ||
    ts.isTypeAssertionExpression(node) ||
    ts.isParenthesizedExpression(node)
  ) {
    return extractStringOrStringArray(node.expression)
  }
  if (ts.isArrayLiteralExpression(node)) {
    const out = []
    for (const el of node.elements) {
      const s = extractStringLiteral(el)
      if (s !== undefined) out.push(s)
    }
    return out
  }
  return []
}

function findObjectProperty(obj, key) {
  for (const prop of obj.properties) {
    if (!ts.isPropertyAssignment(prop)) continue
    if (getPropertyName(prop.name) === key) return prop.initializer
  }
  return undefined
}

function unwrapObjectLiteral(node) {
  if (!node) return undefined
  if (
    ts.isAsExpression(node) ||
    ts.isTypeAssertionExpression(node) ||
    ts.isParenthesizedExpression(node)
  ) {
    return unwrapObjectLiteral(node.expression)
  }
  if (ts.isObjectLiteralExpression(node)) return node
  return undefined
}

function unwrapArrayLiteral(node) {
  if (!node) return undefined
  if (
    ts.isAsExpression(node) ||
    ts.isTypeAssertionExpression(node) ||
    ts.isParenthesizedExpression(node)
  ) {
    return unwrapArrayLiteral(node.expression)
  }
  if (ts.isArrayLiteralExpression(node)) return node
  return undefined
}

function extractOption(node) {
  const obj = unwrapObjectLiteral(node)
  if (!obj) return undefined
  const nameNode = findObjectProperty(obj, 'name')
  if (!nameNode) return undefined
  const names = extractStringOrStringArray(nameNode)
    .map((n) => n.trim())
    .filter(
      (n) => n.startsWith('-') && n.length >= 2 && n.length <= MAX_NAME_LENGTH && !/\s/.test(n),
    )
  if (names.length === 0) return undefined
  const uniqueNames = [...new Set(names)]
  const desc = sanitizeDescription(extractStringLiteral(findObjectProperty(obj, 'description')))
  return desc ? { names: uniqueNames, description: desc } : { names: uniqueNames }
}

function extractSpecNode(obj, depth) {
  const out = {}
  const desc = sanitizeDescription(extractStringLiteral(findObjectProperty(obj, 'description')))
  if (desc) out.description = desc

  const optionsArr = unwrapArrayLiteral(findObjectProperty(obj, 'options'))
  if (optionsArr) {
    const options = []
    const seen = new Set()
    for (const el of optionsArr.elements) {
      if (options.length >= MAX_OPTIONS_PER_NODE) break
      const opt = extractOption(el)
      if (!opt) continue
      const filteredNames = opt.names.filter((n) => !seen.has(n))
      if (filteredNames.length === 0) continue
      for (const n of filteredNames) seen.add(n)
      options.push(
        opt.description
          ? { names: filteredNames, description: opt.description }
          : { names: filteredNames },
      )
    }
    if (options.length > 0) out.options = options
  }

  if (depth < MAX_SUBCOMMAND_DEPTH) {
    const subArr = unwrapArrayLiteral(findObjectProperty(obj, 'subcommands'))
    if (subArr) {
      const subcommands = {}
      let count = 0
      for (const el of subArr.elements) {
        if (count >= MAX_SUBCOMMANDS_PER_NODE) break
        const subObj = unwrapObjectLiteral(el)
        if (!subObj) continue
        const names = extractStringOrStringArray(findObjectProperty(subObj, 'name'))
          .map((n) => n.trim())
          .filter(
            (n) =>
              n.length > 0 && n.length <= MAX_NAME_LENGTH && !/\s/.test(n) && !n.startsWith('-'),
          )
        const primary = names[0]
        if (!primary || subcommands[primary]) continue
        const subNode = extractSpecNode(subObj, depth + 1)
        if (subNode.description || subNode.options || subNode.subcommands) {
          subcommands[primary] = subNode
          count++
        }
      }
      if (count > 0) out.subcommands = subcommands
    }
  }

  return out
}

function findCompletionSpecObject(sourceFile) {
  for (const stmt of sourceFile.statements) {
    if (!ts.isVariableStatement(stmt)) continue
    for (const decl of stmt.declarationList.declarations) {
      if (ts.isIdentifier(decl.name) && decl.name.text === 'completionSpec' && decl.initializer) {
        const obj = unwrapObjectLiteral(decl.initializer)
        if (obj) return obj
      }
    }
  }
  for (const stmt of sourceFile.statements) {
    if (ts.isExportAssignment(stmt) && stmt.expression) {
      const obj = unwrapObjectLiteral(stmt.expression)
      if (obj) return obj
    }
  }
  return undefined
}

export function extractSpecFromSource(filePath, content) {
  const sf = ts.createSourceFile(filePath, content, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS)
  const specObj = findCompletionSpecObject(sf)
  if (!specObj) return undefined
  return extractSpecNode(specObj, 0)
}

function resolveSourceDir(args) {
  const srcIdx = args.indexOf('--source')
  if (srcIdx >= 0 && args[srcIdx + 1]) {
    return { dir: resolve(args[srcIdx + 1]), cleanup: false }
  }
  if (args.includes('--fetch')) {
    const tmp = join(tmpdir(), `nocx-fig-${PINNED_COMMIT.slice(0, 12)}-${Date.now()}`)
    mkdirSync(tmp, { recursive: true })
    const url = `https://codeload.github.com/${UPSTREAM_REPO}/tar.gz/${PINNED_COMMIT}`
    const tarball = join(tmp, 'autocomplete.tar.gz')
    execFileSync('curl', ['-fsSL', '-o', tarball, url], { stdio: 'inherit' })
    execFileSync('tar', ['-xzf', tarball, '-C', tmp, '--strip-components=1'], { stdio: 'inherit' })
    return { dir: tmp, cleanup: true }
  }
  throw new Error('Pass --source <path-to-withfig-autocomplete> or --fetch')
}

function main() {
  const args = process.argv.slice(2)
  const scriptDir = dirname(fileURLToPath(import.meta.url))
  const outJsonPath = resolve(scriptDir, '../src/suggest/fig-specs.json')
  const outLicensePath = resolve(scriptDir, '../src/suggest/fig-specs.LICENSE.txt')

  const { dir, cleanup } = resolveSourceDir(args)
  try {
    const srcRoot = join(dir, 'src')
    if (!existsSync(srcRoot)) {
      throw new Error(`Expected src/ directory inside ${dir}`)
    }

    const commands = {}
    const missing = []
    for (const name of STARTER_COMMANDS) {
      if (Object.keys(commands).length >= 100) break
      const candidatePath = join(srcRoot, `${name}.ts`)
      const indexPath = join(srcRoot, name, 'index.ts')
      const filePath = existsSync(candidatePath)
        ? candidatePath
        : existsSync(indexPath)
          ? indexPath
          : null
      if (!filePath) {
        missing.push(name)
        continue
      }
      const content = readFileSync(filePath, 'utf8')
      const extracted = extractSpecFromSource(filePath, content)
      if (!extracted || (!extracted.description && !extracted.options && !extracted.subcommands)) {
        missing.push(name)
        continue
      }
      commands[name] = extracted
    }

    const payload = {
      schemaVersion: SCHEMA_VERSION,
      source: UPSTREAM_REPO,
      commit: PINNED_COMMIT,
      license: 'MIT',
      commands,
    }
    const json = `${JSON.stringify(payload)}\n`
    writeFileSync(outJsonPath, json, 'utf8')

    const licenseSrc = join(dir, 'LICENSE')
    const upstreamLicense = existsSync(licenseSrc) ? readFileSync(licenseSrc, 'utf8').trim() : ''
    if (!upstreamLicense.includes('MIT License')) {
      throw new Error(`Upstream MIT LICENSE not found at ${licenseSrc}`)
    }
    const notice = [
      `Generated static CLI completion subset from ${UPSTREAM_REPO}`,
      `Pinned commit: ${PINNED_COMMIT}`,
      'Only static command/subcommand names, flags, aliases, and short descriptions are extracted.',
      'No upstream TypeScript specs or generators are executed at runtime.',
      '',
      upstreamLicense,
      '',
    ].join('\n')
    writeFileSync(outLicensePath, notice, 'utf8')

    const rawBytes = Buffer.byteLength(json, 'utf8')
    const gzBytes = gzipSync(Buffer.from(json, 'utf8'), { level: 9 }).length
    console.log(
      `Generated ${Object.keys(commands).length} commands -> ${outJsonPath}\n` +
        `Raw: ${(rawBytes / 1024).toFixed(2)} KiB | Gzip(9): ${(gzBytes / 1024).toFixed(2)} KiB` +
        (missing.length > 0 ? `\nSkipped (${missing.length}): ${missing.join(', ')}` : ''),
    )
  } finally {
    if (cleanup) rmSync(dir, { recursive: true, force: true })
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main()
}
