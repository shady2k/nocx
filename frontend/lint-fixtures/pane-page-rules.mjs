/**
 * The pane-page gate (nocx-e6kmg.2, ALX-3232) — three rules, zero LLM:
 *
 *   nocx/pane-page-root      Every class that (transitively, through aliases,
 *                            re-exports and intermediate classes) extends
 *                            `SolidPaneContent` must reach `Page` from
 *                            `src/ui/page.tsx` at the root of EVERY branch of
 *                            its `renderContent` — directly, through one
 *                            statically resolvable entry component, or through
 *                            an official wrapper declared in `src/ui/` that
 *                            itself reaches `Page`. A root that is a raw
 *                            element, a fragment, a branch that renders
 *                            nothing, a same-named fake `Page`, a dynamic or
 *                            unresolvable root, or a SECOND application
 *                            component past the entry is an error, not a pass.
 *
 *   nocx/no-self-made-header A `<header>` element or `role="banner"` in an
 *                            application surface outside `src/ui/` — the page
 *                            banner belongs to Page. Section headings (`<h2>`
 *                            and friends) stay allowed.
 *
 *   nocx/no-page-gate-disable  An `eslint-disable` that names either rule (or
 *                            disables every rule at once) is reported — these
 *                            rules may not be silenced inline in the mandatory
 *                            pass, while existing point suppressions of other
 *                            rules keep working.
 *
 * `pane-page-root` asks the TypeScript checker: it resolves heritage through
 * `getBaseTypes` and JSX names through symbols, so an alias, a re-export or a
 * local same-name symbol cannot slip past. A lint run WITHOUT a type program is
 * a failure, not a silent pass.
 *
 * Fixtures: `lint-fixtures/page-gate-fixture/`, run by
 * `lint-fixtures/check-page-gate.mjs` (asserted by `lint-fixtures/gate.sh`)
 * and re-proven by `lint-fixtures/pane-page-gate.test.mjs` under the
 * lint-fixtures vitest config.
 */

import ts from 'typescript'
import { resolve, relative } from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const FRONTEND_DIR = resolve(__dirname, '..')
const SRC_DIR = resolve(FRONTEND_DIR, 'src')
const UI_DIR = resolve(SRC_DIR, 'ui')

export const PAGE_GATE_RULE_IDS = [
  'nocx/pane-page-root',
  'nocx/no-self-made-header',
  'nocx/no-page-gate-disable',
]

// ── shared resolution helpers ────────────────────────────────────────────────

/** The symbol a TS node names, with import aliases resolved to the declaration. */
function declaredSymbolOf(checker, node) {
  let sym
  try {
    sym = checker.getSymbolAtLocation(node)
  } catch {
    return null
  }
  if (!sym) return null
  return aliasedSymbol(checker, sym)
}

function aliasedSymbol(checker, sym) {
  try {
    if (sym.flags & ts.SymbolFlags.Alias) return checker.getAliasedSymbol(sym)
  } catch {
    // An alias that cannot be resolved is not a declaration we can name.
  }
  return sym
}

/** `Page` is the exported function declared in src/ui/page.tsx — recognised by
 *  declaration, so a local or imported same-name symbol never counts. */
function isRealPageSymbol(symbol) {
  if (!symbol || String(symbol.escapedName) !== 'Page') return false
  for (const decl of symbol.declarations ?? []) {
    if (!ts.isFunctionDeclaration(decl)) continue
    if (resolve(decl.getSourceFile().fileName) === resolve(UI_DIR, 'page.tsx')) return true
  }
  return false
}

function isSolidPaneContentSymbol(symbol) {
  if (!symbol || String(symbol.escapedName) !== 'SolidPaneContent') return false
  for (const decl of symbol.declarations ?? []) {
    if (!ts.isClassDeclaration(decl)) continue
    if (resolve(decl.getSourceFile().fileName) === resolve(SRC_DIR, 'solid-pane-content.ts')) {
      return true
    }
  }
  return false
}

/** The component a symbol names: a function declaration, or a const holding an
 *  arrow / function expression. Anything else (a class, an opaque binding) is
 *  not statically analysable. */
