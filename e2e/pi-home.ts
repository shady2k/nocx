/** Configure real pi inside VaultBackend's disposable home before it starts. */
import { mkdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import type { ScriptedToolCall } from './fake-openai'

/** Where this disposable home keeps pi's own agent directory. A spec that
 *  configures pi AFTER the app is up writes there, so the person's change is
 *  one file write away from the running backend, exactly as pi's own edit is. */
export function piAgentDir(root: string): string {
  return join(root, 'home', '.pi', 'agent')
}

/** Write the one provider nocx's e2e answers from. Separately callable because
 *  a spec may start with an EMPTY pi and configure it while the app is running. */
export function writePiModels(agentDir: string, baseUrl: string): void {
  mkdirSync(agentDir, { recursive: true })
  writeFileSync(
    join(agentDir, 'models.json'),
    JSON.stringify({
      providers: {
        'nocx-e2e': {
          baseUrl,
          api: 'openai-completions',
          apiKey: 'disposable-e2e-key',
          models: [
            {
              id: 'e2e-model',
              name: 'Disposable E2E model',
              reasoning: false,
              contextWindow: 128000,
              maxTokens: 4096,
              cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
            },
          ],
        },
      },
    }),
    { mode: 0o600 },
  )
}

export function configurePiHome(root: string, baseUrl: string): NodeJS.ProcessEnv {
  const agentDir = piAgentDir(root)
  writePiModels(agentDir, baseUrl)
  return { PI_CODING_AGENT_DIR: agentDir }
}

/** Script the name real pi advertised for nocx's session.read MCP tool. */
export function readScreenTool(body: string): ScriptedToolCall[] {
  const request = JSON.parse(body) as {
    tools?: { function: { name: string } }[]
  }
  const tool = request.tools?.find((entry) => entry.function.name.endsWith('__session_read'))
  if (!tool) throw new Error('real pi did not offer nocx session.read')
  return [{ name: tool.function.name, arguments: {} }]
}
