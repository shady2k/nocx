#!/usr/bin/env node
/**
 * Page-root checker — an application surface renders the kit's Page, or a
 * documented derivative of it, from the point it is MOUNTED at.
 *
 * The rule it exists for (ALX-3231, Alexander's requirement): every
 * application tab is built on the base `Page` (`src/ui/page.tsx`) — "the base
 * layout that every application surface is built on" — and never on a
 * surface-owned `section`/`header` beside it. A surface that draws its own
 * chrome is not a style slip: it is a second vocabulary for the one concept
 * the kit owns, and it was exactly how the Services tab shipped with a bare
 * `<header>` while every kit component beside it was green.
 *
 * The check is REAL COMPOSITION from the mount point, not an import: it
 * follows the render seam (`renderContent` → `render(() => …)`) and any
 * `createComponent` hop it names, and asks what the mounted tree actually
 * renders. An unused `Page` import passes nothing; a branch that renders
 * around the Page fails the whole surface.
 *
 * What passes:
 *   - the mounted root IS `Page`;
 *   - the mounted root is a component imported from `src/ui/` — the kit's
 *     own, which the README documents;
 *   - the mounted root is a surface component whose every own return renders
 *     `Page` somewhere inside it — ONE wrapper of the surface's own (the
 *     settings rail's `<div class="ui-settings">` around its Page), so the
 *     surface can compose the kit without forking it.
 *
 * What fails:
 *   - a raw root with no Page in it (the custom header);
 *   - `Page` imported but not rendered (import without render);
 *   - a root that branches around the Page — a conditional or logical root,
 *     or one branch of the followed component returning chrome;
 *   - a class with a `renderContent` that does not extend `SolidPaneContent`
 *     — a new application tab escaping the checked seam.
 *
 * Scope, deliberately: `src/ui/` (the kit itself), `*.test.*`, `generated/`
 * and `*.d.ts` are not scanned — the kit defines the skeleton, it does not
 * consume it. A file that fails to parse is a PARSE violation: fail closed,
 * never silently skip.
 *
 * Existing surfaces are baselined, and the baseline may only shrink
 * (`NOCX_BASELINE_UPDATE=1` prints every violation without failing; update
 * via `node lint-fixtures/update-page-root-baseline.mjs` — it refuses to
 * write a baseline that grows and copies each reason forward). After the
 * Services card the baseline is expected to be EMPTY.
 *
 * Invocation (from frontend/):
 *
 *   node lint-fixtures/check-page-root.mjs                # scan src/, baseline applied
 *   node lint-fixtures/check-page-root.mjs <file...>      # scan exactly these files, NO baseline
 *
 * The single-file form is the fixture / evidence mode: run it against
 * lint-fixtures/page-root-fixture/*.tsx to prove the rule fires — and does
 * not fire — on real code.
 */
