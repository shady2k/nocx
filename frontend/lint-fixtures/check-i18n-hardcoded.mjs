#!/usr/bin/env node
/**
 * Hardcoded-UI-literal checker — every user-facing string goes through the
 * catalogue (nocx-dej6 stage 3; the ratchet for "no user-facing English
 * literal remains at its point of use", the stage's DONE WHEN).
 *
 * A string literal rendered as element text or handed to a text-bearing prop
 * is UI copy. Copy that bypasses t() cannot switch language: it renders
 * English under every locale. This checker enumerates them as a ratchet:
 * violations are baselined; one the baseline does not list is new and fails
 * lint. The baseline may only shrink — regenerate with
 * `npm run baseline:i18n-hardcoded-update`, which refuses to grow. Stage
 * leaves 3c–3g each empty their files' entries; empty is the stage's close
 * gate.
 *
 * What counts, deliberately:
 *   - JSX text with a non-whitespace string (a letter of any script, or any
 *     non-whitespace symbol run that is not pure punctuation);
 *   - a string literal / template's static part in a JSX attribute or object
 *     property named for user-facing text, such as title, label or message;
 *   - the question and button labels in showConfirm(message, labels);
 *   - record details, notification metadata and names rendered by known
 *     components. A name used as a data identifier is outside that rule.
 *
 * THREE SHAPES THE FIRST VERSION COULD NOT SEE, closed at nocx-dej6.3.8's
 * review because each one is the same defect one expression away from the
 * literal it caught:
 *
 *   - a CONDITIONAL in a text position. `title={ok ? 'Saved' : 'Not saved'}`
 *     is two literals; reading only the expression's own type saw neither.
 *     Each literal branch is reported on its own line.
 *   - a VARIABLE or a FUNCTION RETURN that ends up in a text position.
 *     `const label = 'Retry'` beside `title={label}`, and a local helper whose
 *     `return 'Downloading…'` feeds a message. Both are resolved within the
 *     file — a binding this file declares, read by a text position in this
 *     file — and reported at the literal, which is where the fix goes.
 *   - IMPERATIVE DOM TEXT: `el.textContent = 'Queued'`,
 *     `document.title = …`, `el.setAttribute('title', 'Close')`. The surfaces
 *     that build their own elements never pass through JSX, and their copy
 *     was invisible to a JSX-only walk.
 *
 * What does not count: strings already inside t()/tPlural() (their fallback
 * is the sanctioned English), dynamic expressions, CSS/data-* values,
 * developer-log strings. A permanently-English residue — example values
 * ("gpt-4o"), single technical terms ("tls") — lives in
 * i18n-hardcoded-allowed.json with a reason; it is a register, every entry
 * reviewable, never grown silently.
 *
 * Invocation (from frontend/):
 *   node lint-fixtures/check-i18n-hardcoded.mjs              # scan src/, baseline applied
 *   node lint-fixtures/check-i18n-hardcoded.mjs <file...>    # exactly these files, NO baseline
 */
