import assert from 'node:assert/strict'
import { Buffer } from 'node:buffer'
import { performance } from 'node:perf_hooks'
import timers, { setImmediate } from 'node:timers/promises'
import test from 'node:test'
import { waitForPagesArtifact } from './probe.mjs'

const { Response } = globalThis
const artifactId = '15657341896'
const scope = Buffer.from(JSON.stringify({ scp: 'Other Actions.Results:run-backend:job-backend' }))
const runtimeToken = `header.${scope.toString('base64url')}.signature`
const env = {
  ACTIONS_RESULTS_URL: 'https://results.example.test/path',
  ACTIONS_RUNTIME_TOKEN: runtimeToken,
  GITHUB_RUN_ID: '46974824471',
  PAGES_ARTIFACT_ID: artifactId,
}

function fixture(respond, environment = env) {
  const requests = []
  const logs = []
  const result = waitForPagesArtifact({
    env: environment,
    log: (line) => logs.push(line),
    fetch: async (url, options) => {
      requests.push({ url: String(url), ...options })
      return respond(requests.length, options.signal)
    },
  })
  return { result, requests, logs }
}

test('repeats an empty same-job ListArtifacts lookup and accepts the uploaded ID', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { result, requests, logs } = fixture((attempt) =>
    Response.json(
      attempt === 1 ? {} : { artifacts: [{ name: 'github-pages', databaseId: artifactId }] },
    ),
  )
  await setImmediate()
  assert.equal(requests.length, 1)
  t.mock.timers.tick(2000)
  await result
  assert.equal(requests.length, 2)
  for (const request of requests) {
    assert.equal(
      request.url,
      'https://results.example.test/twirp/github.actions.results.api.v1.ArtifactService/ListArtifacts',
    )
    assert.equal(request.method, 'POST')
    assert.equal(request.headers.authorization, `Bearer ${runtimeToken}`)
    assert.equal(request.headers['content-type'], 'application/json')
    assert.equal(request.redirect, 'error')
    assert.deepEqual(JSON.parse(request.body), {
      workflow_run_backend_id: 'run-backend',
      workflow_job_run_backend_id: 'job-backend',
    })
  }
  const attempts = logs.filter((line) => line.includes('lookup_at='))
  assert.equal(attempts.length, 2)
  for (const line of attempts) {
    assert.match(line, /run_id=46974824471 upload_artifact_id=15657341896/)
    assert.match(line, /lookup_at=\d{4}-\d{2}-\d{2}T\S+Z/)
  }
  assert.match(logs.join('\n'), /result=empty[\s\S]+result=match found_artifact_id=15657341896/)
})

test('accepts an immediately visible artifact on the first lookup', async () => {
  const { result, requests } = fixture(() =>
    Response.json({ artifacts: [{ name: 'github-pages', database_id: artifactId }] }),
  )
  await result
  assert.equal(requests.length, 1)
})

test('rejects a wrong ID, an unrelated artifact, or duplicate Pages artifacts without retry', async () => {
  const matching = { name: 'github-pages', databaseId: artifactId }
  for (const [artifacts, error] of [
    [[{ ...matching, databaseId: '15657341897' }], /mismatch.*found_artifact_id=15657341897/],
    [[{ ...matching, name: 'other' }], /mismatch.*found 0 named github-pages/],
    [[matching, matching], /mismatch.*found 2 named github-pages/],
  ]) {
    const { result, requests } = fixture(() => Response.json({ artifacts }))
    await assert.rejects(result, error)
    assert.equal(requests.length, 1)
  }
})

test('rejects HTTP, network, and malformed responses without retrying or exposing credentials', async () => {
  for (const [respond, message] of [
    [() => new Response(runtimeToken, { status: 503 }), /HTTP 503/],
    [
      () => {
        throw new Error(runtimeToken)
      },
      /request failed/,
    ],
    [() => new Response(runtimeToken), /invalid JSON/],
    [() => Response.json({ artifacts: runtimeToken }), /invalid artifact list/],
    [() => Response.json({ message: runtimeToken }), /invalid artifact list/],
    [
      () => Response.json({ artifacts: [{ name: 'github-pages', databaseId: runtimeToken }] }),
      /invalid github-pages artifact ID/,
    ],
  ]) {
    const { result, requests, logs } = fixture(respond)
    await assert.rejects(result, (error) => {
      assert.match(error.message, message)
      assert.ok(!error.message.includes(runtimeToken))
      return true
    })
    assert.equal(requests.length, 1)
    assert.ok(!logs.join('\n').includes(runtimeToken))
  }
})

test('uses a total 60-second deadline across empty lookups and aborts the active request', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { result, requests } = fixture((attempt, signal) => {
    if (attempt === 1) return Response.json({ artifacts: [] })
    return new Promise((resolve, reject) => {
      signal.addEventListener('abort', () => reject(signal.reason), { once: true })
    })
  })
  const rejected = assert.rejects(
    result,
    /run_id=46974824471.*upload_artifact_id=15657341896.*60-second deadline/,
  )
  await setImmediate()
  t.mock.timers.tick(2000)
  await setImmediate()
  assert.equal(requests.length, 2)
  assert.equal(requests[0].signal, requests[1].signal)
  t.mock.timers.tick(57999)
  assert.equal(requests[1].signal.aborted, false)
  t.mock.timers.tick(1)
  await rejected
  assert.equal(requests[1].signal.aborted, true)
  assert.equal(requests.length, 2)
})

test('stops an empty-response wait at the deadline without another lookup', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { result, requests } = fixture(() => Response.json({ artifacts: [] }))
  const rejected = assert.rejects(result, /60-second deadline/)
  await setImmediate()
  t.mock.timers.tick(60000)
  await rejected
  assert.equal(requests.length, 1)
})

test('skips the retry timer when logging an empty response uses the remaining time', async (t) => {
  let now = 0
  t.mock.method(performance, 'now', () => now)
  const wait = t.mock.method(timers, 'setTimeout', async () => {})
  const fetch = t.mock.fn(async () => Response.json({ artifacts: [] }))

  await assert.rejects(
    waitForPagesArtifact({
      env,
      fetch,
      log(line) {
        if (line.includes('result=empty')) now = 60_001
      },
    }),
    /60-second deadline/,
  )
  assert.equal(fetch.mock.callCount(), 1)
  assert.equal(wait.mock.callCount(), 0)
})

test('rejects a missing upload ID before connecting', async () => {
  const { result, requests } = fixture(() => assert.fail('unexpected lookup'), {
    ...env,
    PAGES_ARTIFACT_ID: '',
  })
  await assert.rejects(result, /run_id=46974824471.*upload_artifact_id=invalid/)
  assert.equal(requests.length, 0)
})

test('rejects a missing runner scope without logging the token', async () => {
  const { result, requests, logs } = fixture(() => assert.fail('unexpected lookup'), {
    ...env,
    ACTIONS_RUNTIME_TOKEN: runtimeToken.replace(scope.toString('base64url'), 'bad-scope'),
  })
  await assert.rejects(result, (error) => {
    assert.match(error.message, /no usable Actions.Results scope/)
    assert.ok(!error.message.includes('bad-scope'))
    return true
  })
  assert.deepEqual(logs, [])
  assert.equal(requests.length, 0)
})
