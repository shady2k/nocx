#!/usr/bin/env node
/**
 * Stop-outcome owner checker — the frontend must never derive a block's
 * completion outcome locally from a Stop click (nocx-6vgu1).
 *
 * Owner decision (2026-12-20, ALX-4835): every signal, delivery verdict and
 * command completion outcome comes solely from the backend (`signalDelivery`
 * on `lifecycle.changed`, `terminationReason` on `ledger.query`). A local flag
 * like `BlockRecord.stopRequested` drifts between the tab that clicked Stop, a
 * second tab that did not, and reconnect/replay.
 *
 * What is refused (zero baseline — no exemptions):
 *
 *   stop-requested-flag
 *       Any declaration, destructuring, read, or write of `stopRequested`.
 *   local-stop-block-outcome
 *       Assigning a block's `status` property or calling `freezeFromAttempt`
 *       inside `signalActiveCommand` or a `.then`/`.catch`/`.finally` callback
 *       attached to `sendSessionSignal(...)` or `*.signal(...)`.
 *   completed-status-local-arg
 *       `_completedStatus` declaring more than one parameter (it must derive
 *       the completed status solely from the backend `ExecutionAttempt`).
 *
 * Scope: every .ts and .tsx under frontend/src, excluding generated output,
 * test-support, fixtures and test files.
 *
 * Invocation (from frontend/):
 *   node lint-fixtures/check-stop-outcome-owner.mjs            # scan src/
 *   node lint-fixtures/check-stop-outcome-owner.mjs <file...>  # scan named files
 */
