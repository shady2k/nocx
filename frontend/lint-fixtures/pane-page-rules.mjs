/**
 * The mandatory UI Kit lint pass proves pane roots by TypeScript symbol and
 * control flow, reserves banner and rail markup for their owners, and checks
 * rail descriptor inputs. eslint.ui-kit.config.js disables inline config.
 */
import ts from 'typescript'
import { basename, resolve, relative } from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const FRONTEND_DIR = resolve(__dirname, '..')
const SRC_DIR = resolve(FRONTEND_DIR, 'src')
const UI_DIR = resolve(SRC_DIR, 'ui')

export const PAGE_GATE_RULE_IDS = [
  'nocx/pane-page-root',
  'nocx/no-self-made-header',
  'nocx/no-ghost-action-button',
  'nocx/no-page-gate-disable',
  'nocx/activity-rail-data',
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
    if (ts.isVariableDeclaration(decl) && decl.parent.flags & ts.NodeFlags.Const) {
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

// A return or throw ends a path. Unsupported control flow fails closed when
// it can hide a return; a following unconditional return closes a simple if.
function componentRoots(fn) {
  if (!fn?.body) return [null]
  if (!ts.isBlock(fn.body)) return [unwrapTs(fn.body)]
  const roots = []
  function fallsThrough(statement) {
    if (ts.isBlock(statement)) {
      return statement.statements.every(fallsThrough)
    }
    if (ts.isReturnStatement(statement)) {
      roots.push(unwrapTs(statement.expression))
      return false
    }
    if (ts.isThrowStatement(statement)) {
      roots.push(null)
      return false
    }
    if (ts.isIfStatement(statement)) {
      const thenFallsThrough = fallsThrough(statement.thenStatement)
      const elseFallsThrough = !statement.elseStatement || fallsThrough(statement.elseStatement)
      return thenFallsThrough || elseFallsThrough
    }
    if (
      !ts.isVariableStatement(statement) &&
      !ts.isExpressionStatement(statement) &&
      !ts.isFunctionDeclaration(statement) &&
      !ts.isEmptyStatement(statement)
    ) {
      roots.push(null)
      return false
    }
    return true
  }
  if (fallsThrough(fn.body)) roots.push(null)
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
      // A false guard renders an empty branch.
      if (staticBoolean(unwrapTs(node.left)) === true) {
        return reachesPage(node.right, checker, stack, depth)
      }
      return { messageId: 'emptyBranch', data: { at: atOf(node) } }
    }
    if (op === ts.SyntaxKind.BarBarToken || op === ts.SyntaxKind.QuestionQuestionToken) {
      const left = unwrapTs(node.left)
      if (isNothing(left) && (op === ts.SyntaxKind.BarBarToken || staticBoolean(left) !== false)) {
        return reachesPage(node.right, checker, stack, depth)
      }
      return (
        reachesPage(left, checker, stack, depth) ?? reachesPage(node.right, checker, stack, depth)
      )
    }
  }
  if (ts.isCallExpression(node)) {
    const callee = unwrapTs(node.expression)
    if (isSolidExport(checker, callee, 'createComponent')) {
      const target = unwrapTs(node.arguments[0])
      if (!target || !(ts.isIdentifier(target) || ts.isPropertyAccessExpression(target))) {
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
  return {
    messageId: 'unresolvableRoot',
    data: { name: node.getText().slice(0, 40), at: atOf(node) },
  }
}

/** The JSX-carrying props one element call carries, from either a JSX
 *  attribute list or a createComponent props object. Only the shapes control
 *  flow actually reads: fallback and children. */
function propsOf(propsNode) {
  const out = { fallback: [], children: [], when: null, opaque: false }
  if (!propsNode) return out
  if (ts.isJsxAttributes(propsNode)) {
    for (const attr of propsNode.properties) {
      if (!ts.isJsxAttribute(attr) || !ts.isIdentifier(attr.name)) {
        out.opaque = true
        continue
      }
      const value = attr.initializer ? unwrapTs(attr.initializer) : null
      if (attr.name.text === 'fallback' && value) out.fallback.push(value)
      if (attr.name.text === 'children' && value) out.children.push(value)
      if (attr.name.text === 'when' && value) out.when = value
    }
  } else if (ts.isObjectLiteralExpression(propsNode)) {
    for (const prop of propsNode.properties) {
      if (!ts.isPropertyAssignment(prop) || !ts.isIdentifier(prop.name)) {
        out.opaque = true
        continue
      }
      const value = unwrapTs(prop.initializer)
      if (prop.name.text === 'fallback' && value) out.fallback.push(value)
      if (prop.name.text === 'children' && value) out.children.push(value)
      if (prop.name.text === 'when' && value) out.when = value
    }
  } else {
    out.opaque = true
  }
  return out
}

/** JSX children of a <Show>…</Show> element form, as root expressions. */
function jsxChildrenOf(element) {
  const out = []
  for (const child of element.children) {
    if (ts.isJsxText(child) && !child.text.trim()) continue
    const inner = unwrapTs(child)
    if (inner) out.push(inner)
  }
  return out
}

function checkTag(tagNode, elementNode, props, checker, stack, depth) {
  const name = tagNode.getText()
  const symbol = declaredSymbolOf(checker, tagNode)
  if (isSolidExport(checker, tagNode, 'Show')) {
    const when = props?.opaque ? null : staticBoolean(props?.when)
    const children = ts.isJsxElement(elementNode)
      ? jsxChildrenOf(elementNode)
      : (props?.children ?? [])
    const fallback = props?.fallback ?? []
    const branches = [...(when === false ? [] : [children]), ...(when === true ? [] : [fallback])]
    for (const branch of branches) {
      if (props?.opaque || branch.length !== 1) {
        return { messageId: 'emptyBranch', data: { at: atOf(elementNode) } }
      }
      const failure = reachesPage(branch[0], checker, stack, depth)
      if (failure) return failure
    }
    return null
  }

  if (ts.isIdentifier(tagNode) && /^[a-z]/.test(name)) {
    return { messageId: 'rawRoot', data: { tag: name, at: atOf(elementNode) } }
  }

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
      const failure = reachesPage(root, checker, next, 1)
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

function isSolidExport(checker, node, name) {
  if (!node) return false
  const symbol = declaredSymbolOf(checker, node)
  if (symbol?.getName() !== name) return false
  return (symbol.declarations ?? []).some((decl) => {
    const file = resolve(decl.getSourceFile().fileName).replace(/\\/g, '/')
    return /\/node_modules\/solid-js\//.test(file) && (name !== 'render' || file.includes('/web/'))
  })
}

function classType(checker, declaration) {
  const type = checker.getTypeAtLocation(declaration)
  if (!ts.isClassExpression(declaration)) return type
  return type.getConstructSignatures()[0]?.getReturnType() ?? type
}

function extendsClass(checker, declaration, matches) {
  const seen = new Set()
  const pending = [classType(checker, declaration)]
  while (pending.length > 0) {
    const type = pending.pop()
    if (seen.has(type)) continue
    seen.add(type)
    const symbol = type.getSymbol()
    if (symbol && matches(symbol)) return true
    pending.push(...(type.getBaseTypes() ?? []))
  }
  return false
}

function isBasePaneContent(symbol) {
  return (
    symbol.getName() === 'BasePaneContent' &&
    symbol.declarations?.some(
      (decl) => resolve(decl.getSourceFile().fileName) === resolve(SRC_DIR, 'pane-content.ts'),
    )
  )
}

function callToRender(checker, expression, host) {
  return (
    expression &&
    ts.isCallExpression(expression) &&
    isSolidExport(checker, expression.expression, 'render') &&
    expression.arguments.length >= 2 &&
    declaredSymbolOf(checker, unwrapTs(expression.arguments[1])) === host
  )
}

function findIn(node, predicate) {
  return predicate(node) ? node : ts.forEachChild(node, (child) => findIn(child, predicate))
}

/** The host may be read or given to Solid's render. Passing it elsewhere,
 * aliasing it, invoking its methods or assigning its properties would let a
 * separate DOM path install content alongside the checked Page. */
function hostMutation(method, checker, host, roots) {
  return findIn(method.body, (node) => {
    if (!ts.isIdentifier(node) || declaredSymbolOf(checker, node) !== host) return false
    const parent = node.parent
    if (roots.has(parent) && unwrapTs(parent.arguments[1]) === node) return false
    if (
      !(ts.isPropertyAccessExpression(parent) || ts.isElementAccessExpression(parent)) ||
      parent.expression !== node
    )
      return true
    let access = parent
    while (
      (ts.isPropertyAccessExpression(access.parent) ||
        ts.isElementAccessExpression(access.parent)) &&
      access.parent.expression === access
    )
      access = access.parent
    const use = access.parent
    const accessType = checker.getTypeAtLocation(access)
    // DOM object reads could be aliases for the same host or its descendants.
    const primitive = ts.TypeFlags.StringLike | ts.TypeFlags.NumberLike | ts.TypeFlags.BooleanLike
    return (
      !(accessType.flags & primitive) ||
      (ts.isCallExpression(use) && use.expression === access) ||
      (ts.isBinaryExpression(use) &&
        use.left === access &&
        use.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
        use.operatorToken.kind <= ts.SyntaxKind.LastAssignment) ||
      ts.isDeleteExpression(use) ||
      ts.isPostfixUnaryExpression(use) ||
      (ts.isPrefixUnaryExpression(use) &&
        [ts.SyntaxKind.PlusPlusToken, ts.SyntaxKind.MinusMinusToken].includes(use.operator))
    )
  })
}

function methodOf(checker, declaration, name) {
  return classType(checker, declaration)
    .getProperty(name)
    ?.declarations?.find((member) => ts.isMethodDeclaration(member) && member.body)
}

const PAGE_ROOT_MESSAGES = {
  noProgram:
    'lint run carries no TypeScript program — the pane-page contract cannot be checked without type information, so this is a failure, not a pass',
  hostMutation:
    'renderContent must give the host to Solid render without modifying or handing off its DOM{{at}}',
  mountOutsideSeam: 'a pane must mount its Solid root through SolidPaneContent.renderContent{{at}}',
  renderContentOutsideSeam:
    'renderContent outside SolidPaneContent must not mount a Solid root{{at}}',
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

function hasBannerRole(expression, checker) {
  const value = unwrapTs(expression)
  if (!value) return false
  if (ts.isStringLiteralLike(value)) return value.text.split(/\s+/).includes('banner')
  if (ts.isConditionalExpression(value)) {
    return hasBannerRole(value.whenTrue, checker) || hasBannerRole(value.whenFalse, checker)
  }
  const type = checker.getTypeAtLocation(value)
  return (type.isUnion() ? type.types : [type]).some(
    (choice) => choice.isStringLiteral() && choice.value.split(/\s+/).includes('banner'),
  )
}

const HEADER_MESSAGES = {
  selfMadeHeader:
    'a <header> banner in an application surface hand-rolls page chrome — the banner belongs to Page from ui/page.tsx (section headings such as <h2> stay allowed)',
  bannerRole:
    'role="banner" in an application surface impersonates the page banner Page owns — use Page from ui/page.tsx',
}

const ACTION_MESSAGES = {
  ghostAction:
    'a <Button variant="ghost"> in an action slot ({{slot}}) reads as a list row, not as a button — an action uses variant="default"; the kit reserves ghost for navigation and list rows',
}

// The kit components whose `action` prop is a slot for real actions, and the
// group that collects peers. A ghost Button in any of them is the ALX-3494
// defect: a transparent Cancel beside the action it competes with.
const ACTION_SLOT_COMPONENTS = new Map([
  ['empty-state.tsx', 'EmptyState.action'],
  ['status-card.tsx', 'StatusCard.action'],
])
const ACTION_GROUP_FILE = 'action-group.tsx'

/** Is this JSX element the kit component declared in `file`, named `name`? */
function isKitComponentSymbol(symbol, file, name) {
  if (!symbol || String(symbol.escapedName) !== name) return false
  for (const decl of symbol.declarations ?? []) {
    if (resolve(decl.getSourceFile().fileName) === resolve(UI_DIR, file)) return true
  }
  return false
}

/** The kit file a symbol was declared in, as a bare file name, or ''. */
function kitFileOf(checker, symbol) {
  for (const decl of symbol?.declarations ?? []) {
    const file = resolve(decl.getSourceFile().fileName)
    if (resolve(file, '..') === resolve(UI_DIR)) return basename(file)
  }
  return ''
}

/** The resolved symbol of a JSX opening/self-closing element's tag, or null. */
function jsxTagSymbol(checker, element) {
  const tag = element.tagName
  if (!tag) return null
  if (ts.isIdentifier(tag)) return declaredSymbolOf(checker, tag)
  // `UIKit.Button` / `<EmptyState …>` after a re-export alias both resolve by
  // the tag's own symbol here.
  if (ts.isPropertyAccessExpression(tag)) return declaredSymbolOf(checker, tag)
  return null
}

/** The literal text of a string-valued JSX attribute, or null when it is not
 *  a literal this rule can read. */
function jsxStringAttribute(attribute) {
  const init = attribute.initializer
  if (!init) return null
  if (ts.isStringLiteral(init)) return init.text
  if (ts.isJsxExpression(init) && init.expression) {
    const expr = unwrapTs(init.expression)
    if (expr && ts.isStringLiteral(expr)) return expr.text
  }
  return null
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

      function checkClass(node) {
        const declaration = toTs(node)
        const mount = declaration.members.find(
          (member) =>
            ts.isMethodDeclaration(member) && member.name.getText() === 'mount' && member.body,
        )
        if (mount && extendsClass(checker, declaration, isBasePaneContent)) {
          const target = mount.parameters[0] && declaredSymbolOf(checker, mount.parameters[0].name)
          const call =
            target &&
            findIn(
              mount.body,
              (child) =>
                callToRender(checker, child, target) ||
                (ts.isCallExpression(child) &&
                  isSolidExport(checker, child.expression, 'createRoot') &&
                  child.arguments.some(
                    (arg) => declaredSymbolOf(checker, unwrapTs(arg)) === target,
                  )),
            )
          if (call)
            context.report({ node, messageId: 'mountOutsideSeam', data: { at: atOf(call) } })
        }
        const method = methodOf(checker, declaration, 'renderContent')
        if (!extendsClass(checker, declaration, isSolidPaneContentSymbol)) {
          // A mount can delegate the host to renderContent without calling Solid directly.
          const call =
            method &&
            findIn(
              method.body,
              (child) =>
                ts.isCallExpression(child) && isSolidExport(checker, child.expression, 'render'),
            )
          if (call)
            context.report({
              node,
              messageId: 'renderContentOutsideSeam',
              data: { at: atOf(call) },
            })
          return
        }
        if (isSolidPaneContentSymbol(classType(checker, declaration).getSymbol())) return

        if (!method) {
          if (!declaration.modifiers?.some((m) => m.kind === ts.SyntaxKind.AbstractKeyword)) {
            context.report({ node, messageId: 'noRenderContent' })
          }
          return
        }

        const host = method.parameters[0] && declaredSymbolOf(checker, method.parameters[0].name)
        const roots = componentRoots(method)
        const calls = new Set(roots.filter((root) => host && callToRender(checker, root, host)))
        const mutation = host && calls.size > 0 && hostMutation(method, checker, host, calls)
        if (mutation) {
          context.report({ node, messageId: 'hostMutation', data: { at: atOf(mutation) } })
          return
        }
        if (roots.length === 0 || roots.some((root) => !calls.has(root))) {
          context.report({ node, messageId: 'noRenderRoot', data: { at: atOf(method) } })
          return
        }

        for (const call of calls) {
          const factory = unwrapTs(call.arguments[0])
          if (!factory || !(ts.isArrowFunction(factory) || ts.isFunctionExpression(factory))) {
            context.report({
              node,
              messageId: 'unresolvableRoot',
              data: { name: 'render(…)', at: atOf(call) },
            })
            continue
          }
          const outputs = componentRoots(factory)
          if (outputs.length === 0) outputs.push(null)
          for (const output of outputs) {
            const failure = reachesPage(output, checker, new Set(), 0)
            if (failure) {
              context.report({ node, messageId: failure.messageId, data: failure.data })
              break
            }
          }
        }
      }

      return { ClassDeclaration: checkClass, ClassExpression: checkClass }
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
      if (rel.startsWith('src/ui/')) return {}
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
          if (!value) return
          const services = context.sourceCode.parserServices
          const attr = services.esTreeNodeToTSNodeMap.get(node)
          if (!hasBannerRole(attr.initializer, services.program.getTypeChecker())) return
          context.report({ node, messageId: 'bannerRole' })
        },
      }
    },
  },

  'no-ghost-action-button': {
    meta: {
      type: 'problem',
      docs: {
        description:
          'Reject <Button variant="ghost"> inside an action slot (EmptyState.action, StatusCard.action, ActionGroup) — ghost is a list row, actions use default (ALX-3494).',
      },
      messages: ACTION_MESSAGES,
      schema: [],
    },
    create(context) {
      const services = context.sourceCode?.parserServices ?? context.parserServices
      if (!services?.program || !services.esTreeNodeToTSNodeMap) return {}
      const checker = services.program.getTypeChecker()
      const toTs = (node) => services.esTreeNodeToTSNodeMap.get(node)

      /** Why this Button sits in an action slot, or null when it does not. */
      function actionSlotOf(button) {
        for (let node = button.parent; node; node = node.parent) {
          if (ts.isJsxAttribute(node) && node.name.getText() === 'action') {
            const attributes = node.parent
            const element = attributes?.parent
            if (!element) continue
            const slot = ACTION_SLOT_COMPONENTS.get(
              // The declaration file is what decides, not the name the import
              // happened to use.
              kitFileOf(checker, jsxTagSymbol(checker, element)),
            )
            if (slot) return slot
          }
          // AN ACTIONGROUP IS A PARENT, NOT AN ANCESTOR OPENING TAG (ALX-3512).
          // Walking up from the Button, the group arrives as a JsxElement whose
          // openingElement is a SIBLING of that element, never an ancestor of it
          // — so the check below, which only ever saw the `<ActionGroup …>`
          // opening element, could not fire for a plain
          // `<ActionGroup><Button variant="ghost" /></ActionGroup>` outside an
          // action slot. The fixture that was supposed to cover it nested the
          // group inside StatusCard.action, where the outer branch caught the
          // violation and hid the hole.
          if (ts.isJsxElement(node)) {
            if (
              isKitComponentSymbol(
                jsxTagSymbol(checker, node.openingElement),
                ACTION_GROUP_FILE,
                'ActionGroup',
              )
            ) {
              return 'ActionGroup'
            }
          }
          if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
            if (
              isKitComponentSymbol(jsxTagSymbol(checker, node), ACTION_GROUP_FILE, 'ActionGroup')
            ) {
              return 'ActionGroup'
            }
          }
        }
        return null
      }

      return {
        JSXOpeningElement(esNode) {
          const node = toTs(esNode)
          if (!isKitComponentSymbol(jsxTagSymbol(checker, node), 'button.tsx', 'Button')) return
          const variant = node.attributes.properties.find(
            (attr) => ts.isJsxAttribute(attr) && attr.name.getText() === 'variant',
          )
          if (!variant || jsxStringAttribute(variant) !== 'ghost') return
          const slot = actionSlotOf(node)
          if (!slot) return
          context.report({ node: esNode, messageId: 'ghostAction', data: { slot } })
        },
      }
    },
  },

  'activity-rail-data': {
    meta: {
      type: 'problem',
      messages: {
        railIcon: 'a rail icon must be a name from the UI Kit glyph catalogue',
        railAttributes: 'rail attributes must use data-* keys and string values',
        railMarkup: 'right rail classes are owned by ActivityRail from src/ui/activity-rail.tsx',
      },
      schema: [],
    },
    create(context) {
      const filename = resolve(context.filename)
      const owner = resolve(UI_DIR, 'activity-rail.tsx')
      if (filename === owner) return {}
      const services = context.sourceCode.parserServices
      const checker = services.program.getTypeChecker()
      const typeMap = services.esTreeNodeToTSNodeMap
      const descriptorTypes = new Set([
        'ActivityRailButton',
        'ActivityRailDot',
        'ActivityRailGroup',
      ])
      const typedDescriptor = (object) => {
        const contextType = checker.getContextualType(object)
        const symbol = contextType?.getSymbol()
        return (
          descriptorTypes.has(symbol?.getName()) &&
          symbol.declarations?.some(
            (declaration) => resolve(declaration.getSourceFile().fileName) === owner,
          )
        )
      }
      return {
        JSXAttribute(node) {
          const name = node.name.name
          if (!['class', 'className', 'classList', 'id'].includes(name)) return
          const attribute = typeMap.get(node)
          if (!attribute.initializer) return
          const reserved =
            name === 'id' ? /\bactivitybar\b/ : /(?:^|\s)activity-bar(?:[-\w]*)(?:\s|$)/
          const match = findIn(
            attribute.initializer,
            (part) => ts.isStringLiteralLike(part) && reserved.test(part.text),
          )
          if (match) context.report({ node, messageId: 'railMarkup' })
        },
        Property(node) {
          const property = typeMap.get(node)
          if (!ts.isPropertyAssignment(property) || !typedDescriptor(property.parent)) return
          const name = property.name.getText().replace(/^['"]|['"]$/g, '')
          const expected = checker.getContextualType(property.initializer)
          const value = unwrapTs(property.initializer)
          if (name === 'icon') {
            const actual = checker.getTypeAtLocation(value)
            if (
              !expected ||
              actual.flags & (ts.TypeFlags.Any | ts.TypeFlags.Unknown) ||
              !checker.isTypeAssignableTo(actual, expected)
            ) {
              context.report({ node, messageId: 'railIcon' })
            }
          }
          if (name === 'data') {
            const actual = checker.getTypeAtLocation(value)
            const invalid = actual.getProperties().some((attribute) => {
              const valueType = checker.getTypeOfSymbolAtLocation(attribute, value)
              return (
                !/^data-[a-z][a-z0-9-]*$/.test(attribute.getName()) ||
                !checker.isTypeAssignableTo(valueType, checker.getStringType())
              )
            })
            if (invalid) context.report({ node, messageId: 'railAttributes' })
          }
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
      const GATE = new RegExp(PAGE_GATE_RULE_IDS.join('|'))
      return {
        Program() {
          for (const comment of context.sourceCode.getAllComments()) {
            const text = comment.value
            if (!/^\s*eslint(?:-disable(?:-(?:next-)?line)?|\s)/.test(text)) continue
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
