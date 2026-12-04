import type { BackendResolution as NativeBackendResolution } from '../bindings/github.com/shady2k/nocx/models'
import { ResolveBackend } from '../bindings/github.com/shady2k/nocx/wailsapp'
import type {
  EndpointFailure,
  EndpointFailureKind,
  EndpointProvider,
  EndpointResult,
} from './endpoint'
import { t } from './i18n/locale-model'

type BackendResolution = NativeBackendResolution & {
  /** See Endpoint.traceparent. Absent on the real wails binding; the e2e
   *  shim (e2e/harness.ts) is the only producer today. */
  traceparent?: string
}

function noServerFailure(): EndpointFailure {
  return {
    kind: 'no-server',
    message: t('endpoint.noServer.message', 'The desktop backend could not be reached.'),
    remedy: t('endpoint.noServer.remedy', 'Retry when the backend is available.'),
  }
}

function failureKind(kind: string): EndpointFailureKind {
  switch (kind) {
    case 'profile-unusable':
    case 'server-binary-unusable':
    case 'incompatible-coordinator':
    case 'update-restart-required':
    case 'not-ready':
    case 'no-server':
    case 'token-refused':
      return kind
    default:
      return 'no-server'
  }
}

function mapResolution(result: BackendResolution): EndpointResult {
  if (result.ok) {
    return {
      ok: true,
      endpoint: {
        host: result.host,
        port: result.port,
        token: result.token,
        traceparent: result.traceparent,
      },
    }
  }
  return {
    ok: false,
    failure: {
      kind: failureKind(result.kind),
      message: result.message,
      remedy: result.remedy,
    },
  }
}

/** One desktop discovery attempt, including a possible daemon launch. */
export function createDesktopEndpointProvider(
  onWindowBuild?: (build: string | undefined) => void,
): EndpointProvider {
  return {
    async resolve(): Promise<EndpointResult> {
      try {
        const resolution = await ResolveBackend()
        onWindowBuild?.(resolution.windowBuild)
        return mapResolution(resolution)
      } catch {
        return { ok: false, failure: noServerFailure() }
      }
    },
  }
}
