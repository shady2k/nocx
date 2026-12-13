import { Show, createSignal, onCleanup } from 'solid-js'
import { render } from 'solid-js/web'
import type { Dispatcher } from './dispatcher'
import type { SessionSudoPasswordRequested } from './generated/session.sudoPasswordRequested'
import type { SessionSudoPasswordClosed } from './generated/session.sudoPasswordClosed'
import type { SessionSudoPasswordResolved } from './generated/session.sudoPasswordResolved'
import type { SessionSudoPasswordResolvedParams } from './generated/session.sudoPasswordResolved.params'
import { t } from './i18n/locale-model'
import { ActionGroup, Button, FactList, Prompt, Stack, TextField } from './ui'

export function isSudoPasswordControl(target: EventTarget | null): boolean {
  return (
    target instanceof Element && target.closest('[data-block-control="sudo-password"]') !== null
  )
}

type SendAnswer = (answer: SessionSudoPasswordResolvedParams) => Promise<unknown>

export function mountSudoPasswordCard(
  host: HTMLElement,
  prompt: SessionSudoPasswordRequested,
  send: SendAnswer,
): () => void {
  const card = document.createElement('div')
  card.dataset.blockControl = 'sudo-password'
  host.append(card)
  const unmount = render(() => <SudoPasswordCard prompt={prompt} send={send} />, card)
  return () => {
    unmount()
    card.remove()
  }
}

function mountPanelSudoPassword(
  prompt: SessionSudoPasswordRequested,
  send: SendAnswer,
): () => void {
  const host = document.createElement('div')
  document.body.append(host)
  const unmount = render(() => <SudoPasswordCard prompt={prompt} send={send} windowPrompt />, host)
  return () => {
    unmount()
    host.remove()
  }
}

function SudoPasswordCard(props: {
  prompt: SessionSudoPasswordRequested
  send: SendAnswer
  windowPrompt?: boolean
}) {
  const [password, setPassword] = createSignal('')
  const [busy, setBusy] = createSignal(false)
  const [error, setError] = createSignal<string>()
  // A stored password is a confirmation, not a substitution: the card opens
  // on the offer and the person chooses it, or asks for the field. Without a
  // stored password there is nothing to confirm, so the field is the card.
  const saved = () => props.prompt.savedPassword
  const [choosingManual, setChoosingManual] = createSignal(!saved())
  let mounted = true
  onCleanup(() => {
    mounted = false
    setPassword('')
  })

  async function settle(pending: Promise<unknown>): Promise<void> {
    if (busy()) return
    setBusy(true)
    setError(undefined)
    try {
      await pending
    } catch {
      if (mounted) {
        setBusy(false)
        setError(t('assistant.sudo.answerFailed', 'Could not answer the sudo request'))
      }
    }
  }

  function useSaved(): void {
    if (busy() || !props.prompt.savedPassword) return
    void settle(props.send({ requestId: props.prompt.requestId, outcome: 'saved' }))
  }

  function answer(submit: boolean): void {
    if (busy() || (submit && !password())) return
    const requestId = props.prompt.requestId
    const pending = submit
      ? props.send({ requestId, outcome: 'submit', password: password() })
      : props.send({ requestId, outcome: 'cancel' })
    setPassword('')
    void settle(pending)
  }

  const body = () => (
    <>
      <FactList
        facts={[
          ...(props.prompt.account
            ? [
                {
                  name: t('assistant.sudo.account', 'Local account'),
                  value: `${props.prompt.account}@${props.prompt.host}`,
                },
              ]
            : [
                { name: t('assistant.sudo.host', 'Host'), value: props.prompt.host },
                {
                  name: t('assistant.sudo.authAccount', 'Sudo authentication account'),
                  value: t('assistant.sudo.unverifiedAccount', 'Unverified'),
                },
              ]),
          ...(saved()
            ? [
                {
                  name: t('assistant.sudo.savedFor', 'Saved password for'),
                  value: `${saved()!.account}@${saved()!.host}:${saved()!.port}`,
                },
              ]
            : []),
          { name: t('assistant.sudo.command', 'Command'), value: props.prompt.command },
        ]}
      />
      <Show when={choosingManual()}>
        <TextField
          label={t('assistant.sudo.prompt', 'Sudo password')}
          type="password"
          value={password()}
          disabled={busy()}
          error={error()}
          onInput={setPassword}
        />
      </Show>
    </>
  )
  const actions = () => (
    <>
      <Show when={saved() && !choosingManual()}>
        <ActionGroup ariaLabel={t('assistant.sudo.actions', 'Password actions')}>
          <Button type="button" variant="primary" disabled={busy()} onClick={() => useSaved()}>
            {t('assistant.sudo.useSaved', 'Use saved password')}
          </Button>
          <Button
            type="button"
            variant="default"
            disabled={busy()}
            onClick={() => setChoosingManual(true)}
          >
            {t('assistant.sudo.enterManually', 'Enter password manually')}
          </Button>
          <Button type="button" variant="default" disabled={busy()} onClick={() => answer(false)}>
            {t('assistant.sudo.cancel', 'Cancel')}
          </Button>
        </ActionGroup>
      </Show>
      <Show when={choosingManual()}>
        <ActionGroup ariaLabel={t('assistant.sudo.actions', 'Password actions')}>
          <Button
            type="submit"
            variant="primary"
            disabled={busy() || !password()}
            onClick={(event: MouseEvent) => {
              event.preventDefault()
              answer(true)
            }}
          >
            {t('assistant.sudo.submit', 'Submit')}
          </Button>
          <Button type="button" variant="default" disabled={busy()} onClick={() => answer(false)}>
            {t('assistant.sudo.cancel', 'Cancel')}
          </Button>
        </ActionGroup>
      </Show>
    </>
  )
  return (
    <Show
      when={props.windowPrompt}
      fallback={
        <form
          aria-label={t('assistant.sudo.prompt', 'Sudo password')}
          onSubmit={(event) => {
            event.preventDefault()
            void answer(true)
          }}
          on:keydown={(event) => event.stopPropagation()}
        >
          <Stack>
            {body()}
            {actions()}
          </Stack>
        </form>
      }
    >
      <Prompt
        open
        placement="top-sheet"
        ariaLabel={t('assistant.sudo.prompt', 'Sudo password')}
        onClose={() => answer(false)}
        onSubmit={() => answer(true)}
        actions={actions()}
      >
        <Stack>{body()}</Stack>
      </Prompt>
    </Show>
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
  const send: SendAnswer = (answer) =>
    dispatcher.call<SessionSudoPasswordResolved>('session.sudoPasswordResolved', answer)
  dispatcher.subscribe('session.sudoPasswordRequested', (params) => {
    const prompt = params as SessionSudoPasswordRequested
    if (active.has(prompt.requestId)) return
    if (prompt.attemptId.startsWith('panel-')) {
      active.set(prompt.requestId, mountPanelSudoPassword(prompt, send))
      return
    }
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
