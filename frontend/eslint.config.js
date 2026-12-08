// ESLint flat config — the frontend's golangci-lint (AGENTS.md: Go and
// TypeScript are held to the same bar). Type-checked rules are on: without the
// type information most of what golangci-lint catches on the Go side has no
// TypeScript equivalent. Formatting is prettier's job — eslint-config-prettier
// switches off every stylistic rule that would fight it.
import js from '@eslint/js'
import tseslint from 'typescript-eslint'
import prettier from 'eslint-config-prettier'
import solid from 'eslint-plugin-solid'
import globals from 'globals'
import { readFileSync, existsSync } from 'node:fs'
import { relative, resolve, basename } from 'node:path'
import { createHash } from 'node:crypto'
import { scanKitIdentities } from './lint-fixtures/scan-kit-identities.mjs'
import { connectionOwnerRules } from './lint-fixtures/connection-owners.mjs'
import { panePageRules } from './lint-fixtures/pane-page-rules.mjs'

// ─── Baseline loader (ADR-0014 §"The guard") ───────────────────────────────────────
// Per-violation baseline: each raw-control violation still present in application
// surfaces is enumerated by {file, id} where id is a hash of the node's source text.
// Stale baseline entries (violation no longer present) are harmless; only growth
// (a violation without a matching baseline entry) is an error.
const CONFIG_DIR = import.meta.dirname
const PROJECT_ROOT = resolve(CONFIG_DIR, '..')
const BASELINE_PATH = resolve(CONFIG_DIR, 'lint-fixtures/raw-controls-baseline.json')
const COLOR_BASELINE_PATH = resolve(CONFIG_DIR, 'lint-fixtures/color-literals-baseline.json')
/** Map of "${relativePath}:${hashId}" → entry for fast lookup. */
function loadBaseline() {
  try {
    if (!existsSync(BASELINE_PATH)) return new Map()
    const raw = JSON.parse(readFileSync(BASELINE_PATH, 'utf-8'))
    const map = new Map()
    for (const v of raw.violations || []) {
      map.set(`${v.file}:${v.id}`, v)
    }
    return map
  } catch {
    return new Map()
  }
}
function loadColorBaseline() {
  const map = new Map()
  try {
    const data = JSON.parse(readFileSync(COLOR_BASELINE_PATH, 'utf8'))
    for (const v of data.violations) {
      map.set(`${v.file}:${v.id}`, v)
    }
  } catch {
    // No baseline yet — every violation is an error
  }
  return map
}

// Cache the baseline once; reloaded only on restart. Regeneration is a deliberate
// script, not a side effect of lint.
const baseline = loadBaseline()
const colorBaseline = loadColorBaseline()
/**
 * Declared feature components — owned code that legitimately carries a role a kit
 * primitive also provides. Today that is only Tab with `role=tab` (nocx-olav).
 *
 * A register of deliberate exceptions, not a baseline: it does not have to shrink, but
 * every entry states the composite contract it owns, so adding one is a reviewable act
 * rather than a number going up.
 *
 * @type {Array<{ file: string, identity: string, roles: string[], contract: string }>}
 */
const FEATURE_COMPONENTS_PATH = resolve(CONFIG_DIR, 'src/ui/feature-components.json')
let featureComponents = []
try {
  featureComponents = JSON.parse(readFileSync(FEATURE_COMPONENTS_PATH, 'utf-8'))
} catch {
  // Absent file means no exceptions, which is the safe default.
  featureComponents = []
}

// ─── Inline-markup guard: class ownership ───────────────────────────────────────────
// Derived by AST from static class=/className=/classList= on JSX elements in each
// ui/*.tsx file. See scan-kit-identities.mjs for the full derivation logic.
const UI_DIR = resolve(PROJECT_ROOT, 'frontend/src/ui')
const { byClass: classOwnership } = scanKitIdentities(UI_DIR)

const INLINE_MARKUP_BASELINE_PATH = resolve(CONFIG_DIR, 'lint-fixtures/inline-markup-baseline.json')

function loadInlineMarkupBaseline() {
  const map = new Map()
  try {
    const data = JSON.parse(readFileSync(INLINE_MARKUP_BASELINE_PATH, 'utf8'))
    for (const v of data.violations) {
      map.set(`${v.file}:${v.id}`, v)
    }
  } catch {
    // No baseline yet — every violation is an error
  }
  return map
}

const inlineMarkupBaseline = loadInlineMarkupBaseline()

// ─── Path-based exemption patterns (ADR-0014, ADR-0012) ────────────────────────────
// Two different reasons a file is exempt, and they do not exempt the same thing.
//
// The kit and the tests are exempt from everything: the kit is where native controls
// legitimately live, and a test builds whatever it is testing.
//
// The FRAMEWORK-NEUTRAL files are ADR-0012's "deliberately still imperative" set:
// terminal-owned code kept free of Solid for AD-6. That is a statement about the
// framework, never about the kit's vocabulary — but the exemption was once read that
// way, and a raw ⋮ button, a hand-rolled chip family and an emoji folder accumulated
// under it with every gate green (nocx-9bpeq). So these files are exempt only from
// the innerHTML check, because the frozen block is serialised HTML by design, and
// they are NOT exempt from building raw controls.
const KIT_AND_TEST_PATTERNS = [
  (rel) => rel.includes('/src/ui/'),
  (rel) => /\.(test|spec)\.(ts|tsx)$/.test(rel),
  (rel) => rel.includes('/test-support/'),
]

const FRAMEWORK_NEUTRAL_PATTERNS = [
  (rel) => rel.endsWith('/src/tabs.ts'),
  (rel) => rel.endsWith('/src/tab-content.ts'),
  (rel) => rel.endsWith('/src/terminal-content.ts'),
  (rel) => rel.includes('/src/renderers/'),
  (rel) => rel.includes('/src/scrollback/'),
  (rel) => rel.endsWith('/src/editor.ts'),
  (rel) => rel.endsWith('/src/gutter.ts'),
  (rel) => /\/src\/input-[\w-]+\.ts$/.test(rel),
  (rel) => rel.endsWith('/src/dispatcher.ts'),
  (rel) => rel.endsWith('/src/command-ledger.ts'),
  (rel) => rel.endsWith('/src/clipboard.ts'),
  (rel) => rel.endsWith('/src/frame.ts'),
  (rel) => rel.endsWith('/src/submit.ts'),
  (rel) => rel.endsWith('/src/ipc.ts'),
]

