import { t } from './i18n/locale-model'
import type { HelperConsentAskRequest, HelperConsentAskQueue } from './host-key-controller'
import type { IntegrationMethod } from './host-key-dialog'
import type { ProfileClient } from './profiles'
import type { showToast as toast } from './ui/toast'

interface IntegrationMethodDecisionDependencies {
  profileClient: Pick<ProfileClient, 'setIntegrationMethod'>
  helperConsentAsks: HelperConsentAskQueue
  setHelperConsentAskBusy: (busy: boolean) => void
  showToast: typeof toast
}

/**
 * The connect-time ask's answer (ADR-0069): the chosen method is recorded for
 * the HOST under the fingerprint the ask named (ADR-727g63tr decision 1),
 * plus the machine's helper grant when the method is helper. THE ANSWER
 * STANDS WHETHER OR NOT IT COULD BE SAVED, because the open that asked goes
 * on with it — a write the backend could not persist comes back as a result
 * with separate hostRecordSaved and helperConsentSaved outcomes. The pane
 * head explains that a durable grant can outlive an unsaved method. Any other
 * failure never applied the answer: the ask stays open for another try and a
 * toast reports it without backend text.
 */
export async function decideIntegrationMethod(
  request: HelperConsentAskRequest,
  method: IntegrationMethod,
  {
    profileClient,
    helperConsentAsks,
    setHelperConsentAskBusy,
    showToast,
  }: IntegrationMethodDecisionDependencies,
) {
  setHelperConsentAskBusy(true)
  let note: string | undefined
  try {
    const result = await profileClient.setIntegrationMethod(
      request.evidence.fingerprint,
      method,
      request.evidence.host,
    )
    if (result.hostRecordSaved === false) {
      note = result.helperConsentSaved
        ? t(
            'connections.helperAsk.methodNotSavedConsentSaved',
            'The helper method is in force for this host, but the host’s method was not saved. Permission to deploy the helper was saved and can be reused after a restart without asking again.',
          )
        : t(
            'connections.helperAsk.notSaved',
            'The method is in force for this host, but the host’s method was not saved. After a restart, nocx will use the previously saved method (or Auto if none) and any permission already saved for this machine.',
          )
    }
  } catch {
    showToast({
      level: 'danger',
      message: t(
        'connections.helperAsk.applyFailed',
        'Could not apply the integration method for {host}. The choice was not saved.',
        { host: request.evidence.host },
      ),
      duration: 0,
    })
    return
  } finally {
    setHelperConsentAskBusy(false)
  }
  const answer = { method, note }
  helperConsentAsks.settleMatchingQueued(request, answer)
  helperConsentAsks.settle(request, answer)
}

interface TrustAndDecideDependencies extends IntegrationMethodDecisionDependencies {
  profileClient: Pick<ProfileClient, 'setIntegrationMethod' | 'trustHostKey'>
}

/**
 * The combined answer to a connect-time ask that arrived with an UNKNOWN host
 * key beside an unanswered method (ADR-bkck70qh, `nocx-oalo1.8.1`; the
 * owner's decision of 2026-11-05 on `nocx-akyjc`).
 *
 * THE KEY IS TRUSTED BEFORE THE METHOD IS RECORDED, and the busy span covers
 * both writes, because the open that asked is retried the moment the answer
 * settles: a retry that ran between the two writes would find one question
 * still open and raise the dialog again — the two-round cost this replaces.
 * The method half is not a copy of its own: it goes through
 * `decideIntegrationMethod`, the one place an answer becomes the host's
 * record, the machine's consent, the head's note and the queue's settled
 * promise (AD-8).
 *
 * A FAILED TRUST RECORDS NOTHING and leaves the ask open on the same evidence.
 * A method written over an untrusted key would be an answer the next open asks
 * again, so the person is looking at the question they can still answer.
 *
 * The caller only reaches this with an unknown key: a CHANGED key keeps its
 * own danger confirmation and never rides a method answer (ADR-bkck70qh
 * decision 3). The method-only shape has no key to trust, so it takes the
 * method path unchanged — a second reader of the same answer would disagree
 * with the first somewhere nobody was looking.
 */
export async function trustAndDecideIntegrationMethod(
  request: HelperConsentAskRequest,
  method: IntegrationMethod,
  deps: TrustAndDecideDependencies,
): Promise<void> {
  const hostKey = request.evidence.hostKey
  if (hostKey === null) {
    await decideIntegrationMethod(request, method, deps)
    return
  }
  deps.setHelperConsentAskBusy(true)
  try {
    await deps.profileClient.trustHostKey(hostKey.knownHostsHost, hostKey.key)
  } catch {
    deps.setHelperConsentAskBusy(false)
    deps.showToast({
      level: 'danger',
      message: t(
        'connections.helperAsk.trustFailed',
        'Confirmation that the host key for {host} was trusted did not arrive. The integration method was not saved.',
        { host: request.evidence.host },
      ),
      duration: 0,
    })
    return
  }
  if (request.settled) {
    deps.setHelperConsentAskBusy(false)
    return
  }
  // Busy stays true across both writes: this is one decision, not two the
  // person may press between.
  await decideIntegrationMethod(request, method, deps)
}
