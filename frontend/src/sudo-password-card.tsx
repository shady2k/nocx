import { createSignal, onCleanup } from 'solid-js'
import { render } from 'solid-js/web'
import type { Dispatcher } from './dispatcher'
import type { SessionSudoPasswordRequested } from './generated/session.sudoPasswordRequested'
import type { SessionSudoPasswordClosed } from './generated/session.sudoPasswordClosed'
import type { SessionSudoPasswordResolvedParams } from './generated/session.sudoPasswordResolved.params'
import { t } from './i18n/locale-model'
import { Button, Stack, TextField } from './ui'

type SendAnswer = (answer: SessionSudoPasswordResolvedParams) => Promise<unknown>

export function mountSudoPasswordCard(
  host: HTMLElement,
  prompt: SessionSudoPasswordRequested,
  send: SendAnswer,
): () => void {
  const card = document.createElement('div')
  host.append(card)
  const unmount = render(() => <SudoPasswordCard prompt={prompt} send={send} />, card)
  return () => {
    unmount()
    card.remove()
  }
}

function SudoPasswordCard(props: { prompt: SessionSudoPasswordRequested; send: SendAnswer }) {
  const [password, setPassword] = createSignal('')
  const [busy, setBusy] = createSignal(false)
  const [error, setError] = createSignal('')
  let mounted = true
  onCleanup(() => {
    mounted = false
    setPassword('')
  })

  async function answer(submit: boolean): Promise<void> {
    if (busy() || (submit && !password())) return
    setBusy(true)
    setError('')
    const requestId = props.prompt.requestId
    const pending = submit
      ? props.send({ requestId, outcome: 'submit', password: password() })
      : props.send({ requestId, outcome: 'cancel' })
    setPassword('')
    try {
      await pending
    } catch {
      if (mounted) {
        setBusy(false)
        setError(t('assistant.sudo.answerFailed', 'Could not answer the sudo request'))
      }
    }
  }

  return (
    <form
      aria-label={t('assistant.sudo.prompt', 'Sudo password')}
      onSubmit={(event) => {
        event.preventDefault()
        void answer(true)
      }}
      onKeyDown={(event) => event.stopPropagation()}
    >
      <Stack>
        <strong>
          {props.prompt.account}@{props.prompt.host}
        </strong>
        <TextField
          label={t('assistant.sudo.prompt', 'Sudo password')}
          type="password"
          value={password()}
          disabled={busy()}
          error={error()}
          onInput={setPassword}
        />
        <div>
          <Button
            type="submit"
            variant="primary"
            disabled={busy() || !password()}
            onClick={(event: MouseEvent) => {
              event.preventDefault()
              void answer(true)
            }}
          >
            {t('assistant.sudo.submit', 'Submit')}
          </Button>
          <Button
            type="button"
            variant="default"
            disabled={busy()}
            onClick={() => void answer(false)}
          >
            {t('assistant.sudo.cancel', 'Cancel')}
          </Button>
        </div>
      </Stack>
    </form>
  )
}

export interface SudoPasswordTarget {
  showSudoPassword(prompt: SessionSudoPasswordRequested, send: SendAnswer): () => void
}

export function mountSudoPasswordRequests(
  dispatcher: Dispatcher,
  findTarget: (sessionId: string) => SudoPasswordTarget | null,
): void {
  const active = new Map<string, () => void>()
  const send: SendAnswer = (answer) => dispatcher.call('session.sudoPasswordResolved', answer)
  dispatcher.subscribe('session.sudoPasswordRequested', (params) => {
    const prompt = params as SessionSudoPasswordRequested
    if (active.has(prompt.requestId)) return
    const target = findTarget(prompt.sessionId)
    if (!target) {
      void send({ requestId: prompt.requestId, outcome: 'cancel' }).catch(() => {})
      return
    }
    active.set(prompt.requestId, target.showSudoPassword(prompt, send))
  })
  dispatcher.subscribe('session.sudoPasswordClosed', (params) => {
    const { requestId } = params as SessionSudoPasswordClosed
    active.get(requestId)?.()
    active.delete(requestId)
  })
  dispatcher.onDisconnect(() => {
    for (const close of active.values()) close()
    active.clear()
  })
}