function componentFunctionOf(symbol) {
  for (const decl of symbol.declarations ?? []) {
    if (ts.isFunctionDeclaration(decl)) return decl.body ? decl : null
    if (ts.isVariableDeclaration(decl)) {
      const init = unwrapTs(decl.initializer)
      if (init && (ts.isArrowFunction(init) || ts.isFunctionExpression(init))) return init
    }
  }
  return null
}

function unwrapTs(node) {
  while (
    node &&
    (ts.isParenthesizedExpression(node) ||
      ts.isAsExpression(node) ||
      ts.isTypeAssertionExpression(node) ||
      ts.isNonNullExpression(node) ||
      ts.isSatisfiesExpression(node) ||
      ts.isJsxExpression(node))
  ) {
    node = node.expression
  }
  return node
}

function isJsxRoot(node) {
  return ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node) || ts.isJsxFragment(node)
}

/** The literal truth of a `when`/test expression, when it has one. A guard
 *  the source spells as `false` renders nothing — and a pane root that is
 *  nothing is the empty branch the contract refuses (nocx-e6kmg.2). */
function staticBoolean(node) {
  if (!node) return null
  if (node.kind === ts.SyntaxKind.TrueKeyword) return true
  if (node.kind === ts.SyntaxKind.FalseKeyword) return false
  return null
}

function isNothing(node) {
  if (!node) return true
  return (
    node.kind === ts.SyntaxKind.NullKeyword ||
    node.kind === ts.SyntaxKind.UndefinedKeyword ||
    node.kind === ts.SyntaxKind.FalseKeyword ||
    (ts.isIdentifier(node) && node.text === 'undefined')
  )
}

/** The JSX roots a component function renders: every `return` expression at the
 *  body's own statement level (not inside a nested function), or the body
 *  itself when the function is an expression-bodied arrow. A bare `return` is
 *  a root of nothing — the empty branch the contract refuses. */
function componentRoots(fnNode) {
  if (ts.isArrowFunction(fnNode) && !ts.isBlock(fnNode.body)) {
    return [unwrapTs(fnNode.body)]
  }
  const body = ts.isFunctionLike(fnNode) && ts.isBlock(fnNode.body) ? fnNode.body : null
  if (!body) return [null]
  const roots = []
  const walk = (node) => {
    ts.forEachChild(node, (child) => {
      if (ts.isFunctionLike(child)) return // a nested component's own body is its own question
      if (ts.isReturnStatement(child)) {
        roots.push(child.expression ? unwrapTs(child.expression) : null)
        return
      }
      walk(child)
    })
  }
  walk(body)
  return roots
}

/** `file:line` of a TS node, for the message's {{at}} suffix. */
function atOf(node) {
  if (!node || typeof node.getStart !== 'function') return ''
  let sf
  let pos
  try {
    sf = node.getSourceFile()
    pos = node.getStart(sf)
  } catch {
    return ''
  }
  const { line } = sf.getLineAndCharacterOfPosition(pos)
  const file = relative(FRONTEND_DIR, resolve(sf.fileName)).replace(/\\/g, '/')
  return ` (at ${file}:${line + 1})`
}

/**
 * Whether one root expression reaches Page. Returns null on success, or the
 * first failure `{ messageId, data }`. `depth` counts component boundaries
 * crossed: the component the render callback invokes is the ENTRY and may be
 * application code; past it, only `src/ui/` wrappers may stand between the
 * entry and Page. Control-flow components add no boundary — each branch is
 * checked in its own right at the depth it stands at.
 */
