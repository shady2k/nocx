import { Buffer } from 'node:buffer'
import console from 'node:console'
import { performance } from 'node:perf_hooks'
import process from 'node:process'
import timers from 'node:timers/promises'
import { URL } from 'node:url'

const artifactName = 'github-pages'
const deadlineMs = 60_000
const intervalMs = 2000
const listPath = '/twirp/github.actions.results.api.v1.ArtifactService/ListArtifacts'

function isId(value) {
  return typeof value === 'string' && /^[1-9]\d*$/.test(value)
}

function backendIds(token) {
  try {
    const payload = JSON.parse(Buffer.from(token.split('.')[1], 'base64url').toString('utf8'))
    const scope = payload.scp.split(' ').find((entry) => entry.startsWith('Actions.Results:'))
    const [, workflowRunBackendId, workflowJobRunBackendId, extra] = scope?.split(':') ?? []
    if (workflowRunBackendId && workflowJobRunBackendId && extra === undefined) {
      // The pinned Twirp client serializes ListArtifacts with useProtoFieldName.
      return {
        workflow_run_backend_id: workflowRunBackendId,
        workflow_job_run_backend_id: workflowJobRunBackendId,
      }
    }
  } catch {
    // JWT contents and parsing errors can contain credentials.
  }
  throw new Error('runner artifact token has no usable Actions.Results scope')
}

async function listArtifacts(fetch, url, options) {
  let response
  try {
    response = await fetch(url, options)
  } catch {
    throw new Error('ListArtifacts request failed')
  }
  if (!response.ok) throw new Error(`ListArtifacts returned HTTP ${response.status}`)

  let payload
  try {
    payload = await response.json()
  } catch {
    throw new Error('ListArtifacts returned invalid JSON')
  }
  // Protobuf JSON may omit an empty repeated field.
  if (payload && typeof payload === 'object' && !Array.isArray(payload)) {
    if (Array.isArray(payload.artifacts)) return payload.artifacts
    if (Object.keys(payload).length === 0) return []
  }
  throw new Error('ListArtifacts returned an invalid artifact list')
}

export async function waitForPagesArtifact({ env, fetch, log }) {
  const { GITHUB_RUN_ID: runId, PAGES_ARTIFACT_ID: uploadId, ACTIONS_RUNTIME_TOKEN: token } = env
  const context = `run_id=${isId(runId) ? runId : 'invalid'} upload_artifact_id=${isId(uploadId) ? uploadId : 'invalid'}`
  const start = performance.now()
  const deadline = start + deadlineMs
  const controller = new globalThis.AbortController()
  const { signal } = controller
  const timeout = globalThis.setTimeout(() => controller.abort(), deadlineMs)

  try {
    if (!isId(runId) || !isId(uploadId)) throw new Error('expected a run ID and upload artifact ID')

    let url
    try {
      url = new URL(listPath, env.ACTIONS_RESULTS_URL)
    } catch {
      throw new Error('runner artifact service URL is missing or invalid')
    }
    if (url.protocol !== 'https:') throw new Error('runner artifact service URL must use HTTPS')

    // deploy-pages v4 calls @actions/artifact 2.1.3 listArtifacts() without
    // findBy. Send the same unfiltered Twirp request with the runner's backend
    // IDs to control the deadline and fail on the first lookup error.
    const options = {
      method: 'POST',
      headers: { authorization: `Bearer ${token}`, 'content-type': 'application/json' },
      body: JSON.stringify(backendIds(token)),
      redirect: 'error',
      signal,
    }

    for (let attempt = 1; !signal.aborted && performance.now() < deadline; attempt++) {
      log(`ListArtifacts ${context} attempt=${attempt} lookup_at=${new Date().toISOString()}`)
      const artifacts = await listArtifacts(fetch, url, options)
      if (signal.aborted || performance.now() >= deadline) break

      const elapsed = Math.round(performance.now() - start)
      if (artifacts.length === 0) {
        log(`ListArtifacts ${context} attempt=${attempt} result=empty elapsed_ms=${elapsed}`)
        const remaining = deadline - performance.now()
        if (remaining <= 0) break
        await timers.setTimeout(Math.min(intervalMs, remaining), undefined, { signal })
        continue
      }

      const pages = artifacts.filter((artifact) => artifact?.name === artifactName)
      if (pages.length !== 1) {
        throw new Error(
          `ListArtifacts mismatch on attempt ${attempt}: found ${pages.length} named ${artifactName} among ${artifacts.length} artifacts`,
        )
      }
      const id = pages[0].databaseId ?? pages[0].database_id
      const foundId = Number.isSafeInteger(id) ? String(id) : id
      if (!isId(foundId))
        throw new Error(
          `ListArtifacts returned an invalid ${artifactName} artifact ID on attempt ${attempt}`,
        )
      if (foundId !== uploadId) {
        throw new Error(
          `ListArtifacts mismatch on attempt ${attempt}: found_artifact_id=${foundId}`,
        )
      }

      log(
        `ListArtifacts ${context} attempt=${attempt} result=match found_artifact_id=${foundId} elapsed_ms=${elapsed}`,
      )
      return
    }
  } catch (error) {
    if (!signal.aborted && performance.now() < deadline)
      throw new Error(`${context} ${error.message}`)
  } finally {
    globalThis.clearTimeout(timeout)
  }
  throw new Error(`${context} ListArtifacts exceeded the 60-second deadline`)
}

if (import.meta.main) {
  try {
    await waitForPagesArtifact({ env: process.env, fetch: globalThis.fetch, log: console.log })
  } catch (error) {
    console.error(error.message)
    process.exitCode = 1
  }
}
