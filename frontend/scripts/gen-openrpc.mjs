// Generates the OpenRPC surface manifest from the contract directory.
// The transport registration test is the authority for the method set; this
// script keeps the manifest's file references deterministic and never copies
// schema bodies into the manifest.

import { readdir, readFile, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = resolve(fileURLToPath(new URL('.', import.meta.url)))
const contractsDir = resolve(here, '../../contracts')
const manifestPath = resolve(contractsDir, 'openrpc.json')
const baseURL = 'https://nocx.local/contracts/'

const resultAliases = new Map([
  ['connections.test', 'connections.probe.schema.json'],
  ['uistate.get', 'uistate.schema.json'],
  ['uistate.set', 'uistate.schema.json'],
  // The window half (ADR-0086) shares one result shape between nothing else:
  // only the get answers with it, and observe is a notification.
  ['uistate.window.get', 'uistate.window.schema.json'],
  ['agent.calibration.answer', 'agent.calibration.schema.json'],
  // The three writes answer with the state they produced, like the calibration
  // above: a surface that had to ask again would draw a rule one round trip
  // behind the person's own edit (nocx-y6w66).
  ['agent.rules.set', 'agent.rules.schema.json'],
  ['agent.rules.setEnabled', 'agent.rules.schema.json'],
  ['agent.rules.delete', 'agent.rules.schema.json'],
])

function ref(file) {
  return { $ref: `${baseURL}${file}` }
}

function methodEntry(name, resultFiles, operation, mutating) {
  const resultFile = resultFiles.has(`${name}.schema.json`)
    ? `${name}.schema.json`
    : resultAliases.get(name)
  const entry = {
    name,
    params: [{ name: 'params', required: false, schema: ref(`${name}.params.schema.json`) }],
    errors: [
      {
        code: -32601,
        message: 'Method not found',
        'x-nocx-errorSchema': ref('rpc.error.schema.json'),
      },
      {
        code: -32602,
        message: 'Invalid params',
        'x-nocx-errorSchema': ref('rpc.error.schema.json'),
      },
      {
        code: -32603,
        message: 'Internal error',
        'x-nocx-errorSchema': ref('rpc.error.schema.json'),
      },
      {
        code: -32005,
        message: 'This call did not start, or its work reached its declared deadline',
        'x-nocx-errorSchema': ref('operation.expired.schema.json'),
      },
    ],
    'x-nocx-agent-disposition': 'operation-owned',
  }
  if (mutating) {
    entry.errors.push({
      code: -32005,
      message: 'This mutation already ran',
      'x-nocx-errorSchema': ref('mutation.replayed.schema.json'),
    })
  }
  // A paged stored-rows read may be answered at once with a retry hint rather
  // than queued behind the connection's four response slots (ADR-y45sp41c). It is
  // an internal answer: the renderer retries, and the person sees nothing.
  if (name === 'open') {
    entry.errors.push({
      code: -32015,
      message: 'The local shell should run this SSH command',
      'x-nocx-errorSchema': ref('open.typedPlain.schema.json'),
    })
    entry.errors.push({
      code: -32016,
      message: 'The host could not be reached on the local network',
      'x-nocx-errorSchema': ref('open.localNetwork.schema.json'),
    })
  }
  if (name === 'ledger.artifact') {
    entry.errors.push({
      code: -32014,
      message: 'The stored rows are busy; retry',
      'x-nocx-errorSchema': ref('row.readDeferred.schema.json'),
    })
  }
  if (name === 'lifecycle.submitAttempt') {
    entry.errors.push({
      code: -32017,
      message: 'The remote sudo launch is unavailable',
      'x-nocx-errorSchema': ref('rpc.error.schema.json'),
    })
  }
  // The declaration is attached in full, not by reference, because the
  // manifest is the one method-level index: a reader asking what a method's
  // lifetime is must not have to join two files, and a test compares the
  // complete metadata rather than only the ids (ADR-8eej3e66 §1).
  entry['x-nocx-operation'] = operation
  if (resultFile) {
    entry.result = { name: `${name}Result`, schema: ref(resultFile) }
  } else {
    // A method without a result schema is explicit in the manifest rather
    // than receiving an invented response shape. The transport registration
    // gate separately enforces that every registered method has this entry.
    entry['x-nocx-noResultSchema'] = true
  }
  return entry
}

async function build() {
  const names = (await readdir(contractsDir)).sort()
  const catalogue = JSON.parse(await readFile(resolve(contractsDir, 'operations.json'), 'utf8'))
  const operations = new Map(
    catalogue.operations.filter((op) => op.kind === 'method').map((op) => [op.id, op]),
  )
  // A MUTATION MAY BE REFUSED AS A REPLAY (ADR-8eej3e66 §4). The refusal is
  // produced by dispatch, before any handler runs, and only for a method the
  // catalogue says may have changed something by its deadline: that is the
  // class of call that carries an identity, so it is the class that can name
  // this error. Its data shape is its own schema, like the saturation refusal.
  const mutating = new Set(
    catalogue.operations
      .filter((op) => op.kind === 'method' && op.expired === 'outcome-unknown')
      .map((op) => op.id),
  )
  const params = names.filter((name) => name.endsWith('.params.schema.json'))
  const results = names.filter(
    (name) =>
      name.endsWith('.schema.json') &&
      !name.endsWith('.params.schema.json') &&
      name !== 'rpc.error.schema.json' &&
      // The operation catalogue is a manifest of declarations, not a JSON-RPC
      // result. It is produced by internal/operation/catalog's Go generator;
      // passing it through the result-type generator would produce a second,
      // meaningless `operations.ts`.
      name !== 'operations.schema.json',
  )
  const resultFiles = new Set(results)
  const schemaMethods = new Set(params.map((file) => file.replace(/\.params\.schema\.json$/, '')))
  for (const id of schemaMethods) {
    if (!operations.has(id)) {
      throw new Error(`${id}: params schema has no operation declaration`)
    }
  }
  for (const id of operations.keys()) {
    if (!schemaMethods.has(id)) {
      throw new Error(`${id}: operation declaration has no params schema`)
    }
  }
  return {
    openrpc: '1.3.2',
    info: {
      title: 'nocx control plane',
      version: '0.1.0',
      description:
        'The JSON-RPC control-plane contract. Binary session data is outside this manifest.',
    },
    methods: params.map((file) => {
      const name = file.replace(/\.params\.schema\.json$/, '')
      return methodEntry(name, resultFiles, operations.get(name), mutating.has(name))
    }),
    'x-nocx-schemaRefs': results.map(ref),
  }
}

const generated = `${JSON.stringify(await build(), null, 2)}\n`
if (process.argv.includes('--check')) {
  const current = await readFile(manifestPath, 'utf8').catch(() => null)
  if (current !== generated) {
    console.error('stale: contracts/openrpc.json does not match contracts/*.schema.json')
    process.exit(1)
  }
} else {
  await writeFile(manifestPath, generated)
  console.log('contracts/openrpc.json')
}