import { readFileSync, readdirSync, existsSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { parse } from '@typescript-eslint/parser'

const __dirname = dirname(fileURLToPath(import.meta.url))
const FRONTEND_DIR = resolve(__dirname, '..')
const BASELINE_PATH = resolve(__dirname, 'i18n-hardcoded-baseline.json')
const ALLOWED_PATH = resolve(__dirname, 'i18n-hardcoded-allowed.json')

const EXCLUDED_DIRS = new Set(['node_modules', 'dist', 'generated', 'i18n'])
// This API workbench fixture is imported only by Vitest modules.
const API_TEST_FIXTURE = resolve(FRONTEND_DIR, 'src/api/api-test-fixtures.ts')

/** Text-bearing prop/property names. `label` also carries option lists
 * ({ value, label }), which is intended: an option label is UI copy. */
const TEXT_PROPS = new Set([
  'title',
  'aria-label',
  'ariaLabel',
  'label',
  'placeholder',
  'description',
  'hint',
  'message',
  'submitLabel',
  'addLabel',
  'emptyLabel',
  'summary',
  'pickLabel',
  'accessibleName',
  'searchPlaceholder',
  'searchLabel',
  'fieldLabel',
  'fieldDescription',
  'meta',
  'buttonLabel',
  'pathPlaceholder',
  'pollingLabel',
  'copyText',
  'actionsLabel',
  'closeAria',
  'closeTitle',
  'removeTitle',
])

const CONFIRM_FIELDS = new Set(['ok', 'cancel'])

// These surfaces display name. A form control's name and a state or glyph's
// name identify it, even when the value happens to look like a sentence.
const DISPLAY_NAME_COMPONENTS = new Set(['SubagentRow', 'WorkspaceChip', 'TreeRow'])
const FACT_COMPONENTS = new Set(['FactList', 'FileReadout'])

/** The left side of an assignment that puts TEXT on an element. `dataset.*`
 *  is data, never copy — `hint.dataset.hint = 'switch'` names a CSS hook, and
 *  a checker that reads it as a sentence insists on translating a class. */
function isDomTextTarget(left) {
  if (left.type !== 'MemberExpression' || left.computed) return false
  if (left.object.type === 'MemberExpression' && !left.object.computed) {
    if (left.object.property.type === 'Identifier' && left.object.property.name === 'dataset')
      return false
    if (left.object.object.type === 'Identifier' && left.object.object.name === 'dataset')
      return false
  }
  return left.property.type === 'Identifier' && DOM_TEXT_MEMBERS.has(left.property.name)
}

/** DOM members that carry copy when assigned a string. `innerHTML` is here
 *  for the same reason as `textContent`: an element written by hand is still
 *  a surface, and its words are still copy. */
const DOM_TEXT_MEMBERS = new Set(['textContent', 'innerText', 'innerHTML', ...TEXT_PROPS])

// `tokens` and `comments` are parser metadata arrays, not tree structure —
// walking them visits JSXText twice (see check-glyph-icons.mjs's note).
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

/** True when the node is the first argument of a t()/tPlural() call, or any
 * argument of one (a fallback may be passed by reference). */
function insideTranslateCall(node, parent) {
  let n = node
  let p = parent
  while (p) {
    if (
      p.type === 'CallExpression' &&
      p.arguments.includes(n) &&
      (() => {
        const c = p.callee
        const name = c?.type === 'Identifier' ? c.name : c?.property?.name
        return name === 't' || name === 'tPlural'
      })()
    ) {
      return true
    }
    n = p
    p = p.parent
  }
  return false
}

/** The static text of a string literal or a template's static parts, or
 * null. A template with substitutions yields its cooked static text — the
 * copy around the interpolation is still copy. */
function literalText(node) {
  if (!node) return null
  if (node.type === 'Literal' && typeof node.value === 'string') return node.value
  if (node.type === 'TemplateLiteral') return node.quasis.map((q) => q.value.cooked ?? '').join('')
  return null
}

/** JSX text worth reporting: something beyond whitespace. Pure punctuation
 * runs (—, …, ·) and JSX entities are layout, not copy. */
function reportableJsxText(value) {
  const text = value.replace(/&[a-z]+;|&#\d+;/g, '')
  return /\S/.test(text) && /[0-9A-Za-zА-Яа-яЁё]/u.test(text)
}

/** The literal text of a template's static parts when they are worth looking
 * at, or null. */
function templateText(node) {
  if (node?.type !== 'TemplateLiteral') return null
  const text = node.quasis.map((q) => q.value.cooked ?? '').join('')
  return text.trim() === '' ? null : text
}

/** A binding name for a declaration this file makes, or null. */
function declaredName(decl) {
  return decl.type === 'VariableDeclarator' && decl.id.type === 'Identifier' ? decl.id.name : null
}

/**
 * What one file says in its own words, so a text POSITION can be followed to
 * the literal behind it: `const label = 'Retry'` and `function f() { return
 * 'Retry' }` both answer a `title={label}` / `title={f()}`.
 *
 * Deliberately local and shallow. A cross-module resolver would be a compiler,
 * and the failure this guards is a literal somebody typed in the same file;
 * the checker's contract is what it can prove cheaply and unfalsifiably, not
 * completeness. A name it cannot resolve stays silent, exactly as a dynamic
 * expression always did.
 */
function localLiterals(ast) {
  const vars = new Map()
  const returns = new Map()
  walk(ast, (node) => {
    if (node.type === 'VariableDeclarator') {
      const name = declaredName(node)
      if (
        name === null ||
        (node.init?.type !== 'ArrowFunctionExpression' && node.init?.type !== 'FunctionExpression')
      )
        return
      const collected = []
      collectReturns(node.init, collected)
      if (collected.length > 0) returns.set(name, collected)
      return
    }
    if (node.type === 'FunctionDeclaration' && node.id?.type === 'Identifier') {
      const collected = []
      collectReturns(node, collected)
      if (collected.length > 0) returns.set(node.id.name, collected)
    }
  })
  // Second pass for plain value bindings: `const label = 'Retry'`. A
  // destructuring pattern or a computed initializer is not one.
  walk(ast, (node) => {
    if (node.type !== 'VariableDeclarator') return
    const name = declaredName(node)
    if (name === null) return
    const init = node.init
    if (init?.type === 'Literal' && typeof init.value === 'string') vars.set(name, init)
    else if (
      init?.type === 'TemplateLiteral' ||
      init?.type === 'ObjectExpression' ||
      init?.type === 'ArrayExpression'
    )
      vars.set(name, init)
  })
  return { vars, returns }
}

/** The literal nodes a function's body answers with: every `return` with a
 *  string, and a concise arrow body. */
function collectReturns(fn, out) {
  if (fn.body?.type !== 'BlockStatement') {
    const init = fn.body
    if (init?.type === 'Literal' && typeof init.value === 'string') out.push(init)
    else if (init?.type === 'TemplateLiteral') out.push(init)
    return
  }
  walk(fn.body, (node) => {
    if (node.type !== 'ReturnStatement') return
    const arg = node.argument
    if (arg?.type === 'Literal' && typeof arg.value === 'string') out.push(arg)
    else if (arg?.type === 'TemplateLiteral') out.push(arg)
  })
}

/** The literal nodes a text POSITION resolves to, through conditionals and
 *  local bindings. Empty when the expression is dynamic. */
function resolvedLiterals(expr, locals, seen = new Set()) {
  if (!expr) return []
  if (expr.type === 'Literal' && typeof expr.value === 'string') return [expr]
  if (expr.type === 'TemplateLiteral') return [expr]
  if (expr.type === 'ConditionalExpression') {
    return [
      ...resolvedLiterals(expr.consequent, locals, seen),
      ...resolvedLiterals(expr.alternate, locals, seen),
    ]
  }
  if (expr.type === 'Identifier') {
    if (seen.has(expr.name)) return []
    const bound = locals.vars.get(expr.name)
    return bound === undefined ? [] : resolvedLiterals(bound, locals, new Set([...seen, expr.name]))
  }
  if (expr.type === 'CallExpression' && expr.callee.type === 'Identifier') {
    const name = expr.callee.name
    if (seen.has(name)) return []
    return locals.returns.get(name) ?? []
  }
  return []
}

/** The supported structured text positions can use an inline value or a
 * same-file binding, just like the scalar positions. */
function boundExpression(expr, locals) {
  return expr?.type === 'Identifier' ? (locals.vars.get(expr.name) ?? expr) : expr
}

function propertyName(property) {
  if (property.type !== 'Property' || property.computed) return undefined
  if (property.key.type === 'Identifier') return property.key.name
  if (property.key.type === 'Literal' && typeof property.key.value === 'string') {
    return property.key.value
  }
}

function isCallNamed(expr, name) {
  return (
    expr?.type === 'CallExpression' &&
    expr.callee.type === 'Identifier' &&
    expr.callee.name === name
  )
}

/**
 * @returns {Array<{file:string,line:number,context:string,snippet:string}>}
 *   A file that fails to parse yields one `context: 'PARSE'` entry — fail closed.
 */
export function scanSource(file, source) {
  let ast
  try {
    ast = parse(source, {
      ecmaVersion: 'latest',
      sourceType: 'module',
      ecmaFeatures: { jsx: file.endsWith('.tsx') },
      loc: true,
      range: true,
    })
  } catch (err) {
    return [{ file, line: 0, context: 'PARSE', snippet: String(err.message).split('\n')[0] }]
  }
  const hits = []
  const report = (node, context, snippet) => {
    // Collapse whitespace at the source: a multi-line JSX text must not
    // carry a newline into its key — the violation key is the collapsed
    // form, stable across prettier re-wraps. The FULL text is kept: the
    // baseline updater imports these objects, and a key cut at 60 chars
    // would collide two long strings that share their head.
    hits.push({
      file,
      line: node.loc.start.line,
      context,
      snippet: snippet.replace(/\s+/g, ' ').trim(),
    })
  }
  // Parent links: insideTranslateCall walks upward, the generic walk skips
  // the parent key, so hang them ourselves.
  walk(ast, (node, parent) => {
    if (parent) node.parent = parent
  })
  const locals = localLiterals(ast)

  /** Report every literal a text POSITION resolves to, at that literal — the
   *  variable, the returned string, the branch of a conditional, or the
   *  expression itself. */
  const reportPosition = (expr, context) => {
    for (const literal of resolvedLiterals(expr, locals)) {
      const text = literalText(literal)
      // The same bar as a JSX text node: something with a letter in it. A
      // separator, a bullet or a glyph is layout, and a value that is one
      // (`'×'`, `'…'`, `':'`) is not a sentence anybody translates.
      if (text === null || !reportableJsxText(text)) continue
      if (insideTranslateCall(literal, literal.parent ?? null)) continue
      report(literal, context, text.trim().slice(0, 60))
    }
  }

  walk(ast, (node, parent) => {
    if (node.type === 'JSXText' && reportableJsxText(node.value)) {
      report(node, 'jsx-text', node.value.trim().slice(0, 60))
      return
    }
    if (node.type === 'JSXAttribute' && node.name.type === 'JSXIdentifier') {
      const name = node.name.name
      const component = parent.name?.type === 'JSXIdentifier' ? parent.name.name : undefined
      const value = node.value
      const inner = value?.type === 'JSXExpressionContainer' ? value.expression : value
      const expr = boundExpression(inner, locals)
      if (component === 'RecordRow' && name === 'detail') {
        for (const part of expr?.type === 'ArrayExpression' ? expr.elements : [expr]) {
          reportPosition(part, 'attr:detail')
        }
      } else if (component === 'RecordRow' && name === 'meta' && isCallNamed(expr, 'metaLine')) {
        // The notification surface composes its host and time into one line.
        // Only in this text position are those arguments known to be copy.
        for (const part of expr.arguments) reportPosition(part, 'attr:meta')
      } else if (name === 'facts' && FACT_COMPONENTS.has(component)) {
        if (expr?.type === 'ArrayExpression') {
          for (const element of expr.elements) {
            const fact = boundExpression(element, locals)
            if (fact?.type !== 'ObjectExpression') continue
            for (const field of fact.properties) {
              if (propertyName(field) === 'name') reportPosition(field.value, 'prop:name')
            }
          }
        }
      } else if (
        TEXT_PROPS.has(name) ||
        (name === 'name' && DISPLAY_NAME_COMPONENTS.has(component))
      ) {
        reportPosition(expr, `attr:${name}`)
      }
      return
    }
    if (isCallNamed(node, 'showConfirm')) {
      const [message, labels] = node.arguments
      reportPosition(message, 'call:showConfirm:message')
      const options = boundExpression(labels, locals)
      if (options?.type === 'ObjectExpression') {
        for (const field of options.properties) {
          const name = propertyName(field)
          if (CONFIRM_FIELDS.has(name)) reportPosition(field.value, `call:showConfirm:${name}`)
        }
      }
      return
    }
    if (isCallNamed(node, 'confirmLabels')) {
      reportPosition(node.arguments[0], 'call:confirmLabels:ok')
      reportPosition(node.arguments[1], 'call:confirmLabels:cancel')
      return
    }
    if (
      node.type === 'Property' &&
      !node.computed &&
      ((node.key.type === 'Identifier' && TEXT_PROPS.has(node.key.name)) ||
        (node.key.type === 'Literal' &&
          typeof node.key.value === 'string' &&
          TEXT_PROPS.has(node.key.value)))
    ) {
      const name = propertyName(node)
      reportPosition(node.value, `prop:${name}`)
      return
    }
    // Imperative DOM text: the surfaces that build elements by hand.
    if (node.type === 'AssignmentExpression' && isDomTextTarget(node.left)) {
      reportPosition(node.right, `dom:${node.left.property.name}`)
      return
    }
    if (
      node.type === 'CallExpression' &&
      node.callee.type === 'MemberExpression' &&
      !node.callee.computed &&
      node.callee.property.type === 'Identifier' &&
      node.callee.property.name === 'setAttribute' &&
      node.arguments.length === 2
    ) {
      const attr = node.arguments[0]
      if (attr.type === 'Literal' && typeof attr.value === 'string' && TEXT_PROPS.has(attr.value)) {
        reportPosition(node.arguments[1], `dom:setAttribute:${attr.value}`)
      }
    }
  })

  // One position may be reported twice (a variable read by two props), and a
  // baseline is a set of keys: hand back one entry per key.
  const seen = new Set()
  return hits.filter((h) => {
    const key = `${h.file}:${h.context}:${h.snippet}`
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
}

export function scanTree(dir, base) {
  const hits = []
  const walkDir = (d) => {
    for (const entry of readdirSync(d, { withFileTypes: true })) {
      const full = join(d, entry.name)
      if (entry.isDirectory()) {
        if (EXCLUDED_DIRS.has(entry.name)) continue
        walkDir(full)
      } else if (
        (entry.name.endsWith('.ts') || entry.name.endsWith('.tsx')) &&
        resolve(full) !== API_TEST_FIXTURE &&
        !entry.name.endsWith('.test.ts') &&
        !entry.name.endsWith('.test.tsx') &&
        !entry.name.endsWith('.stories.ts') &&
        !entry.name.endsWith('.stories.tsx') &&
        !entry.name.endsWith('.d.ts')
      ) {
        hits.push(...scanSource(relative(base, full), readFileSync(full, 'utf8')))
      }
    }
  }
  walkDir(dir)
  return hits
}

/** Stable across line moves AND prettier re-wraps: file, where the copy
 * sits, and its first words with all whitespace runs collapsed. A
 * multi-line JSX text re-indented by the formatter must not read as a new
 * violation — collapse before the key, and store the collapsed form. */
export function violationKey(v) {
  const snippet = v.snippet.replace(/\s+/g, ' ').trim()
  return `${v.file}:${v.context}:${snippet}`
}

function loadJson(path) {
  if (!existsSync(path)) return []
  const data = JSON.parse(readFileSync(path, 'utf8'))
  return data.violations ?? []
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const updateMode = process.env.NOCX_BASELINE_UPDATE === '1'
  const fileArgs = process.argv.slice(2).filter((a) => a.endsWith('.ts') || a.endsWith('.tsx'))
  const hits =
    fileArgs.length > 0
      ? fileArgs.flatMap((f) => scanSource(f, readFileSync(f, 'utf8')))
      : scanTree(resolve(FRONTEND_DIR, 'src'), FRONTEND_DIR)

  const allowed = new Set(loadJson(ALLOWED_PATH).map(violationKey))
  const baseline =
    fileArgs.length > 0 || updateMode
      ? new Map()
      : new Map(loadJson(BASELINE_PATH).map((v) => [violationKey(v), v]))

  const unhandled = []
  for (const h of hits) {
    if (h.context === 'PARSE') {
      unhandled.push(h)
      continue
    }
    const key = violationKey(h)
    if (allowed.has(key) || baseline.has(key)) continue
    unhandled.push(h)
  }

  for (const h of hits) {
    if (h.context === 'PARSE') console.error(`  PARSE ERROR: ${h.file}: ${h.snippet}`)
    else console.log(`${h.file}:${h.line}: [${h.context}] "${h.snippet.slice(0, 60)}"`)
  }
  if (unhandled.length > 0) {
    console.error(
      `Hardcoded-UI-literal violations: ${hits.length} total, ${unhandled.length} unhandled.`,
    )
    for (const h of unhandled)
      console.error(`  NEW: ${h.file}:${h.line} [${h.context}] "${h.snippet}"`)
    console.error(
      'User-facing copy must go through t(key, englishLiteral) so it can switch',
      'language. Wrap the literal, mint the key in catalogues/en.ts and ru.ts.',
      'A permanently-English string (an example value, a technical term) belongs',
      'in lint-fixtures/i18n-hardcoded-allowed.json with a reason.',
    )
    process.exitCode = 1
  } else if (hits.length > 0) {
    console.error(`Hardcoded-UI-literal violations: ${hits.length} (all baselined/allowed).`)
  }
}