import { readFileSync, readdirSync } from 'node:fs'
import { dirname, extname, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { parse } from '@typescript-eslint/parser'

const __dirname = dirname(fileURLToPath(import.meta.url))
const FRONTEND_DIR = resolve(__dirname, '..')

const EXCLUDED_DIRS = new Set(['node_modules', 'dist', 'generated', 'test-support'])

function walk(node, visit, parent = null) {
  if (!node || typeof node !== 'object') return
  visit(node, parent)
  for (const key of Object.keys(node)) {
    if (key === 'parent' || key === 'tokens' || key === 'comments') continue
    const child = node[key]
    if (Array.isArray(child)) {
      for (const c of child) if (c && typeof c.type === 'string') walk(c, visit, node)
    } else if (child && typeof child.type === 'string') {
      walk(child, visit, node)
    }
  }
}

function staticKeyName(node, computed) {
  if (!node) return null
  if (!computed && node.type === 'Identifier') return node.name
  if (computed && node.type === 'Literal' && typeof node.value === 'string') return node.value
  if (
    computed &&
    node.type === 'TemplateLiteral' &&
    node.expressions.length === 0 &&
    node.quasis.length === 1
  ) {
    return node.quasis[0].value.cooked ?? null
  }
  return null
}

function isStopSignalCall(node) {
  if (!node || node.type !== 'CallExpression') return false
  const callee = node.callee
  if (callee.type === 'Identifier') return callee.name === 'sendSessionSignal'
  if (callee.type === 'MemberExpression') {
    const name = staticKeyName(callee.property, callee.computed)
    return name === 'sendSessionSignal' || name === 'signal'
  }
  return false
}

function isSignalCallbackScope(node, parent) {
  if (!parent || parent.type !== 'CallExpression') return false
  if (node.type !== 'ArrowFunctionExpression' && node.type !== 'FunctionExpression') {
    return false
  }
  const callee = parent.callee
  if (callee.type !== 'MemberExpression') return false
  const method = staticKeyName(callee.property, callee.computed)
  if (method !== 'then' && method !== 'catch' && method !== 'finally') return false
  let cur = callee.object
  while (cur && cur.type === 'CallExpression') {
    if (isStopSignalCall(cur)) return true
    if (cur.callee.type !== 'MemberExpression') break
    const chained = staticKeyName(cur.callee.property, cur.callee.computed)
    if (chained !== 'then' && chained !== 'catch' && chained !== 'finally') break
    cur = cur.callee.object
  }
  return false
}

function isBlockStatusMember(node) {
  if (!node || node.type !== 'MemberExpression') return false
  return staticKeyName(node.property, node.computed) === 'status'
}

function isFreezeFromAttemptCall(node) {
  if (!node || node.type !== 'CallExpression') return false
  const callee = node.callee
  if (callee.type === 'Identifier') return callee.name === 'freezeFromAttempt'
  if (callee.type === 'MemberExpression') {
    return staticKeyName(callee.property, callee.computed) === 'freezeFromAttempt'
  }
  return false
}

function inObjectPattern(node, parent) {
  if (!parent) return false
  if (parent.type === 'Property' && parent.key === node) {
    return staticKeyName(node, parent.computed) === 'stopRequested'
  }
  return false
}

/**
 * Scan one TypeScript/TSX source string and return all violations.
 */
export function scanSource(file, source) {
  const violations = []
  let ast
  try {
    ast = parse(source, {
      ecmaVersion: 'latest',
      sourceType: 'module',
      ecmaFeatures: { jsx: file.endsWith('.tsx') },
      loc: true,
    })
  } catch (err) {
    return [
      {
        file,
        line: 1,
        rule: 'PARSE',
        detail: err instanceof Error ? err.message : String(err),
      },
    ]
  }

  const report = (node, rule, detail) => {
    violations.push({
      file,
      line: node?.loc?.start?.line ?? 1,
      rule,
      detail,
    })
  }

  const checkStopHandlerBody = (bodyNode) => {
    walk(bodyNode, (n) => {
      if (n.type === 'AssignmentExpression' && isBlockStatusMember(n.left)) {
        report(
          n,
          'local-stop-block-outcome',
          'Stop handler assigns .status directly instead of rendering backend lifecycle facts',
        )
      }
      if (isFreezeFromAttemptCall(n)) {
        report(
          n,
          'local-stop-block-outcome',
          'Stop handler calls freezeFromAttempt locally instead of waiting for backend completion',
        )
      }
    })
  }

  walk(ast, (node, parent) => {
    // 1. Any use, declaration, read, write, or destructuring of `stopRequested`.
    if (
      node.type === 'MemberExpression' &&
      staticKeyName(node.property, node.computed) === 'stopRequested'
    ) {
      report(node, 'stop-requested-flag', 'stopRequested must not exist on the frontend')
    } else if (
      (node.type === 'PropertyDefinition' ||
        node.type === 'TSPropertySignature' ||
        node.type === 'Property') &&
      staticKeyName(node.key, node.computed) === 'stopRequested'
    ) {
      report(node, 'stop-requested-flag', 'stopRequested must not be declared or copied')
    } else if (
      node.type === 'Identifier' &&
      node.name === 'stopRequested' &&
      parent?.type !== 'MemberExpression' &&
      !inObjectPattern(node, parent)
    ) {
      const isParamOrBinding =
        (parent?.type === 'VariableDeclarator' && parent.id === node) ||
        (parent?.type === 'AssignmentPattern' && parent.left === node) ||
        parent?.type === 'FunctionDeclaration' ||
        parent?.type === 'FunctionExpression' ||
        parent?.type === 'ArrowFunctionExpression'
      if (isParamOrBinding) {
        report(node, 'stop-requested-flag', 'stopRequested must not be bound as a local flag')
      }
    }

    // 2. `_completedStatus` must derive solely from the backend `attempt`.
    if (
      node.type === 'MethodDefinition' &&
      staticKeyName(node.key, node.computed) === '_completedStatus' &&
      node.value?.params?.length > 1
    ) {
      report(
        node,
        'completed-status-local-arg',
        '_completedStatus must accept only the backend attempt, never a local stop flag',
      )
    } else if (
      node.type === 'FunctionDeclaration' &&
      node.id?.name === '_completedStatus' &&
      node.params.length > 1
    ) {
      report(
        node,
        'completed-status-local-arg',
        '_completedStatus must accept only the backend attempt, never a local stop flag',
      )
    }

    // 3. Local block outcome mutation inside Stop handler or signal callback.
    if (
      node.type === 'MethodDefinition' &&
      staticKeyName(node.key, node.computed) === 'signalActiveCommand' &&
      node.value?.body
    ) {
      checkStopHandlerBody(node.value.body)
    } else if (
      node.type === 'FunctionDeclaration' &&
      node.id?.name === 'signalActiveCommand' &&
      node.body
    ) {
      checkStopHandlerBody(node.body)
    } else if (isSignalCallbackScope(node, parent)) {
      checkStopHandlerBody(node.body)
    }
  })

  return violations
}

function isProductionSource(relPath) {
  if (relPath.endsWith('.test.ts') || relPath.endsWith('.test.tsx')) return false
  if (relPath.endsWith('.spec.ts') || relPath.endsWith('.spec.tsx')) return false
  if (relPath.endsWith('-fixtures.ts')) return false
  const ext = extname(relPath)
  return ext === '.ts' || ext === '.tsx'
}

export function scanTree(dir, root = dir) {
  const violations = []
  function walkDir(current) {
    for (const entry of readdirSync(current, { withFileTypes: true })) {
      const full = join(current, entry.name)
      if (entry.isDirectory()) {
        if (EXCLUDED_DIRS.has(entry.name)) continue
        walkDir(full)
        continue
      }
      const rel = relative(root, full).replaceAll('\\', '/')
      if (!isProductionSource(rel)) continue
      violations.push(...scanSource(rel, readFileSync(full, 'utf8')))
    }
  }
  walkDir(dir)
  return violations
}

// ─── CLI entry point ──────────────────────────────────────────────────────
if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const fileArgs = process.argv.slice(2).filter((a) => a.endsWith('.ts') || a.endsWith('.tsx'))
  const violations =
    fileArgs.length > 0
      ? fileArgs.flatMap((file) => scanSource(file, readFileSync(file, 'utf8')))
      : scanTree(resolve(FRONTEND_DIR, 'src'), FRONTEND_DIR)

  for (const v of violations) {
    console.log(JSON.stringify(v))
  }

  if (violations.length > 0) {
    console.error(
      `Stop-outcome owner violations: ${violations.length}. ` +
        'Derive completed block status solely from backend facts (attempt.signalDelivery / terminationReason), never from a local Stop click flag.',
    )
    process.exitCode = 1
  }
}