function reachesPage(root, checker, stack, depth) {
  const node = unwrapTs(root)
  if (isNothing(node)) return { messageId: 'emptyBranch', data: { at: atOf(root) } }

  if (ts.isJsxFragment(node)) {
    return { messageId: 'fragmentRoot', data: { at: atOf(node) } }
  }
  if (ts.isJsxElement(node)) {
    return checkTag(
      node.openingElement.tagName,
      node,
      propsOf(node.openingElement.attributes),
      checker,
      stack,
      depth,
    )
  }
  if (ts.isJsxSelfClosingElement(node)) {
    return checkTag(node.tagName, node, propsOf(node.attributes), checker, stack, depth)
  }
  if (ts.isConditionalExpression(node)) {
    return (
      reachesPage(node.whenTrue, checker, stack, depth) ??
      reachesPage(node.whenFalse, checker, stack, depth)
    )
  }
  if (ts.isBinaryExpression(node)) {
    const op = node.operatorToken.kind
    if (op === ts.SyntaxKind.AmpersandAmpersandToken) {
      // `guard && <Page/>` renders nothing when the guard fails — an empty
      // branch, which the contract refuses. JSX on the guard side is another
      // branch, not a condition.
      const right = reachesPage(node.right, checker, stack, depth)
      if (right && right.messageId !== 'emptyBranch') return right
      const left = unwrapTs(node.left)
      if (isJsxRoot(left)) return reachesPage(left, checker, stack, depth)
      return { messageId: 'emptyBranch', data: { at: atOf(node) } }
    }
    if (op === ts.SyntaxKind.BarBarToken || op === ts.SyntaxKind.QuestionQuestionToken) {
      const left = unwrapTs(node.left)
      if (op === ts.SyntaxKind.QuestionQuestionToken && isNothing(left)) {
        return reachesPage(node.right, checker, stack, depth)
      }
      return (
        reachesPage(node.left, checker, stack, depth) ??
        reachesPage(node.right, checker, stack, depth)
      )
    }
  }
  if (ts.isCallExpression(node)) {
    const callee = unwrapTs(node.expression)
    if (ts.isIdentifier(callee) && callee.text === 'createComponent') {
      const target = unwrapTs(node.arguments[0])
      if (!target || !ts.isIdentifier(target)) {
        return {
          messageId: 'unresolvableRoot',
          data: {
            name: 'createComponent(?)',
            at: atOf(node),
          },
        }
      }
      return checkTag(target, node, propsOf(node.arguments[1]), checker, stack, depth)
    }
    return {
      messageId: 'unresolvableRoot',
      data: { name: node.getText().slice(0, 40), at: atOf(node) },
    }
  }
  if (ts.isIdentifier(node)) {
    // `return SomeComponent` — a component handed straight back.
    return checkTag(node, node, null, checker, stack, depth)
  }
  return {
    messageId: 'unresolvableRoot',
    data: { name: node.getText().slice(0, 40), at: atOf(node) },
  }
}

/** The JSX-carrying props one element call carries, from either a JSX
 *  attribute list or a createComponent props object. Only the shapes control
 *  flow actually reads: fallback and children. */
function propsOf(propsNode) {
  const out = { fallback: [], children: [], when: null }
  if (!propsNode) return out
  if (ts.isJsxAttributes(propsNode)) {
    for (const attr of propsNode.properties) {
      if (!ts.isJsxAttribute(attr) || !ts.isIdentifier(attr.name)) continue
      const value = attr.initializer ? unwrapTs(attr.initializer) : null
      if (attr.name.text === 'fallback' && value) out.fallback.push(value)
      if (attr.name.text === 'children' && value) out.children.push(value)
      if (attr.name.text === 'when' && value) out.when = value
    }
  } else if (ts.isObjectLiteralExpression(propsNode)) {
    for (const prop of propsNode.properties) {
      if (!ts.isPropertyAssignment(prop) || !ts.isIdentifier(prop.name)) continue
      const value = unwrapTs(prop.initializer)
      if (prop.name.text === 'fallback' && value) out.fallback.push(value)
      if (prop.name.text === 'children' && value) out.children.push(value)
      if (prop.name.text === 'when' && value) out.when = value
    }
  }
  return out
}

/** JSX children of a <Show>…</Show> element form, as root expressions. */
function jsxChildrenOf(element) {
  const out = []
  for (const child of element.children) {
    const inner = unwrapTs(child)
    if (inner && (isJsxRoot(inner) || ts.isIdentifier(inner))) out.push(inner)
  }
  return out
}

