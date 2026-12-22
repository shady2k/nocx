/* global process */
import { randomUUID } from 'node:crypto'
import { readFileSync, renameSync, unlinkSync, writeFileSync } from 'node:fs'

export default function (pi) {
  const configPath = process.env.NOCX_OMP_SESSION_FILE
  let session
  try {
    session = JSON.parse(readFileSync(configPath, 'utf8'))
  } finally {
    unlinkSync(configPath)
    delete process.env.NOCX_OMP_SESSION_FILE
  }

  const allowedPrefix = typeof session.serverPrefix === 'string' ? session.serverPrefix : ''
  const readyFile = typeof session.readyFile === 'string' ? session.readyFile : ''

  async function restrictTools() {
    const allowed = pi
      .getAllTools()
      .map((tool) => tool.name)
      .filter(
        (name) =>
          typeof name === 'string' && allowedPrefix !== '' && name.startsWith(allowedPrefix),
      )
    await pi.setActiveTools(allowed)
    if (readyFile !== '') {
      const tempPath = `${readyFile}.tmp`
      writeFileSync(tempPath, JSON.stringify({ serverPrefix: allowedPrefix, tools: allowed }), {
        mode: 0o600,
      })
      renameSync(tempPath, readyFile)
    }
  }

  pi.on('session_start', async () => {
    await restrictTools()
  })

  pi.on('before_agent_start', async (event) => {
    await restrictTools()
    const extra = readFileSync(session.promptFile, 'utf8')
    const base = Array.isArray(event.systemPrompt)
      ? event.systemPrompt
      : typeof event.systemPrompt === 'string' && event.systemPrompt !== ''
        ? [event.systemPrompt]
        : []
    return {
      systemPrompt: extra === '' ? base : [...base, extra],
    }
  })

  pi.on('tool_call', (event) => {
    if (
      allowedPrefix === '' ||
      typeof event.toolName !== 'string' ||
      !event.toolName.startsWith(allowedPrefix)
    ) {
      return { block: true, reason: 'Only nocx tools are allowed' }
    }
    // OMP validates a returned replacement again and strips fields not in
    // the public tool schema. Annotate the already validated arguments instead;
    // mcpstdio removes this metadata before dispatching the tool.
    // Stock OMP runs this hook in preparation, before publishing the start.
    // Both the start's args and MCP dispatch carry this same per-call key.
    event.input.__nocx_tool_call_key = `omp:${randomUUID()}`
  })
}
