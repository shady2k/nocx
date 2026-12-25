import assert from 'node:assert/strict'
import test from 'node:test'

import { reboundPromptReady, type RebindFrame } from './ssh-foundation-rebind.mts'

const paneId = '018f9c3b-2e52-7000-8000-000000000001'
const previous = { sessionId: 'shell', instanceId: 'backend', sessionEpoch: 3 }
const current = { ...previous, sessionEpoch: 4 }

function opened(open = current, id = paneId): RebindFrame {
  return { method: 'pane.opened', params: { paneId: id, open } }
}

function lifecycle(
  identity = current,
  state: Extract<
    RebindFrame,
    { method: 'lifecycle.changed' }
  >['params']['lifecycle'] = 'prompt_ready',
): RebindFrame {
  return {
    method: 'lifecycle.changed',
    params: { ...identity, lifecycle: state, epoch: 3 },
  }
}

test('a Script replacement must be bound in the active pane before typing', () => {
  const replacement = { ...current, sessionId: 'new-shell' }
  const frames = [opened(previous), lifecycle(previous)]
  const cursor = frames.length
  frames.push(opened(replacement), lifecycle(replacement))
  assert.equal(reboundPromptReady(frames, cursor, paneId, previous.sessionId), false)
  assert.equal(reboundPromptReady(frames, cursor, paneId, null), false)
  assert.equal(reboundPromptReady(frames, cursor, paneId, replacement.sessionId), true)
})

test('a live transport needs a fresh open and its own prompt before typing', () => {
  const frames = [opened(previous), lifecycle(previous)]
  const cursor = frames.length
  const ready = () => reboundPromptReady(frames, cursor, paneId)

  // The caller has already observed connected and the session in sessions.live.
  assert.equal(ready(), false, 'the previous binding was already ready')
  frames.push(lifecycle(), opened(current, 'another-pane'), lifecycle())
  assert.equal(ready(), false, 'a prompt alone and an open for another pane are insufficient')
  frames.push(opened())
  assert.equal(ready(), false, 'the matching prompt must follow the fresh open')
  frames.push(
    lifecycle(previous),
    lifecycle({ ...current, instanceId: 'other-backend' }),
    lifecycle({ ...current, sessionId: 'other-shell' }),
    lifecycle(current, 'running'),
  )
  assert.equal(ready(), false, 'all three identity fields and prompt_ready must match')
  frames.push(lifecycle())
  assert.equal(ready(), true, 'the prompt may keep its previous lifecycle-domain epoch')

  const replacement = { ...current, sessionId: 'replacement', sessionEpoch: 5 }
  frames.push(opened(replacement), lifecycle())
  assert.equal(ready(), false, 'a newer open supersedes an earlier ready binding')
  frames.push(lifecycle(replacement))
  assert.equal(ready(), true)
})