function checkTag(tagNode, elementNode, props, checker, stack, depth) {
  if (!ts.isIdentifier(tagNode)) {
    return {
      messageId: 'unresolvableRoot',
      data: { name: tagNode.getText().slice(0, 40), at: atOf(elementNode) },
    }
  }
  const name = tagNode.text

  // Solid's control flow is a branch container, not a page shell: each branch
  // must reach Page in its own right, at the depth it stands at. Dynamic is
  // the one control-flow component whose target cannot be resolved — banned.
  if (SOLID_CONTROL_FLOW.has(name)) {
    if (name === 'Dynamic') {
      return {
        messageId: 'unresolvableRoot',
        data: { name: 'Dynamic', at: atOf(elementNode) },
      }
    }
    // `when` decides which branches can render at all. A statically FALSE
    // guard with no fallback renders an empty page — the branch that used to
    // pass silently because only the JSX children were collected
    // (nocx-e6kmg.2 review, blocker 2).
    const when = name === 'Show' && props ? staticBoolean(props.when) : null
    const branches = []
    if (ts.isJsxElement(elementNode)) {
      if (when !== false) branches.push(...jsxChildrenOf(elementNode))
    } else if (props && when !== false) {
      branches.push(...props.children)
    }
    if ((name === 'Show' || props) && props) branches.push(...props.fallback)
    if (branches.length === 0) {
      return { messageId: 'emptyBranch', data: { at: atOf(elementNode) } }
    }
    for (const branch of branches) {
      const failure = reachesPage(branch, checker, stack, depth)
      if (failure) return failure
    }
    return null
  }

  // A lowercase name is an HTML element — a raw root.
  if (/^[a-z]/.test(name)) {
    return { messageId: 'rawRoot', data: { tag: name, at: atOf(elementNode) } }
  }

  const symbol = declaredSymbolOf(checker, tagNode)
  if (!symbol) {
    return {
      messageId: 'unresolvableRoot',
      data: { name, at: atOf(elementNode) },
    }
  }
  if (isRealPageSymbol(symbol)) return null
  if (String(symbol.escapedName) === 'Page') {
    return { messageId: 'fakePage', data: { name, at: atOf(elementNode) } }
  }

  const fn = componentFunctionOf(symbol)
  if (!fn) {
    return {
      messageId: 'unresolvableRoot',
      data: { name, at: atOf(elementNode) },
    }
  }
  const file = resolve(fn.getSourceFile().fileName)

  if (file === UI_DIR || file.startsWith(UI_DIR + `${'/'}`)) {
    // An official wrapper: it must itself reach Page on every branch.
    if (stack.has(symbol)) {
      return { messageId: 'wrapperCycle', data: { name, at: atOf(elementNode) } }
    }
    const next = new Set(stack)
    next.add(symbol)
    const roots = componentRoots(fn)
    if (roots.length === 0) {
      return { messageId: 'emptyBranch', data: { at: atOf(elementNode) } }
    }
    for (const root of roots) {
      const failure = reachesPage(root, checker, next, depth)
      if (failure) return failure
    }
    return null
  }

  // Application component. The render callback's own entry (depth 0) may be
  // one; anything deeper is a second shell between the entry and Page.
  if (depth === 0) {
    const next = new Set(stack)
    next.add(symbol)
    const roots = componentRoots(fn)
    if (roots.length === 0) {
      return { messageId: 'emptyBranch', data: { at: atOf(elementNode) } }
    }
    for (const root of roots) {
      const failure = reachesPage(root, checker, next, 1)
      if (failure) return failure
    }
    return null
  }
  return {
    messageId: 'intermediary',
    data: {
      name,
      file: relative(FRONTEND_DIR, file).replace(/\\/g, '/'),
      at: atOf(elementNode),
    },
  }
}

/** Whether an identifier names the `render` export of `solid-js/web` — the
 *  one function that mounts a Solid root. A local, shadowing function is not
 *  it, whatever it is called. */
function isSolidWebRender(checker, node) {
  const symbol = declaredSymbolOf(checker, node)
  if (!symbol) return false
  return (symbol.declarations ?? []).some((decl) => {
    const file = resolve(decl.getSourceFile().fileName).replace(/\\/g, '/')
    return /\/solid-js\/web\//.test(file) || /\/solid-js\/web\.(d\.ts|js|mjs)$/.test(file)
  })
}

function classExtendsPaneContent(checker, classDecl) {
  if (!classDecl.name) return false
  const symbol = checker.getSymbolAtLocation(classDecl.name)
  if (!symbol) return false
  let type
  try {
    type = checker.getDeclaredTypeOfSymbol(symbol)
  } catch {
    return false
  }
  const seen = new Set()
  let level = [type]
  while (level.length > 0) {
    const next = []
    for (const t of level) {
      let bases
      try {
        bases = checker.getBaseTypes(t) ?? []
      } catch {
        bases = []
      }
      for (const base of bases) {
        const baseSymbol = aliasedSymbol(checker, base.symbol ?? base.aliasSymbol)
        if (!baseSymbol) continue
        if (isSolidPaneContentSymbol(baseSymbol)) return true
        const key = `${String(baseSymbol.escapedName)}@${resolve(
          baseSymbol.declarations?.[0]?.getSourceFile().fileName ?? '',
        )}`
        if (seen.has(key)) continue
        seen.add(key)
        next.push(base)
      }
    }
    level = next
  }
  return false
}