const EXEMPT_PATTERNS = [...KIT_AND_TEST_PATTERNS, ...FRAMEWORK_NEUTRAL_PATTERNS]

function isExempt(relPath) {
  return EXEMPT_PATTERNS.some((p) => p(relPath))
}

function isKitOrTest(relPath) {
  return KIT_AND_TEST_PATTERNS.some((p) => p(relPath))
}

function isFrameworkNeutral(relPath) {
  return FRAMEWORK_NEUTRAL_PATTERNS.some((p) => p(relPath))
}

function hashNode(sourceCode, node) {
  const text = sourceCode.getText(node)
  return createHash('sha256').update(text).digest('hex').slice(0, 12)
}

// ─── Custom rule: nocx/no-raw-controls ─────────────────────────────────────────────
// Rejects raw interactive elements and innerHTML in application surfaces.
// See ADR-0014 §"The guard" and brief nocx-vxqj.6.
const nocxPlugin = {
  rules: {
    'no-raw-controls': {
      meta: {
        type: 'suggestion',
        docs: {
          description:
            'Reject raw interactive elements (button, select, textarea, input) and innerHTML in application surfaces. Use kit components from ui/ instead (ADR-0014).',
        },
        messages: {
          rawControl: "Use a kit component from 'ui/' instead of raw <{{tag}}>. See ADR-0014.",
          rawInput:
            'Use a kit component from \'ui/\' instead of raw <input type="{{type}}">. See ADR-0014.',
          innerHTML:
            'Use a kit component instead of innerHTML assignment. Icons are components, not markup. See ADR-0014.',
          rawCreateElement:
            "document.createElement('{{tag}}') builds a raw control. Use the kit's emitter from 'ui/' (createButton, createIconButton) — the imperative exemption is about Solid, not about the kit. See ADR-0014, nocx-9bpeq.",
        },
      },
      create(context) {
        const filename = context.filename ?? ''
        const rel = relative(PROJECT_ROOT, filename)

        if (isKitOrTest(rel)) return {}
        const frameworkNeutral = isFrameworkNeutral(rel)

        const sourceCode = context.sourceCode

        // Raw HTML tags that must use kit components
        const RAW_TAGS = new Set(['button', 'select', 'textarea'])

        // Input types that must use kit components. 'file' joined the list with
        // nocx-dcsx: its absence is how two raw file inputs sat in Export at a zero
        // baseline — the rule forbade the honest version and not the one that shipped.
        const RAW_INPUT_TYPES = new Set(['checkbox', 'radio', 'text', 'password', 'search', 'file'])

        function isBaselined(id) {
          // NOCX_BASELINE_UPDATE bypasses the baseline so the generator sees
          // every violation and can produce a complete baseline file.
          if (globalThis.process.env.NOCX_BASELINE_UPDATE) return false
          return baseline.has(`${rel}:${id}`)
        }

        function checkJSX(node) {
          const tagName = node.name.type === 'JSXIdentifier' ? node.name.name : null
          if (!tagName) return

          if (RAW_TAGS.has(tagName)) {
            const id = hashNode(sourceCode, node)
            if (!isBaselined(id)) {
              context.report({
                node,
                messageId: 'rawControl',
                data: { tag: tagName },
              })
            }
            return
          }

          if (tagName === 'input') {
            const typeAttr = node.attributes.find(
              (a) =>
                a.type === 'JSXAttribute' &&
                a.name.type === 'JSXIdentifier' &&
                a.name.name === 'type',
            )
            // No type attribute defaults to "text"
            const typeValue =
              typeAttr && typeAttr.value != null
                ? typeAttr.value.type === 'Literal'
                  ? String(typeAttr.value.value)
                  : typeAttr.value.type === 'StringLiteral'
                    ? typeAttr.value.value
                    : 'text'
                : 'text'

            if (RAW_INPUT_TYPES.has(typeValue)) {
              const id = hashNode(sourceCode, node)
              if (!isBaselined(id)) {
                context.report({
                  node,
                  messageId: 'rawInput',
                  data: { type: typeValue },
                })
              }
            }
          }
        }

        // innerHTML assignment: x.innerHTML = y
        function checkInnerHTML(node) {
          if (
            node.type === 'AssignmentExpression' &&
            node.left.type === 'MemberExpression' &&
            node.left.property.type === 'Identifier' &&
            node.left.property.name === 'innerHTML'
          ) {
            const id = hashNode(sourceCode, node)
            if (!isBaselined(id)) {
              context.report({
                node,
                messageId: 'innerHTML',
              })
            }
          }
        }

        // Imperative raw controls: el = document.createElement('button'). The rule saw
        // JSX only, so every imperative surface could build one (nocx-9bpeq.10). Every
        // `input` counts — its type is set after construction, where the AST cannot
        // follow it.
        const RAW_CREATED = new Set(['button', 'select', 'textarea', 'input'])
        function checkCreateElement(node) {
          const callee = node.callee
          if (callee.type !== 'MemberExpression' || callee.property.type !== 'Identifier') return
          if (callee.property.name !== 'createElement') return
          const arg = node.arguments[0]
          if (!arg || arg.type !== 'Literal' || typeof arg.value !== 'string') return
          const tag = arg.value.toLowerCase()
          if (!RAW_CREATED.has(tag)) return
          const id = hashNode(sourceCode, node)
          if (!isBaselined(id)) {
            context.report({ node, messageId: 'rawCreateElement', data: { tag } })
          }
        }

        return {
          JSXOpeningElement: checkJSX,
          // The frozen block is serialised HTML by design (ADR-0012) — innerHTML stays
          // allowed where that serialiser lives, and nowhere else.
          ...(frameworkNeutral ? {} : { AssignmentExpression: checkInnerHTML }),
          CallExpression: checkCreateElement,
        }
      },
    },
    // ─── nocx/no-role-impersonation ─────────────────────────────────────────
    // ADR-0014's raw-control rule forbids <button>, <select>, <textarea> and
    // <input type=...>. It does not stop a surface hand-rolling the same control out
    // of neutral elements — <div role="button">, <span role="checkbox"> — which
    // satisfies the letter of the guard and defeats it entirely.
    //
    // Only the ARCHITECTURAL half lives here: a role a kit primitive already
    // provides. The behavioural half — "is this element actually interactive" —
    // needs a real focus/activation analysis, which is jsx-a11y's job; a
    // half-written version of it fires on legitimate event delegation and gets
    // disabled, which is worse than not having it.
    //
    // `listbox` and `option` are deliberately absent. A quick-connect row is
    // composite domain semantics and a native <select> does not replace an arbitrary
    // list row; forbidding the role would push the surface toward worse markup.
    'no-role-impersonation': {
      meta: {
        type: 'suggestion',
        docs: {
          description:
            'Reject ARIA roles that duplicate a kit primitive, outside ui/ and the declared feature components.',
        },
        messages: {
          impersonation:
            'role="{{role}}" duplicates a kit primitive. Use the component from \'ui/\', or declare this file in ui/feature-components.json with the composite contract it owns.',
        },
        schema: [],
      },
      create(context) {
        const KIT_ROLES = new Set([
          'button',
          'checkbox',
          'radio',
          'switch',
          'textbox',
          'searchbox',
          'combobox',
        ])
        const filename = context.filename ?? context.getFilename()
        const rel = relative(PROJECT_ROOT, filename).replace(/\\/g, '/')
        // ui/ owns the primitives; terminal-owned files are inside the xterm
        // boundary (AD-6) and are not application UI.
        if (rel.includes('frontend/src/ui/')) return {}
        if (/frontend\/src\/(terminal-content|tabs|renderers\/|scrollback\/)/.test(rel)) return {}
        const base = basename(filename)
        const declared = featureComponents.find((f) => f.file === base)
        const allowed = new Set(declared ? declared.roles : [])

        return {
          JSXAttribute(node) {
            if (node.name?.name !== 'role') return
            const v = node.value
            if (!v || v.type !== 'Literal' || typeof v.value !== 'string') return
            const role = v.value
            if (!KIT_ROLES.has(role) || allowed.has(role)) return
            context.report({ node, messageId: 'impersonation', data: { role } })
          },
        }
      },
    },

    'no-color-literals': {
      meta: {
        type: 'suggestion',
        docs: {
          description:
            'Reject colour literals outside themes/ — use theme tokens instead. See ADR-0013 §4 and ADR-0012.',
        },
        messages: {
          colorLiteral:
            'Colour literal "{{literal}}" found. Use a theme token instead (ADR-0013 §4).',
        },
      },
      create(context) {
        const filename = context.filename ?? ''
        const rel = relative(PROJECT_ROOT, filename)
        const sourceCode = context.sourceCode

        function isBaselined(id) {
          if (globalThis.process.env.NOCX_BASELINE_UPDATE) return false
          return colorBaseline.has(`${rel}:${id}`)
        }

        // CSS colour-function names (all prohibited) — used by checkValue below

        // Named CSS colours (excluding safe ones)
        const NAMED_COLORS = new Set([
          'aliceblue',
          'antiquewhite',
          'aqua',
          'aquamarine',
          'azure',
          'beige',
          'bisque',
          'blanchedalmond',
          'blue',
          'blueviolet',
          'brown',
          'burlywood',
          'cadetblue',
          'chartreuse',
          'chocolate',
          'coral',
          'cornflowerblue',
          'cornsilk',
          'crimson',
          'cyan',
          'darkblue',
          'darkcyan',
          'darkgoldenrod',
          'darkgray',
          'darkgreen',
          'darkgrey',
          'darkkhaki',
          'darkmagenta',
          'darkolivegreen',
          'darkorange',
          'darkorchid',
          'darkred',
          'darksalmon',
          'darkseagreen',
          'darkslateblue',
          'darkslategray',
          'darkslategrey',
          'darkturquoise',
          'darkviolet',
          'deeppink',
          'deepskyblue',
          'dimgray',
          'dimgrey',
          'dodgerblue',
          'firebrick',
          'floralwhite',
          'forestgreen',
          'fuchsia',
          'gainsboro',
          'ghostwhite',
          'gold',
          'goldenrod',
          'gray',
          'green',
          'greenyellow',
          'grey',
          'honeydew',
          'hotpink',
          'indianred',
          'indigo',
          'ivory',
          'khaki',
          'lavender',
          'lavenderblush',
          'lawngreen',
          'lemonchiffon',
          'lightblue',
          'lightcoral',
          'lightcyan',
          'lightgoldenrodyellow',
          'lightgray',
          'lightgreen',
          'lightgrey',
          'lightpink',
          'lightsalmon',
          'lightseagreen',
          'lightskyblue',
          'lightslategray',
          'lightslategrey',
          'lightsteelblue',
          'lightyellow',
          'lime',
          'limegreen',
          'linen',
          'magenta',
          'maroon',
          'mediumaquamarine',
          'mediumblue',
          'mediumorchid',
          'mediumpurple',
          'mediumseagreen',
          'mediumslateblue',
          'mediumspringgreen',
          'mediumturquoise',
          'mediumvioletred',
          'midnightblue',
          'mintcream',
          'mistyrose',
          'moccasin',
          'navajowhite',
          'navy',
          'oldlace',
          'olive',
          'olivedrab',
          'orange',
          'orangered',
          'orchid',
          'palegoldenrod',
          'palegoldenrod',
          'papayawhip',
          'peachpuff',
          'peru',
          'pink',
          'plum',
          'powderblue',
          'purple',
          'rebeccapurple',
          'red',
          'rosybrown',
          'royalblue',
          'saddlebrown',
          'salmon',
          'sandybrown',
          'seagreen',
          'seashell',
          'sienna',
          'silver',
          'skyblue',
          'slateblue',
          'slategray',
          'slategrey',
          'snow',
          'springgreen',
          'steelblue',
          'tan',
          'teal',
          'thistle',
          'tomato',
          'turquoise',
          'violet',
          'wheat',
          'whitesmoke',
          'yellow',
          'yellowgreen',
        ])
        // CSS colour properties to check in style objects
        const COLOR_PROPS = new Set([
          'color',
          'background',
          'background-color',
          'backgroundcolor',
          'border-color',
          'bordercolor',
          'border-top-color',
          'bordertopcolor',
          'border-right-color',
          'borderrightcolor',
          'border-bottom-color',
          'borderbottomcolor',
          'border-left-color',
          'borderleftcolor',
          'outline-color',
          'outlinecolor',
          'fill',
          'stroke',
          'accent-color',
          'accentcolor',
          'caret-color',
          'caretcolor',
        ])

        /** Check a string value for colour literals. Returns array of literal strings. */
        function checkValue(value) {
          const findings = []
          const v = String(value)

          // Hex colours
          const hexRe = /#[0-9a-fA-F]{3,8}(?!\w)/g
          let m
          while ((m = hexRe.exec(v)) !== null) findings.push(m[0])

          // Colour functions
          const fnRe = /\b(rgba?|hsla?|oklch|lab|color)\s*\(/gi
          while ((m = fnRe.exec(v)) !== null) findings.push(m[0].replace(/\(.*/, '()'))

          // Named colours (excluding safe keywords)
          const lower = v.toLowerCase()
          // If the entire value is a safe keyword, skip
          const SAFE_WORDS = new Set(['currentcolor', 'transparent', 'inherit'])
          if (SAFE_WORDS.has(lower)) return findings

          // Check individual words
          const words = lower.split(/[^a-z]/)
          for (const w of words) {
            if (w && w !== 'white' && w !== 'black' && NAMED_COLORS.has(w)) {
              findings.push(w)
            }
          }

          // white/black: only allowed inside color-mix()
          // Simpler check: if value contains 'white' or 'black' NOT inside
          // 'color-mix(', it's a violation
          if (/white/.test(lower) && !/color-mix\(/.test(lower)) {
            findings.push('white')
          }
          if (/black/.test(lower) && !/color-mix\(/.test(lower)) {
            findings.push('black')
          }

          return findings
        }

        return {
          // Check SVG fill/stroke attributes
          JSXAttribute(node) {
            if (node.name.type !== 'JSXIdentifier') return
            const attrName = node.name.name.toLowerCase()
            if (attrName !== 'fill' && attrName !== 'stroke') return

            if (!node.value) return
            // String literal value
            if (node.value.type === 'Literal') {
              const val = String(node.value.value)
              const findings = checkValue(val)
              if (findings.length > 0) {
                const fullText = sourceCode.getText(node)
                const id = createHash('sha256').update(fullText).digest('hex').slice(0, 12)
                if (!isBaselined(id)) {
                  context.report({
                    node,
                    messageId: 'colorLiteral',
                    data: { literal: findings[0] },
                  })
                }
              }
            }
          },

          // Check style={...} object properties
          Property(node) {
            // Only check properties inside style objects in JSX
            const parent = node.parent
            if (!parent || parent.type !== 'ObjectExpression') return
            const grandparent = parent.parent
            if (!grandparent || grandparent.type !== 'JSXExpressionContainer') return
            const greatGP = grandparent.parent
            if (
              !greatGP ||
              greatGP.type !== 'JSXAttribute' ||
              !greatGP.name ||
              greatGP.name.name !== 'style'
            )
              return

            // Get the property name
            let propName = ''
            if (node.key.type === 'Identifier') propName = node.key.name
            else if (node.key.type === 'Literal') propName = String(node.key.value)
            else return

            // Only check colour-related properties
            const lower = propName.toLowerCase().replace(/[_-]/g, '')
            if (!COLOR_PROPS.has(lower)) return

            // Check the value
            if (!node.value) return
            let val = ''
            if (node.value.type === 'Literal') val = String(node.value.value)
            else return // Complex expression — skip

            const findings = checkValue(val)
            if (findings.length > 0) {
              const fullText = sourceCode.getText(node)
              const id = createHash('sha256').update(fullText).digest('hex').slice(0, 12)
              if (!isBaselined(id)) {
                context.report({
                  node,
                  messageId: 'colorLiteral',
                  data: { literal: findings[0] },
                })
              }
            }
          },
        }
      },
    },
    'no-inline-markup': {
      meta: {
        type: 'suggestion',
        docs: {
          description:
            "Reject inline markup that duplicates a kit component's class, and inline style props, in application surfaces. Use components from ui/ instead (ADR-0014).",
        },
        messages: {
          bypassComponent:
            'Use the \'ui/{{component}}\' component instead of duplicating the "{{class}}" class directly in markup. See ADR-0014.',
          inlineStyle:
            'Avoid inline style props in application surfaces. Layout and colour belong in CSS. See ADR-0014.',
        },
      },
      create(context) {
        const filename = context.filename ?? ''
        const rel = relative(PROJECT_ROOT, filename)

        if (isExempt(rel)) return {}

        const sourceCode = context.sourceCode

        function isBaselined(id) {
          if (globalThis.process.env.NOCX_BASELINE_UPDATE) return false
          return inlineMarkupBaseline.has(`${rel}:${id}`)
        }

        /** Extract `ui-*` class names from a class/className attribute value. */
        function extractUIClasses(attr) {
          if (!attr.value) return []

          // String literal: class="ui-page"
          if (attr.value.type === 'Literal' && typeof attr.value.value === 'string') {
            return attr.value.value.split(/\s+/).filter((c) => c.startsWith('ui-'))
          }

          // JSXExpressionContainer
          if (attr.value.type === 'JSXExpressionContainer') {
            const expr = attr.value.expression

            // Template literal: class={`ui-empty-state ${x}`}
            if (expr.type === 'TemplateLiteral') {
              const names = []
              for (const quasi of expr.quasis) {
                const parts = (quasi.value.raw || '').split(/\s+/)
                for (const p of parts) {
                  if (p.startsWith('ui-')) names.push(p)
                }
              }
              return names
            }

            // CallExpression on template literal: class={`ui-empty-state ${x}`.trim()}
            if (
              expr.type === 'CallExpression' &&
              expr.callee.type === 'MemberExpression' &&
              expr.callee.property.type === 'Identifier' &&
              expr.callee.property.name === 'trim'
            ) {
              const inner = expr.callee.object
              if (inner.type === 'TemplateLiteral') {
                const names = []
                for (const quasi of inner.quasis) {
                  const parts = (quasi.value.raw || '').split(/\s+/)
                  for (const p of parts) {
                    if (p.startsWith('ui-')) names.push(p)
                  }
                }
                return names
              }
            }
          }

          return []
        }

        function checkJSX(node) {
          const ownBasename = basename(filename)

          // ── Check 1: class/className duplicating a kit class ──────────────
          for (const attrName of ['class', 'className']) {
            const classAttr = node.attributes.find(
              (a) =>
                a.type === 'JSXAttribute' &&
                a.name.type === 'JSXIdentifier' &&
                a.name.name === attrName,
            )
            if (!classAttr) continue

            const classes = extractUIClasses(classAttr)
            for (const cls of classes) {
              const owners = classOwnership.get(cls)
              if (!owners) continue // not a kit-owned class

              // Owner file may render its own class
              if (owners.has(ownBasename)) continue

              // Files inside ui/ are exempt (composition)
              if (rel.includes('/src/ui/')) continue

              const id = hashNode(sourceCode, classAttr)
              if (!isBaselined(id)) {
                const ownerName = [...owners][0].replace('.tsx', '').replace('.ts', '')
                context.report({
                  node: classAttr,
                  messageId: 'bypassComponent',
                  data: { class: cls, component: ownerName },
                })
                return // one report per element
              }
            }
          }

          // ── Check 2: inline style props ──────────────────────────────────
          const styleAttr = node.attributes.find(
            (a) =>
              a.type === 'JSXAttribute' &&
              a.name.type === 'JSXIdentifier' &&
              a.name.name === 'style',
          )
          if (styleAttr) {
            const id = hashNode(sourceCode, styleAttr)
            if (!isBaselined(id)) {
              context.report({
                node: styleAttr,
                messageId: 'inlineStyle',
              })
            }
          }
        }

        return {
          JSXOpeningElement: checkJSX,
        }
      },
    },
    // ─── nocx/no-custom-duration-formatter ──────────────────────────────────
    // One owner for duration/elapsed formatting: `src/ui/format-time.ts`
    // (ALX-2542). Independent duration formatters accumulated across the
    // frontend (ui/format-time.ts, scrollback/elapsed.ts, recall.ts,
    // api/api-model.ts, plus ConnectionHead's inline `(elapsed / 1000).toFixed(1) s`
    // that printed `Connected · 5230.9 s`). This rule blocks both:
    //   1. Declaring a local duration/elapsed/clock formatter function outside
    //      `src/ui/format-time.ts`.
    //   2. Hand-formatting a duration with `.toFixed(...)` paired with a time
    //      unit in a template literal, `+` concatenation, or `t(...)` call
    //      outside `src/ui/format-time.ts`.
    'no-custom-duration-formatter': {
      meta: {
        type: 'problem',
        docs: {
          description:
            'Disallow custom duration formatters and manual .toFixed(...) time-unit formatting outside src/ui/format-time.ts.',
        },
        messages: {
          duplicateFormatter:
            'Do not define a custom duration formatter "{{name}}". Reuse formatElapsed / formatDuration / formatClock from "ui/format-time".',
          manualToFixed:
            'Do not format durations manually with .toFixed(...) and a time unit. Use formatElapsed / formatDuration / formatExactMs from "ui/format-time".',
        },
        schema: [],
      },
      create(context) {
        const filename = context.filename ?? context.getFilename()
        const rel = relative(PROJECT_ROOT, filename).replace(/\\/g, '/')

        if (rel === 'frontend/src/ui/format-time.ts') return {}
        if (/\.(test|spec)\.(ts|tsx)$/.test(rel)) return {}
        if (rel.includes('/test-support/') || rel.includes('/src/generated/')) return {}

        const FORMATTER_NAME_RE =
          /^format(?:Running)?(?:Duration|Elapsed|Clock|TimeSpan|Millis|Seconds|Ms)(?:[A-Z0-9_].*)?$/
        const TIME_UNIT_PREFIX_RE =
          /^[ \t]*(?:ms|secs?|mins?|hrs?|s|m|h|d|мс|сек|мин|с|ч|д)(?![a-zA-Z0-9_\p{L}])/u
        const I18N_TIME_UNIT_RE =
          /\{(\w+)\}[ \t]*(?:ms|secs?|mins?|hrs?|s|m|h|d|мс|сек|мин|с|ч|д)(?![a-zA-Z0-9_\p{L}])/gu

        const sourceCode = context.sourceCode
        function resolveLocal(node, seen = new Set()) {
          if (node?.type !== 'Identifier') return node
          let scope = sourceCode.getScope(node)
          let variable
          while (scope && !variable) {
            variable = scope.variables.find((v) => v.name === node.name)
            scope = scope.upper
          }
          if (
            !variable ||
            seen.has(variable) ||
            variable.defs.length !== 1 ||
            variable.defs[0].type !== 'Variable' ||
            variable.defs[0].parent.kind !== 'const' ||
            variable.references.some((r) => r.isWrite() && r.identifier !== variable.defs[0].name)
          )
            return null
          seen.add(variable)
          return resolveLocal(variable.defs[0].node.init, seen)
        }

        function resolvesToFixed(node) {
          return containsToFixed(resolveLocal(node))
        }

        function isToFixedCall(node) {
          return (
            node != null &&
            node.type === 'CallExpression' &&
            node.callee?.type === 'MemberExpression' &&
            !node.callee.computed &&
            node.callee.property?.type === 'Identifier' &&
            node.callee.property.name === 'toFixed'
          )
        }

        function containsToFixed(node) {
          if (!node || typeof node !== 'object') return false
          if (isToFixedCall(node)) return true
          switch (node.type) {
            case 'ConditionalExpression':
              return containsToFixed(node.consequent) || containsToFixed(node.alternate)
            case 'LogicalExpression':
              return containsToFixed(node.left) || containsToFixed(node.right)
            case 'TSAsExpression':
            case 'TSSatisfiesExpression':
            case 'TSNonNullExpression':
            case 'ChainExpression':
              return containsToFixed(node.expression)
            case 'ObjectExpression':
              return node.properties.some((p) => p.type === 'Property' && containsToFixed(p.value))
            default:
              return false
          }
        }

        function staticString(node) {
          if (!node) return null
          if (node.type === 'Literal' && typeof node.value === 'string') return node.value
          if (node.type === 'TemplateLiteral' && node.expressions.length === 0) {
            return node.quasis.map((q) => q.value.cooked ?? q.value.raw ?? '').join('')
          }
          return null
        }

        function checkJSXChildren(node) {
          for (let i = 0; i < node.children.length - 1; i++) {
            const child = node.children[i]
            const next = node.children[i + 1]
            const text =
              next.type === 'JSXText'
                ? next.value
                : next.type === 'JSXExpressionContainer'
                  ? staticString(next.expression)
                  : null
            if (
              child.type === 'JSXExpressionContainer' &&
              resolvesToFixed(child.expression) &&
              text !== null &&
              TIME_UNIT_PREFIX_RE.test(text)
            ) {
              context.report({ node: child, messageId: 'manualToFixed' })
            }
          }
        }

        return {
          FunctionDeclaration(node) {
            const name = node.id?.name
            if (name && FORMATTER_NAME_RE.test(name)) {
              context.report({ node, messageId: 'duplicateFormatter', data: { name } })
            }
          },
          VariableDeclarator(node) {
            if (node.id?.type !== 'Identifier') return
            const name = node.id.name
            if (!FORMATTER_NAME_RE.test(name)) return
            const init = node.init
            if (
              init &&
              (init.type === 'ArrowFunctionExpression' || init.type === 'FunctionExpression')
            ) {
              context.report({ node, messageId: 'duplicateFormatter', data: { name } })
            }
          },
          Property(node) {
            if (
              node.method &&
              node.key.type === 'Identifier' &&
              FORMATTER_NAME_RE.test(node.key.name)
            ) {
              context.report({
                node,
                messageId: 'duplicateFormatter',
                data: { name: node.key.name },
              })
            }
          },
          MethodDefinition(node) {
            if (
              !node.computed &&
              node.key.type === 'Identifier' &&
              FORMATTER_NAME_RE.test(node.key.name)
            ) {
              context.report({
                node,
                messageId: 'duplicateFormatter',
                data: { name: node.key.name },
              })
            }
          },
          JSXElement: checkJSXChildren,
          JSXFragment: checkJSXChildren,
          TemplateLiteral(node) {
            for (let i = 0; i < node.expressions.length; i++) {
              const expr = node.expressions[i]
              const nextQuasi = node.quasis[i + 1]
              const tail = nextQuasi?.value?.cooked ?? nextQuasi?.value?.raw ?? ''
              if (resolvesToFixed(expr) && TIME_UNIT_PREFIX_RE.test(tail)) {
                context.report({ node: expr, messageId: 'manualToFixed' })
              }
            }
          },
          BinaryExpression(node) {
            if (node.operator !== '+') return
            const rightStr = staticString(node.right)
            if (
              rightStr !== null &&
              resolvesToFixed(node.left) &&
              TIME_UNIT_PREFIX_RE.test(rightStr)
            ) {
              context.report({ node, messageId: 'manualToFixed' })
            }
          },
          CallExpression(node) {
            const callee = node.callee
            const fnName =
              callee?.type === 'Identifier'
                ? callee.name
                : callee?.type === 'MemberExpression' && !callee.computed
                  ? callee.property?.name
                  : null
            if (fnName !== 't') return
            const names = new Set(
              node.arguments.flatMap((arg) => {
                const s = staticString(arg)
                return s === null ? [] : [...s.matchAll(I18N_TIME_UNIT_RE)].map((match) => match[1])
              }),
            )
            const hasToFixedArg = node.arguments.some((argument) => {
              const arg = resolveLocal(argument)
              return (
                arg?.type === 'ObjectExpression' &&
                arg.properties.some(
                  (p) =>
                    p.type === 'Property' &&
                    !p.computed &&
                    names.has(p.key.name ?? p.key.value) &&
                    resolvesToFixed(p.value),
                )
              )
            })
            if (hasToFixedArg) {
              context.report({ node, messageId: 'manualToFixed' })
            }
          },
        }
      },
    },
    // The renderer's half of the connection-owner record (ADR-ba6xet1b):
    // no decision from an error's text, no connection notification outside
    // src/connection/, no open or reconnect outside it, no loss minted here.
    // lint-fixtures/connection-owners.mjs holds the rules, the tables they
    // read and the shrink-only baseline; the block below wires them.
    ...connectionOwnerRules,
    // The pane-page gate (nocx-e6kmg.2): Page at the root of every pane
    // render branch, no self-made banners, and no inline silencing of the
    // gate. lint-fixtures/pane-page-rules.mjs holds the rules.
    ...panePageRules,
  },
}

// ─── Rule 9 — lifecycle/renderer boundary (ADR-0024 §1, §7) ─────────────────────────
// Terminal output is render-only: no sequence parsed from the byte stream may grant
// input ownership, open or complete an attempt, persist history, activate an
// environment, or enable integration-sensitive rewriting. The rule has to hold in
// the code too, and in both directions:
//
//  - renderers/ parse bytes. They must not import the modules that turn facts into
//    authority (input ownership, the ledger, history persistence) or the lifecycle
//    state the ADR commits us to. `src/lifecycle/` is the home of the two-axis
//    reducer, ExecutionAttempt and the accepted-domain projection (ADR-0024
//    §5, §6, §7). A renderer that imports lifecycle state can hand stream-derived
//    values to an authority surface, which is the exact path this ADR deletes.
//  - lifecycle modules (`src/lifecycle/`, and the ownership/ledger/persistence/
//    environment state) must not import the OSC parsing surface — renderers/,
//    CommandMarker, or the OSC 636 passport parser. A lifecycle module that reads
//    the parser can mint authority out of terminal bytes; it consumes published
//    facts, never the stream.
//
// Expressed with the stock rule, same as Rule 8. Exported separately so the
// negative-fixture test (src/eslint-fixture-gate.test.ts) lints the exact fragment
// production wires in — a weakened rule fails that test even if nothing else does.
export const lifecycleBoundaryBlocks = [
  {
    files: ['src/renderers/**/*.{ts,tsx}'],
    ignores: ['src/renderers/**/*.test.{ts,tsx}'],
    languageOptions: { parser: tseslint.parser },
    rules: {
      'no-restricted-imports': [
        'error',
        {
          patterns: [
            {
              group: ['../input-state*', '../command-ledger*', '../history-client*'],
              message:
                'renderers/ parse bytes and may not import lifecycle, ledger, ownership or persistence state — the stream is render-only, and these modules are where stream-derived facts become authority (ADR-0024 §1). Route through the authenticated published-fact seam.',
            },
            {
              group: ['../lifecycle', '../lifecycle/**'],
              message:
                'renderers/ may not import the lifecycle reducer, ExecutionAttempt or the accepted-domain projection — the two-axis state machine lives in src/lifecycle/ (ADR-0024 §5, §6). Stream-derived values must never reach an authority surface; the lifecycle consumes published facts only.',
            },
          ],
        },
      ],
    },
  },
  {
    files: [
      'src/command-ledger.ts',
      'src/history-client.ts',
      'src/environment-passport.ts',
      'src/lifecycle/**/*.{ts,tsx}',
    ],
    ignores: ['src/lifecycle/**/*.test.{ts,tsx}'],
    languageOptions: { parser: tseslint.parser },
    rules: {
      'no-restricted-imports': [
        'error',
        {
          patterns: [
            {
              group: ['./renderers', './renderers/**', '../renderers', '../renderers/**'],
              message:
                'lifecycle/authority modules consume published facts, never the parsing surface: CommandMarker and the OSC 133 parser are rendering facts, and reading authority out of them is how the stream-derived vulnerability returns (ADR-0024 §1).',
            },
            {
              group: [
                './environment-passport',
                './environment-passport.ts',
                '../environment-passport',
                '../environment-passport.ts',
              ],
              message:
                'lifecycle modules may not import the OSC 636 passport parser/tracker: a passport is tty bytes and cannot activate a domain; the domain stack transitions only on authenticated events (ADR-0024 §2, §6).',
            },
          ],
        },
      ],
    },
  },
]

// ─── ADR-ba6xet1b — the renderer's half of the connection-owner ban ───────────────
// A fact about an SSH connection has one owner: the backend's connection
// manager. The renderer draws its answer and never decides, opens or
// reconnects — and never learns a connection fact by matching an error's text
// (`.githooks/check-connection-owners.mjs` is the Go half of the same record;
// nocx-oalo1.3.5 is this half).
//
// The four rules and the tables they read live in
// lint-fixtures/connection-owners.mjs; this block only wires them, so the
// fixture gate (src/connection-owner-gate.test.ts) can lint the exact same
// object. The exceptions — tests, test-support, the generated contracts tree
// and *-fixtures.ts — are the rule's own scope (isScopedFile), one list in one
// place, not a second glob here that could drift from it.
export const connectionOwnerBlocks = [
  {
    files: ['src/**/*.{ts,tsx}'],
    languageOptions: {
      parser: tseslint.parser,
      // The identity rules ask the checker (ADR-ba6xet1b): the client's member
      // is a symbol, and the subscription's argument is a literal type, which
      // no name can answer. The same three projects the type-checked config
      // above names; the fixture gate replaces this with the program it builds
      // from the fixture text, which is the only way a file that exists
      // nowhere can be type-checked.
      parserOptions: {
        project: ['./tsconfig.json', './tsconfig.test.json', './tsconfig.node.json'],
        tsconfigRootDir: import.meta.dirname,
      },
    },
    plugins: { nocx: nocxPlugin },
    rules: {
      'nocx/no-error-text-match': 'error',
      'nocx/no-connection-subscription': 'error',
      'nocx/no-connection-open': 'error',
      'nocx/no-connection-loss': 'error',
    },
  },
]

// ─── Single owner for duration formatting (ALX-2542) ───────────────────────────────
// Exported separately so `src/eslint-fixture-gate.test.ts` lints the exact
// fragment production wires in — a weakened or dropped rule fails that test.
export const durationFormatterBlocks = [
  {
    files: ['src/**/*.{ts,tsx}'],
    languageOptions: { parser: tseslint.parser },
    plugins: { nocx: nocxPlugin },
    rules: {
      'nocx/no-custom-duration-formatter': 'error',
    },
  },
]

// ─── The pane-page gate (nocx-e6kmg.2, ALX-3232) ──────────────────────────
// Page at the root of every pane render branch, no self-made banners, and no
// inline silencing of the gate. Exported separately so the fixture gate can
// lint the exact fragment production wires in. The root rule asks the checker,
// so the block carries the same three projects the type-checked config above
// names; the fixture gate replaces parserOptions with the program it builds
// from the fixture texts, the only way a file that exists nowhere can be
// type-checked. Tests are out of scope: a test double renders whatever the
// test under it needs, and no pane ships from a test.
export const panePageBlocks = [
  {
    files: ['src/**/*.{ts,tsx}'],
    ignores: [
      '**/*.test.{ts,tsx}',
      '**/*.spec.{ts,tsx}',
      'src/test-support/**',
      'src/generated/**',
    ],
    languageOptions: {
      parser: tseslint.parser,
      parserOptions: {
        project: ['./tsconfig.json', './tsconfig.test.json', './tsconfig.node.json'],
        tsconfigRootDir: import.meta.dirname,
      },
    },
    plugins: { nocx: nocxPlugin },
    rules: {
      'nocx/pane-page-root': 'error',
      'nocx/no-self-made-header': 'error',
      'nocx/no-page-gate-disable': 'error',
    },
  },
]

// ─── Config export ─────────────────────────────────────────────────────────────────
export default tseslint.config(
  // lint-fixtures/ holds the negative fixtures for eslint-plugin-solid and the
  // nocx/no-raw-controls fixture. They are excluded here and linted explicitly
  // by lint-fixtures/gate.sh with --no-ignore, which asserts each required rule fires.
  // eslint-fixtures/ holds the Rule 9 negative fixtures; they are linted explicitly
  // by src/eslint-fixture-gate.test.ts with the shared fragment below.
  // `src/generated/**` is produced by `npm run contracts` from contracts/*.schema.json.
  // Linting it would be linting the generator's output style, and any fix would be
  // overwritten on the next run — the schema is the file to change.
  // `bindings/**` is the same thing one directory over: Wails v3 writes it, where
  // v2 wrote `wailsjs/**`. The old entry is gone because the directory is — the
  // migration deletes it — and the new one is here rather than in a follow-up,
  // because an unignored generated tree does not fail loudly, it fails as ten
  // style errors nobody can fix in a file the generator will overwrite.
  {
    ignores: [
      'dist/**',
      'bindings/**',
      'lint-fixtures/**',
      'eslint-fixtures/**',
      'src/generated/**',
    ],
  },
  js.configs.recommended,
  ...tseslint.configs.recommendedTypeChecked,
  {
    languageOptions: {
      parserOptions: {
        // Every project, because a file in none of them is a file nobody
        // type-checks — and eslint says so, loudly, rather than skipping it.
        // tsconfig.json owns the browser sources, tsconfig.test.json the
        // vitest files (they are the ones allowed Node's typings), and
        // tsconfig.node.json the Vite config.
        project: ['./tsconfig.json', './tsconfig.test.json', './tsconfig.node.json'],
        tsconfigRootDir: import.meta.dirname,
      },
    },
  },
  {
    // Config files are checked by tsconfig.node.json and run in Node, not the
    // browser; they need no type-aware linting of their own.
    files: ['*.config.js', '*.config.ts'],
    extends: [tseslint.configs.disableTypeChecked],
  },
  // Fixture files are outside tsconfig (not in src/) — disable type-checked
  // rules but keep Solid lint rules.
  {
    files: ['lint-fixtures/**'],
    extends: [tseslint.configs.disableTypeChecked],
  },
  // Build scripts run in Node and are outside both tsconfigs, so type-aware
  // rules have no program to consult, and the browser globals the rest of the
  // config assumes are the wrong set for them.
  {
    files: ['scripts/**'],
    extends: [tseslint.configs.disableTypeChecked],
    languageOptions: { globals: globals.node },
  },
  // SolidJS lint rules (ADR-0012 §3). Combined with the recommended base
  // from the plugin into a single files-restricted block so severity and
  // scope cannot drift.
  {
    files: ['**/*.ts', '**/*.tsx', '**/*.jsx'],
    extends: [solid.configs['flat/recommended']],
    rules: {
      'solid/no-destructure': 'error',
      'solid/reactivity': 'error',
      'solid/no-react-deps': 'error',
      'solid/no-react-specific-props': 'error',
      'solid/prefer-for': 'error',
      'solid/prefer-show': 'error',
      'solid/components-return-once': 'error',
    },
  },
  // nocx/no-raw-controls — rejects raw interactive elements and innerHTML in
  // application surfaces (ADR-0014 §"The guard"). Path exemptions and baseline
  // matching are handled inside the rule itself.
  {
    plugins: { nocx: nocxPlugin },
    rules: { 'nocx/no-raw-controls': 'error' },
  },
  // Rule 8 — dependency direction. `ui/` is the vocabulary every surface imports;
  // it must not import back. A primitive that knows about a surface is no longer a
  // primitive, and the cycle is invisible until the day someone tries to reuse it.
  //
  // Expressed with the stock rule rather than a custom one: the constraint is
  // "these paths, from this directory", which no-restricted-imports states exactly,
  // and a hand-written rule here would be code to maintain for nothing.
  {
    files: ['src/ui/**/*.{ts,tsx}'],
    ignores: ['src/ui/**/*.test.{ts,tsx}'],
    rules: {
      'no-restricted-imports': [
        'error',
        {
          patterns: [
            {
              group: ['../*', '../../*'],
              message:
                'ui/ may not import from outside itself: surfaces, features and application state all depend on the kit, and the kit must not depend back. Move the shared thing into ui/, or pass it in as a prop.',
            },
          ],
        },
      ],
    },
  },
  // nocx/no-role-impersonation — closes the hole no-raw-controls leaves: a control
  // hand-rolled out of neutral elements with an ARIA role (design spec §4 rule 10).
  {
    plugins: { nocx: nocxPlugin },
    rules: { 'nocx/no-role-impersonation': 'error' },
  },
  // nocx/no-color-literals — rejects colour literals outside themes/
  // (ADR-0013 §4). Covers JSX style props and SVG attributes in TSX files.
  // CSS files outside themes/ are checked by check-css-colors.mjs.
  {
    plugins: { nocx: nocxPlugin },
    rules: { 'nocx/no-color-literals': 'error' },
  },
  // nocx/no-inline-markup — rejects inline markup that duplicates a kit
  // component's class, and inline style props, in application surfaces
  // (ADR-0014). Class ownership derived from ui/*.tsx at load time.
  {
    plugins: { nocx: nocxPlugin },
    rules: { 'nocx/no-inline-markup': 'error' },
  },
  // Rule 9 — lifecycle/renderer boundary (ADR-0024). Defined above as
  // lifecycleBoundaryBlocks so the fixture gate lints the exact same fragment.
  ...lifecycleBoundaryBlocks,
  // ADR-ba6xet1b — the connection owner's renderer half.
  ...connectionOwnerBlocks,
  // ALX-2542 — single owner for duration formatting (`src/ui/format-time.ts`).
  ...durationFormatterBlocks,
  // nocx-e6kmg.2 — the pane-page gate: Page at the root of every pane render
  // branch, no self-made banners, no inline silencing.
  ...panePageBlocks,
  prettier,
)