import { existsSync, readFileSync, readdirSync, statSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { parse } from '@typescript-eslint/parser'

const __dirname = dirname(fileURLToPath(import.meta.url))
const FRONTEND_DIR = resolve(__dirname, '..')
export const SRC_DIR = resolve(FRONTEND_DIR, 'src')
const BASELINE_PATH = resolve(__dirname, 'page-root-baseline.json')

/** Depth-first walk of an ESTree/TS-ESTree node, visiting every node. */
function walk(node, visit) {
  if (!node || typeof node !== 'object') return
  visit(node)
  for (const key of Object.keys(node)) {
    if (key === 'parent') continue
    const child = node[key]
    if (Array.isArray(child)) {
      for (const c of child) {
        if (c && typeof c === 'object' && typeof c.type === 'string') walk(c, visit)
      }
    } else if (child && typeof child === 'object' && typeof child.type === 'string') {
      walk(child, visit)
    }
  }
}

/** The name a JSX element is written with, or null for a fragment. */
function jsxName(element) {
  const name = element.openingElement.name
  if (name.type === 'JSXIdentifier') return name.name
  if (name.type === 'JSXMemberExpression') return null // Dynamic and friends: not checkable, not passed
  return null
}

/** Does this element render `Page` as its composition root — through a
 *  fragment or an expression container, and through a WRAPPER only when that
 *  wrapper is a shell: exactly one element child, which itself reaches Page.
 *
 *  The single-child condition is the rule, not a detail. A surface may put
 *  its own shell around the skeleton (`<div class="ui-settings"><Page/></div>`
 *  is how Settings has always been built), but the moment the wrapper has a
 *  second element child it is drawing chrome BESIDE the page — a header, a
 *  banner, a toolbar of its own — and that is the defect the checker exists
 *  to refuse, however deeply the `<Page>` sits inside it. An
 *  attribute-held element still does not count: a `<Show fallback={chrome}>`
 *  whose main branch is Page renders chrome on the other branch.
 */
function rendersPage(element) {
  const only = soleElementChild(element)
  if (only === null) return false
  if (jsxName(only) === 'Page') return true
  // A shell around a shell around the page is still the page, one at a time.
  if (jsxName(only) !== null) return rendersPage(only)
  return false
}

/** The element child of one JSX element, or null when there is none or more
 *  than one. Whitespace text and attribute-held elements do not count. */
function soleElementChild(element) {
  const found = []
  const collect = (children) => {
    for (const child of children) {
      if (child.type === 'JSXText') continue
      if (child.type === 'JSXElement') {
        found.push(child)
        continue
      }
      if (child.type === 'JSXFragment') {
        collect(child.children)
        continue
      }
      if (child.type === 'JSXExpressionContainer') {
        const inner = child.expression
        if (inner && inner.type === 'JSXElement') found.push(inner)
        else if (inner && inner.type === 'JSXFragment') collect(inner.children)
        continue
      }
      found.push(child)
    }
  }
  collect(element.children)
  return found.length === 1 && found[0].type === 'JSXElement' ? found[0] : null
}

/** A module's import map: local name → resolved file path (or null when the
 *  import is not a local file this checker can follow). */
function importMap(ast, fileDir) {
  const map = new Map()
  walk(ast, (node) => {
    if (node.type !== 'ImportDeclaration') return
    const sourcePath = node.source.value
    if (typeof sourcePath !== 'string' || !sourcePath.startsWith('.')) return
    for (const spec of node.specifiers) {
      if (spec.type !== 'ImportDefaultSpecifier' && spec.type !== 'ImportSpecifier') continue
      const local = spec.local.name
      map.set(local, resolveModulePath(fileDir, sourcePath))
    }
  })
  return map
}

function resolveModulePath(fileDir, sourcePath) {
  const base = resolve(fileDir, sourcePath)
  for (const candidate of [
    base,
    `${base}.tsx`,
    `${base}.ts`,
    join(base, 'index.tsx'),
    join(base, 'index.ts'),
  ]) {
    if (existsSync(candidate) && statSync(candidate).isFile()) return candidate
  }
  return null
}

/** The own return statements of a function: EVERY return whose nearest
 *  enclosing function is this one — through `if` branches and blocks, but
 *  never into a nested helper. A branch around the skeleton is exactly what
 *  must be seen here. */
function ownReturns(fn) {
  if (!fn) return []
  const body = fn.body
  if (!body) return []
  if (body.type !== 'BlockStatement') {
    // Arrow with an expression body: the expression is the return.
    return [{ type: 'ReturnStatement', argument: body }]
  }
  const returns = []
  const visit = (node) => {
    if (!node || typeof node !== 'object') return
    if (
      node.type === 'ArrowFunctionExpression' ||
      node.type === 'FunctionExpression' ||
      node.type === 'FunctionDeclaration'
    ) {
      return // a nested helper's returns are its own
    }
    if (node.type === 'ReturnStatement' && node.argument) {
      returns.push(node)
      return
    }
    for (const key of Object.keys(node)) {
      if (key === 'parent') continue
      const child = node[key]
      if (Array.isArray(child)) {
        for (const c of child) {
          if (c && typeof c === 'object' && typeof c.type === 'string') visit(c)
        }
      } else if (child && typeof child === 'object' && typeof child.type === 'string') {
        visit(child)
      }
    }
  }
  visit(body)
  return returns
}

/** Parse a file once and cache: classes, functions, and the parsed AST. */
const moduleCache = new Map()
function moduleFor(path) {
  if (moduleCache.has(path)) return moduleCache.get(path)
  moduleCache.set(path, null) // a cycle parses once
  let ast
  try {
    ast = parse(readFileSync(path, 'utf8'), {
      ecmaVersion: 'latest',
      sourceType: 'module',
      ecmaFeatures: { jsx: path.endsWith('.tsx') },
      loc: true,
      range: true,
    })
  } catch {
    return null
  }
  const declarations = new Map()
  walk(ast, (node) => {
    if (node.type === 'FunctionDeclaration' && node.id) declarations.set(node.id.name, node)
    if (node.type === 'VariableDeclarator' && node.id.type === 'Identifier') {
      const init = node.init
      if (init && (init.type === 'ArrowFunctionExpression' || init.type === 'FunctionExpression')) {
        declarations.set(node.id.name, init)
      }
    }
  })
  const classes = new Map()
  walk(ast, (node) => {
    if (node.type !== 'ClassDeclaration' || !node.id) return
    classes.set(node.id.name, node)
  })
  const mod = {
    ast,
    declarations,
    classes,
    imports: importMap(ast, dirname(path)),
    path,
  }
  moduleCache.set(path, mod)
  return mod
}

/** The pane base classes: what a tab may extend. `SolidPaneContent` is the
 *  seam a component surface uses (it owns the host element and the single
 *  Solid root); `BasePaneContent` is for a tab that owns its own DOM — a
 *  terminal grid, an editor — and is ALSO where a component surface hides
 *  when it does the host work itself. */
const PANE_BASES = new Set(['BasePaneContent', 'SolidPaneContent'])

/** The identifier `mount(target, host, signal)` receives first, or null when
 *  the method takes no such parameter. */
function mountTargetName(fn) {
  const [first] = fn.params ?? []
  if (!first) return null
  if (first.type === 'Identifier') return first.name
  return null
}

/** The first `render(…)`/`createRoot(…)` call in this body whose subtree
 *  targets the mount's own target element — i.e. the tab opens its Solid
 *  root itself rather than through the seam. A render into some other
 *  element (a notice over a pane the tab already built) is not this: it is
 *  chrome inside the tab's own DOM, and the tab's root is elsewhere. */
function opensRenderRootInto(body, targetName) {
  let found = null
  const visit = (node) => {
    if (found || !node || typeof node !== 'object') return
    if (
      node.type === 'CallExpression' &&
      node.callee.type === 'Identifier' &&
      (node.callee.name === 'render' || node.callee.name === 'createRoot') &&
      node.arguments.some((arg) => arg.type === 'Identifier' && arg.name === targetName)
    ) {
      found = node
      return
    }
    for (const key of Object.keys(node)) {
      if (key === 'parent') continue
      const child = node[key]
      if (Array.isArray(child)) child.forEach(visit)
      else if (child && typeof child === 'object' && typeof child.type === 'string') visit(child)
    }
  }
  visit(body)
  return found
}

/**
 * Scan one source text for surfaces that escape the Page skeleton.
 *
 * @param {string} file — path to report on the violation (baseline key prefix)
 * @param {string} source — file contents
 * @returns {Array<{file:string,line:number,column:number,id:string,reason:string}>}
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
    const first = String(err.message).split('\n')[0]
    return [{ file, line: 0, column: 0, id: 'PARSE', reason: 'PARSE', detail: first }]
  }

  // Import-eligible classes in this file: name → superClass identifier name.
  const classes = new Map()
  walk(ast, (node) => {
    if (node.type !== 'ClassDeclaration' || !node.id) return
    const sup = node.superClass
    classes.set(node.id.name, sup && sup.type === 'Identifier' ? sup.name : null)
  })

  const violations = []
  walk(ast, (node) => {
    if (node.type !== 'ClassDeclaration' || !node.id) return
    const superName = classes.get(node.id.name)
    const isPane = superName === 'SolidPaneContent'

    // THE ENTRY POINT IS THE MOUNT, NOT THE METHOD THAT HAPPENS TO EXIST.
    // Reading only `renderContent` made the rule opt-in: a tab that renders
    // its own Solid root inside `mount(target, …)` — extending
    // `BasePaneContent`, or a class that simply never spells
    // `renderContent` — was invisible to the checker, so a surface with its
    // own chrome could pass by not having the method the rule looks for.
    // Any pane class that opens a render root INTO ITS TARGET is a component
    // surface mounted outside the seam, whatever it calls afterwards.
    if (PANE_BASES.has(superName)) {
      for (const member of node.body.body) {
        if (member.type !== 'MethodDefinition') continue
        if (!(member.key.type === 'Identifier' && member.key.name === 'mount')) continue
        const targetName = mountTargetName(member.value)
        if (targetName === null) continue
        const opens = opensRenderRootInto(member.value.body, targetName)
        if (opens !== null) {
          violations.push({
            file,
            line: opens.loc.start.line,
            column: opens.loc.start.column + 1,
            id: node.id.name,
            reason: 'the tab opens its own render root instead of the SolidPaneContent seam',
          })
        }
      }
    }
    walk(node.body, (member) => {
      if (member.type !== 'MethodDefinition') return
      if (!(member.key.type === 'Identifier' && member.key.name === 'renderContent')) return
      if (!isPane) {
        violations.push({
          file,
          line: node.loc.start.line,
          column: node.loc.start.column + 1,
          id: node.id.name,
          reason: 'renderContent outside SolidPaneContent',
        })
        return
      }
      // The seam: render(() => <…/>, root) or render(createComponent(…), root).
      let seams = []
      walk(member.value.body, (n) => {
        if (
          n.type === 'CallExpression' &&
          n.callee.type === 'Identifier' &&
          n.callee.name === 'render' &&
          n.arguments.length > 0
        ) {
          seams.push(n.arguments[0])
        }
      })
      if (seams.length === 0) {
        violations.push({
          file,
          line: member.loc.start.line,
          column: member.loc.start.column + 1,
          id: node.id.name,
          reason: 'renderContent does not open a render seam',
        })
        return
      }
      const absPath = resolve(FRONTEND_DIR, file)
      const mod = {
        ast,
        declarations: localDeclarations(ast),
        imports: importMap(ast, dirname(absPath)),
        classes,
        path: absPath,
      }
      for (const seam of seams) {
        const fn =
          seam.type === 'ArrowFunctionExpression' || seam.type === 'FunctionExpression'
            ? seam
            : null
        if (!fn) {
          violations.push({
            file,
            line: seam.loc.start.line,
            column: seam.loc.start.column + 1,
            id: node.id.name,
            reason: 'render seam is not a component function',
          })
          continue
        }
        const roots = mountedRootsWith(fn, mod)
        for (const root of roots) {
          if (root.unresolved) {
            violations.push({
              file,
              line: root.unresolved.loc.start.line,
              column: root.unresolved.loc.start.column + 1,
              id: node.id.name,
              reason: 'the mount point does not render the Page skeleton',
            })
            continue
          }
          if (!rootFollowsPage(root)) {
            violations.push({
              file,
              line: root.element.loc.start.line,
              column: root.element.loc.start.column + 1,
              id: node.id.name,
              reason: 'the mounted surface renders around the Page skeleton',
            })
          }
        }
      }
    })
  })
  return violations
}

/** Local function declarations of one AST (same-file components). */
function localDeclarations(ast) {
  const map = new Map()
  walk(ast, (node) => {
    if (node.type === 'FunctionDeclaration' && node.id) map.set(node.id.name, node)
    if (node.type === 'VariableDeclarator' && node.id.type === 'Identifier') {
      const init = node.init
      if (init && (init.type === 'ArrowFunctionExpression' || init.type === 'FunctionExpression')) {
        map.set(node.id.name, init)
      }
    }
  })
  return map
}

/** Is this name imported from the kit (frontend/src/ui)? The kit DEFINES the
 *  Page skeleton and every documented derivative of it, so a surface whose
 *  root is one of them is built on the kit — and the checker must stop at
 *  that import rather than following into the kit's own internals, where
 *  every component is a `<div>` and none of them is `Page`. */
function isKitImport(module, name) {
  const from = module.imports.get(name)
  return typeof from === 'string' && from.includes(`${FRONTEND_DIR}/src/ui`)
}

/** The mounted roots, followed through the surface's own components — both
 *  `createComponent(...)` hops and a JSX element naming a component this
 *  module (or its imports) defines, at most three hops: mount → surface →
 *  its wrappers → root. A JSX element the module cannot resolve stays a
 *  root to be judged where it stands. */
function mountedRootsWith(fn, mod) {
  const roots = []
  const follow = (node, module, depth) => {
    for (const ret of ownReturns(node)) {
      const arg = ret.argument
      if (arg.type === 'JSXElement') {
        const name = jsxName(arg)
        const followable =
          depth < 3 &&
          name !== null &&
          name[0] === name[0].toUpperCase() &&
          name !== 'Page' &&
          (module.declarations.has(name) || module.imports.has(name))
        if (followable && !isKitImport(module, name)) {
          const local = module.declarations.get(name)
          if (local) {
            follow(local, module, depth + 1)
            continue
          }
          const from = module.imports.get(name)
          if (from && existsSync(from)) {
            const target = moduleFor(from)
            if (target) {
              follow(
                target.declarations.get(name) ?? firstExportedFunction(target),
                target,
                depth + 1,
              )
              continue
            }
          }
        }
        roots.push({ element: arg, module })
        continue
      }
      if (
        arg.type === 'CallExpression' &&
        arg.callee.type === 'Identifier' &&
        arg.callee.name === 'createComponent' &&
        arg.arguments.length > 0 &&
        arg.arguments[0].type === 'Identifier' &&
        depth < 2
      ) {
        const name = arg.arguments[0].name
        const local = module.declarations.get(name)
        if (local) {
          follow(local, module, depth + 1)
          continue
        }
        if (isKitImport(module, name)) {
          roots.push({ element: arg, module })
          continue
        }
        const from = module.imports.get(name)
        if (from && existsSync(from)) {
          const target = moduleFor(from)
          if (target) {
            follow(
              target.declarations.get(name) ?? firstExportedFunction(target),
              target,
              depth + 1,
            )
            continue
          }
        }
        roots.push({ unresolved: arg })
        continue
      }
      roots.push({ unresolved: arg })
    }
  }
  follow(fn, mod, 0)
  return roots
}

/** An imported module's component: the declaration the import names, or the
 *  file's first exported function — the shape every surface component here
 *  follows. */
function firstExportedFunction(mod) {
  let found = null
  walk(mod.ast, (node) => {
    if (found) return
    const isExport =
      (node.type === 'ExportNamedDeclaration' && node.declaration) ||
      node.type === 'ExportDefaultDeclaration'
    const decl = isExport ? node.declaration : null
    if (!decl) return
    if (decl.type === 'FunctionDeclaration' && decl.id) found = decl
    if (
      decl.type === 'VariableDeclaration' &&
      decl.declarations.length > 0 &&
      decl.declarations[0].id.type === 'Identifier'
    ) {
      const init = decl.declarations[0].init
      if (init && (init.type === 'ArrowFunctionExpression' || init.type === 'FunctionExpression')) {
        found = init
      }
    }
  })
  return found
}

/** The kit components that may be a surface's root: the ones that THEMSELVES
 *  compose `Page`. Resolved by following the import into `frontend/src/ui/`
 *  and asking the same question of its own composition, so the rule needs no
 *  hand-kept list: a new kit component that wraps Page is a derivative the
 *  day it exists, and one that does not wrap it — `StatusCard`, `EmptyState`,
 *  a button — never becomes a skeleton just because it lives in the kit.
 *
 *  Before this, ANY import from `src/ui` passed, so a tab whose whole root was
 *  a centred `<StatusCard/>` — chrome with no page around it — was reported
 *  as compliant.
 */
const kitSeen = new Set()
function kitRendersPage(importPath, name) {
  const key = `${importPath}#${name}`
  if (kitSeen.has(key)) return false
  if (!existsSync(importPath)) return false
  const mod = moduleFor(importPath)
  if (!mod) return false
  const decl = mod.declarations.get(name) ?? firstExportedFunction(mod)
  if (!decl) return false
  kitSeen.add(key)
  try {
    const roots = mountedRootsWith(decl, mod)
    return roots.length > 0 && roots.every((root) => !root.unresolved && rootFollowsPage(root))
  } finally {
    kitSeen.delete(key)
  }
}

/** The one question: does this mounted root follow the Page skeleton? */
function rootFollowsPage(root) {
  const { element, module } = root
  const name = jsxName(element)
  if (name === 'Page') return true
  if (name === null) return false
  // A kit component that composes Page itself (see kitRendersPage) — the
  // documented derivative, not any import from the kit.
  const importSource = module.imports.get(name)
  if (
    importSource &&
    importSource.includes(`${FRONTEND_DIR}/src/ui`) &&
    kitRendersPage(importSource, name)
  ) {
    return true
  }
  // A surface's own shell around the page: exactly one element child, which
  // reaches Page. The single-child rule is what refuses `<div><header/>…
  // <Page/></div>` — chrome beside the page.
  if (rendersPage(element)) return true
  // A followed component whose own file declares the name locally — already
  // followed; its returns were checked as roots. Reaching here with a local
  // name means the element IS the component's JSX and carried no Page.
  return false
}

/**
 * Scan every application .ts/.tsx file under `dir` (skipping node_modules,
 * dist, generated, the kit itself and tests — the kit defines the skeleton
 * and does not consume it). Paths are reported relative to `base` so
 * baseline keys are stable.
 */
export function scanTree(dir, base) {
  const violations = []
  const walkDir = (d) => {
    for (const entry of readdirSync(d, { withFileTypes: true })) {
      const full = join(d, entry.name)
      if (entry.isDirectory()) {
        if (entry.name === 'node_modules' || entry.name === 'dist' || entry.name === 'generated') {
          continue
        }
        if (dir === SRC_DIR && entry.name === 'ui') continue
        walkDir(full)
      } else if (
        (entry.name.endsWith('.ts') || entry.name.endsWith('.tsx')) &&
        !entry.name.endsWith('.test.ts') &&
        !entry.name.endsWith('.test.tsx') &&
        !entry.name.endsWith('.d.ts')
      ) {
        const file = relative(base, full)
        violations.push(...scanSource(file, readFileSync(full, 'utf8')))
      }
    }
  }
  walkDir(dir)
  return violations
}

/** Stable key that lets a baseline entry survive line moves. */
export function violationKey(v) {
  return `${v.file}:${v.id}`
}

function loadBaseline() {
  const map = new Map()
  try {
    const data = JSON.parse(readFileSync(BASELINE_PATH, 'utf8'))
    for (const v of data.violations) {
      map.set(violationKey(v), v)
    }
  } catch {
    // No baseline — every violation is an error
  }
  return map
}

// ─── CLI entry point ──────────────────────────────────────────────────────
if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const updateMode = process.env.NOCX_BASELINE_UPDATE === '1'
  const fileArgs = process.argv.slice(2).filter((a) => a.endsWith('.tsx') || a.endsWith('.ts'))

  let violations
  let baseline
  if (fileArgs.length > 0) {
    violations = fileArgs.flatMap((file) => scanSource(file, readFileSync(file, 'utf8')))
    baseline = new Map()
  } else {
    violations = scanTree(SRC_DIR, FRONTEND_DIR)
    baseline = updateMode ? new Map() : loadBaseline()
  }

  const unbaselined = violations.filter((v) => !baseline.has(violationKey(v)))

  for (const v of violations) {
    if (v.reason === 'PARSE') {
      console.error(`  PARSE ERROR: ${v.file}: ${v.detail ?? v.reason}`)
    } else {
      console.log(`${v.file}:${v.line}: ${v.id} — ${v.reason}`)
    }
  }

  if (unbaselined.length > 0) {
    console.error(`Page-root violations: ${violations.length} total, ${unbaselined.length} new.`)
    for (const v of unbaselined) {
      if (v.reason === 'PARSE') continue
      console.error(`  NEW: ${v.file}:${v.line} ${v.id} — ${v.reason}`)
    }
    console.error(
      'An application surface is built on the kit Page (src/ui/page.tsx) from the point it is',
      'mounted at — never on surface-owned chrome beside it. Build the surface on Page (a',
      'titleHidden, contained mode where the tab names it), or — when the base genuinely does',
      'not fit — add the typed variant INSIDE src/ui/, not in the surface. If a violation is',
      'genuinely deliberate, record why in the baseline:',
      '`node lint-fixtures/update-page-root-baseline.mjs` (it refuses to grow; every entry keeps a reason).',
    )
    process.exitCode = 1
  } else if (violations.length > 0) {
    console.error(`Page-root violations: ${violations.length} (all baselined).`)
  }
}