// ── messages ─────────────────────────────────────────────────────────────────

const SOLID_CONTROL_FLOW = new Set([
  'Show',
  'For',
  'Index',
  'Switch',
  'Match',
  'Portal',
  'Suspense',
  'ErrorBoundary',
])

const PAGE_ROOT_MESSAGES = {
  noProgram:
    'lint run carries no TypeScript program — the pane-page contract cannot be checked without type information, so this is a failure, not a pass',
  noRenderRoot:
    "renderContent() of a SolidPaneContent subclass must render through render from solid-js/web (a same-named local function is not the surface's root), so the pane-page contract can be checked{{at}}",
  noRenderContent:
    'a concrete SolidPaneContent subclass must implement renderContent() rendering Page from ui/page.tsx',
  rawRoot:
    'the pane root must BE Page from ui/page.tsx (or reach it through the entry component or a wrapper from src/ui/) — this branch renders <{{tag}}> instead{{at}}',
  fragmentRoot:
    'the pane root must be one component that reaches Page from ui/page.tsx, not a fragment{{at}}',
  emptyBranch:
    'a render branch of the pane root renders nothing — every branch must reach Page from ui/page.tsx{{at}}',
  fakePage:
    '"{{name}}" is not Page from ui/page.tsx — a same-named symbol does not satisfy the pane contract{{at}}',
  unresolvableRoot:
    'the pane root "{{name}}" cannot be resolved statically — renderContent must reach Page from ui/page.tsx on every branch{{at}}',
  intermediary:
    '"{{name}}" ({{file}}) is an application component past the render entry — between the entry and Page only components declared in src/ui/ may stand{{at}}',
  wrapperCycle:
    'the wrapper "{{name}}" reaches itself — a wrapper in src/ui/ must statically reach Page from ui/page.tsx{{at}}',
}

const HEADER_MESSAGES = {
  selfMadeHeader:
    'a <header> banner in an application surface hand-rolls page chrome — the banner belongs to Page from ui/page.tsx (section headings such as <h2> stay allowed)',
  bannerRole:
    'role="banner" in an application surface impersonates the page banner Page owns — use Page from ui/page.tsx',
}

const DISABLE_MESSAGES = {
  gateDisabled:
    'eslint-disable names the pane-page gate ({{target}}) — these rules may not be silenced inline in the mandatory pass; fix the surface instead',
  bareDisable:
    'eslint-disable with no rule list silences every rule, including the pane-page gate — name the rule you mean, and fix the surface instead of suppressing the gate',
}

// ── the rule objects ─────────────────────────────────────────────────────────

