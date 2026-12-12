// Generates the renderer's wire types from result contracts named by the
// OpenRPC surface manifest in contracts/openrpc.json, plus the request
// contracts listed in REQUEST_SCHEMAS.
//
// Params contracts are otherwise the Go transport agreement tests' input: the
// renderer names its params in a typed request of its own, and only result
// types are generated. An exception is declared below rather than derived,
// because its reason is a renderer that needs one request shape — a shared
// enum whose two members are the whole of a behaviour difference.
//
// The output is committed so a build never depends on a generator being installed,
// and `--check` is what stops the committed result copy drifting from its schema.
//
// Why generated rather than hand-written: `vault.status` shipped without
// `defaultProvider` while the renderer's hand-written interface declared it and
// read it on every render. A hand-written type can want a field the wire does
// not carry. A generated one cannot.

import { readFile, writeFile, mkdir } from 'node:fs/promises'
import { basename, dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { compile, compileFromFile } from 'json-schema-to-typescript'

const here = dirname(fileURLToPath(import.meta.url))
const contractsDir = resolve(here, '../../contracts')
const outDir = resolve(here, '../src/generated')
const prettierConfig = resolve(here, '../../.prettierrc.json')

const BANNER = `/**
 * GENERATED FILE — do not edit.
 *
 * Source: contracts/%SCHEMA%
 * Regenerate: cd frontend && npm run contracts
 *
 * Editing this file is editing the wrong end of the contract. If the renderer
 * needs a field the wire does not carry, the schema is what has to change, and
 * then the Go transport has to satisfy it.
 */`

/**
 * Request contracts the renderer imports as types, one schema per line with the
 * client that needs it. `files.download.params` carries the surface enum
 * (`browser`/`native`) that decides who reports the save, and restating that
 * union in TypeScript would be a second copy of a wire value.
 */
const REQUEST_SCHEMAS = [
  'files.download.params.schema.json',
  'session.sudoPasswordResolved.params.schema.json',
  'vault.createSecret.params.schema.json',
]

function outputName(schemaFile) {
  return schemaFile.replace(/\.schema\.json$/, '.ts')
}

// The Davish bridge is a frozen socket contract, outside the JSON-RPC manifest.
async function panelFileMutationTypes(style) {
  const schemaFile = 'serverpanel/bridge.schema.json'
  const { $defs } = JSON.parse(await readFile(resolve(contractsDir, schemaFile), 'utf8'))
  const { fileRequest, fileReply, filePathArgument, absolutePath, requestID } = $defs
  const shapes = { filePathArgument, absolutePath, requestID }
  const frames = []
  for (const [op, name] of [
    ['file.mkdir', 'PanelFileMkdir'],
    ['file.rename', 'PanelFileRename'],
  ]) {
    for (const [frame, suffix] of [
      [fileRequest, 'Request'],
      [fileReply, 'Reply'],
    ]) {
      const rule = frame.allOf.find((item) => item.if.properties.op.enum.includes(op))
      const title = name + suffix
      shapes[title] = {
        type: frame.type,
        additionalProperties: frame.additionalProperties,
        required: frame.required,
        properties: { ...frame.properties, op: { const: op }, ...rule.then.properties },
      }
      frames.push({ $ref: `#/$defs/${title}` })
    }
  }
  return compile(
    { title: 'PanelFileMutationFrame', $defs: shapes, oneOf: frames },
    'PanelFileMutationFrame',
    { bannerComment: BANNER.replace('%SCHEMA%', schemaFile), additionalProperties: false, style },
  )
}

async function main() {
  const check = process.argv.includes('--check')
  const manifest = JSON.parse(await readFile(resolve(contractsDir, 'openrpc.json'), 'utf8'))
  // The formatter's settings are READ rather than restated. They used to be
  // three of the six fields, copied inline, and json-schema-to-typescript
  // bundles a prettier whose defaults differ from ours for the other three —
  // so the first schema whose output wrapped over several lines produced a
  // file this generator wrote and `prettier --check` rejected, with no way to
  // satisfy both. One statement of the style, and the two gates cannot
  // disagree.
  const style = JSON.parse(await readFile(prettierConfig, 'utf8'))
  const entries = (manifest['x-nocx-schemaRefs'] ?? [])
    .map((schema) => basename(new URL(schema.$ref).pathname))
    .filter((f) => f.endsWith('.schema.json') && !f.endsWith('.params.schema.json'))

  if (entries.length === 0) {
    console.error('no *.schema.json under contracts/')
    process.exit(1)
  }

  entries.push(...REQUEST_SCHEMAS)
  entries.sort()

  await mkdir(outDir, { recursive: true })
  let stale = false

  async function emit(targetName, generated) {
    const target = join(outDir, targetName)
    if (check) {
      const current = await readFile(target, 'utf8').catch(() => null)
      if (current !== generated) {
        console.error(`stale: ${targetName} does not match its contract`)
        stale = true
      }
      return
    }

    await writeFile(target, generated)
    console.log(`src/generated/${targetName}`)
  }

  for (const schemaFile of entries) {
    const generated = await compileFromFile(join(contractsDir, schemaFile), {
      bannerComment: BANNER.replace('%SCHEMA%', schemaFile),
      additionalProperties: false,
      style,
    })
    await emit(outputName(schemaFile), generated)
  }
  await emit('serverpanel.file-mutations.ts', await panelFileMutationTypes(style))

  if (stale) {
    console.error('\nRun `npm run contracts` and commit the result.')
    process.exit(1)
  }
}

await main()