export const panePageRules = {
  'pane-page-root': {
    meta: {
      type: 'problem',
      docs: {
        description:
          'Every SolidPaneContent subclass must reach Page from src/ui/page.tsx at the root of every render branch (nocx-e6kmg.2).',
      },
      messages: PAGE_ROOT_MESSAGES,
      schema: [],
    },
    create(context) {
      const services = context.sourceCode?.parserServices ?? context.parserServices
      if (!services?.program || !services.esTreeNodeToTSNodeMap) {
        context.report({ loc: { line: 1, column: 0 }, messageId: 'noProgram' })
        return {}
      }
      const checker = services.program.getTypeChecker()
      const toTs = (node) => services.esTreeNodeToTSNodeMap.get(node)

      return {
        ClassDeclaration(node) {
          const tsClass = toTs(node)
          if (!tsClass || !classExtendsPaneContent(checker, tsClass)) return

          if (tsClass.modifiers?.some((m) => m.kind === ts.SyntaxKind.AbstractKeyword)) return

          const renderContent = tsClass.members.find(
            (member) =>
              ts.isMethodDeclaration(member) &&
              ts.isIdentifier(member.name) &&
              member.name.text === 'renderContent',
          )
          if (!renderContent || !renderContent.body) {
            context.report({ node, messageId: 'noRenderContent' })
            return
          }

          // `render` must BE the one from `solid-js/web`. A local function of
          // the same name that ignores the factory and mounts something else
          // was the bypass the gate could not see (nocx-e6kmg.2 review, major
          // 3): the rule read the NAME, so it read the wrong root.
          const renderCalls = []
          let foreignRender = null
          const walk = (n) => {
            if (
              ts.isCallExpression(n) &&
              ts.isIdentifier(n.expression) &&
              n.expression.text === 'render'
            ) {
              if (isSolidWebRender(checker, n.expression)) renderCalls.push(n)
              else if (!foreignRender) foreignRender = n
              return
            }
            ts.forEachChild(n, walk)
          }
          walk(renderContent.body)

          if (renderCalls.length === 0) {
            context.report({
              node,
              messageId: 'noRenderRoot',
              data: foreignRender ? { at: atOf(foreignRender) } : { at: atOf(renderContent) },
            })
            return
          }

          if (renderCalls.length === 0) {
            context.report({ node, messageId: 'noRenderRoot' })
            return
          }

          for (const call of renderCalls) {
            const factory = unwrapTs(call.arguments[0])
            if (!factory || !(ts.isArrowFunction(factory) || ts.isFunctionExpression(factory))) {
              context.report({
                node,
                messageId: 'unresolvableRoot',
                data: { name: 'render(…)', at: atOf(toTs(call)) },
              })
              continue
            }
            const roots = componentRoots(factory)
            for (const root of roots) {
              const failure = reachesPage(root, checker, new Set(), 0)
              if (failure) {
                // One report per render call, at the class: the message names
                // where the chain breaks.
                context.report({ node, messageId: failure.messageId, data: failure.data })
                break
              }
            }
          }
        },
      }
    },
  },

  'no-self-made-header': {
    meta: {
      type: 'problem',
      docs: {
        description:
          'Reject self-made <header> banners and role="banner" in application surfaces outside src/ui/ (nocx-e6kmg.2).',
      },
      messages: HEADER_MESSAGES,
      schema: [],
    },
    create(context) {
      const filename = context.filename ?? context.getFilename()
      const rel = relative(FRONTEND_DIR, filename).replace(/\\/g, '/')
      // The kit owns page chrome; tests build whatever they test; generated
      // files are the generator's output.
      if (rel.includes('/src/ui/')) return {}
      if (/\.(test|spec)\.(ts|tsx)$/.test(rel)) return {}
      if (rel.includes('/test-support/')) return {}
      if (rel.includes('/src/generated/')) return {}
      if (!rel.startsWith('src/')) return {}

      return {
        JSXOpeningElement(node) {
          if (node.name.type !== 'JSXIdentifier') return
          if (node.name.name !== 'header') return
          context.report({ node, messageId: 'selfMadeHeader' })
        },
        JSXAttribute(node) {
          if (node.name?.name !== 'role') return
          const value = node.value
          if (!value || value.type !== 'Literal' || value.value !== 'banner') return
          context.report({ node, messageId: 'bannerRole' })
        },
      }
    },
  },

  'no-page-gate-disable': {
    meta: {
      type: 'problem',
      docs: {
        description:
          'An eslint-disable naming the pane-page gate (or silencing every rule) is reported — the gate may not be suppressed inline (nocx-e6kmg.2).',
      },
      messages: DISABLE_MESSAGES,
      schema: [],
    },
    create(context) {
      const GATE = /nocx\/(pane-page-root|no-self-made-header|no-page-gate-disable)\b/
      return {
        Program() {
          for (const comment of context.sourceCode.getAllComments()) {
            const text = comment.value
            const gateHit = text.match(GATE)
            if (gateHit) {
              context.report({
                loc: comment.loc,
                messageId: 'gateDisabled',
                data: { target: gateHit[0] },
              })
              continue
            }
            const directive = text.match(/eslint-disable(?:-(?:next-)?line)?/)
            if (!directive) continue
            // A bare disable names no rule and therefore silences the gate too.
            const after = text.slice(directive.index + directive[0].length).trim()
            if (after === '' || after.startsWith('*/') || after.startsWith('--')) {
              context.report({ loc: comment.loc, messageId: 'bareDisable' })
            }
          }
        },
      }
    },
  },
}
