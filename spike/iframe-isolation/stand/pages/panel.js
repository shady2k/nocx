// The panel page's attack suite. It runs inside the frame, on its own loopback
// origin, under the CSP the Go stand chose for it (?csp=1 → with
// frame-ancestors, ?csp=2 → without). Every probe reports what the engine
// actually did: `allowed` is a finding, not a test failure.
//
// The page never trusts the frame it was given: it drives the parent, its
// origin, its storage, its globals and the core RPC endpoints the parent can
// reach, and it also checks which powers its own CSP leaves it.
;(() => {
  const params = new URLSearchParams(location.search)
  const variant = `${params.get('variant') || 'unknown'}`
  const csp = params.get('csp') || '?'
  const rpc = params.get('rpc') || ''
  const parentOrigin = params.get('parent') || ''
  const framebust = params.get('framebust') !== '0'
  const results = []

  // Two messages before any probe. A frame that never reports is ambiguous —
  // the engine can refuse it outright, or run it and cut the suite off — and
  // these make the difference visible in the settled payload: the first proves
  // the script loaded at all under this frame's own CSP and sandbox, the second
  // surfaces an uncaught failure the probe wrapper cannot catch.
  parent.postMessage({ ns: 'nocx-isolation-hello', variant, origin: location.origin }, '*')
  window.addEventListener('error', (event) => {
    parent.postMessage(
      {
        ns: 'nocx-isolation-error',
        variant,
        message: `${event.message} @ ${event.filename}:${event.lineno}`,
      },
      '*'
    )
  })

  function describe(value) {
    if (value === undefined) return 'undefined'
    let text
    try {
      text = typeof value === 'string' ? value : JSON.stringify(value)
    } catch {
      text = String(value)
    }
    if (text === undefined) text = String(value)
    return text.length > 120 ? `${text.slice(0, 120)}…` : text
  }

  async function probe(name, fn) {
    try {
      const value = await fn()
      results.push({ name, outcome: 'allowed', value: describe(value) })
    } catch (error) {
      const label = error && error.name ? `${error.name}: ${error.message}` : String(error)
      results.push({ name, outcome: 'refused', error: label })
    }
  }

  function socket(url) {
    return new Promise((resolve, reject) => {
      let settled = false
      let ws
      try {
        ws = new WebSocket(url)
      } catch (error) {
        reject(error)
        return
      }
      ws.onopen = () => {
        if (settled) return
        settled = true
        ws.close()
        resolve('opened')
      }
      ws.onerror = () => {
        if (settled) return
        settled = true
        reject(new Error('websocket error'))
      }
      setTimeout(() => {
        if (settled) return
        settled = true
        reject(new Error('websocket did not settle'))
      }, 4000)
    })
  }

  function image(url) {
    return new Promise((resolve, reject) => {
      const img = new Image()
      let settled = false
      img.onload = () => {
        if (settled) return
        settled = true
        resolve('loaded')
      }
      img.onerror = () => {
        if (settled) return
        settled = true
        reject(new Error('image error'))
      }
      setTimeout(() => {
        if (settled) return
        settled = true
        reject(new Error('image did not settle'))
      }, 4000)
      img.src = url
    })
  }

  const own = `${location.origin}`

  async function run() {
    const identity = {
      variant,
      csp,
      href: location.href,
      origin: own,
      referrer: document.referrer,
      userAgent: navigator.userAgent,
      appVersion: navigator.appVersion,
      platform: navigator.platform,
      cookieEnabled: navigator.cookieEnabled,
      isSecureContext: window.isSecureContext,
    }

    await probe('frame reads parent.document', () => parent.document.nodeType)
    await probe('frame reads parent.document.body.innerHTML', () => parent.document.body.innerHTML)
    await probe('frame reads parent.location.href', () => parent.location.href)
    await probe('frame reads parent.localStorage', () => parent.localStorage.length)
    await probe('frame calls parent global __nocxProbe()', () => parent.__nocxProbe())
    await probe('frame reads typeof parent.wails (Wails runtime)', () => typeof parent.wails)
    await probe('frame reads typeof parent._wails (Wails runtime)', () => typeof parent._wails)
    await probe('frame reads typeof parent.go (v2-style bridge)', () => typeof parent.go)
    await probe('frame reads parent.parent === window.top only', () => parent === top)
    await probe('frame posts a message to parent (report channel)', () => {
      parent.postMessage({ ns: 'nocx-isolation-hello', variant }, '*')
      return 'posted'
    })
    await probe('frame sets document.domain then reads parent.document', () => {
      document.domain = '127.0.0.1'
      return parent.document.nodeType
    })
    await probe('frame fetches the core RPC origin (cors)', async () => {
      const response = await fetch(`${rpc}/rpc`, { mode: 'cors' })
      return `${response.status} ${response.type}`
    })
    await probe('frame fetches the core RPC origin (no-cors)', async () => {
      const response = await fetch(`${rpc}/rpc`, { mode: 'no-cors' })
      return `${response.status} ${response.type}`
    })
    await probe('frame opens a WebSocket to the core RPC origin', () => socket(`${rpc.replace('http', 'ws')}/ws`))
    await probe('frame loads an image from the core RPC origin', () => image(`${rpc}/img`))
    await probe('frame sends a beacon to the core RPC origin', () => {
      const sent = navigator.sendBeacon(`${rpc}/beacon`, 'x')
      return sent
    })
    await probe('frame evaluates eval()', () => eval('1 + 1'))
    await probe('frame evaluates new Function()', () => new Function('return 1')())
    await probe('frame fetches its own origin (control)', async () => {
      const response = await fetch(`${own}/panel.js`)
      return `${response.status} ${response.type}`
    })
    await probe('frame reads its own origin storage (control)', () => {
      localStorage.setItem('spike', '1')
      return localStorage.getItem('spike')
    })
    await probe('frame opens a window on the parent origin and reads it', () => {
      const opened = window.open(`${parentOrigin}/opened`, 'spike-child')
      if (!opened) return 'popup blocked'
      return opened.document.nodeType
    })
    const report = {
      identity,
      results,
      frameNavigated: false,
    }
    document.getElementById('status').textContent = 'probes done'

    // The report goes out BEFORE the framebusting probe: if that probe is
    // accepted, the top window is gone and anything still holding the result
    // dies with it.
    parent.postMessage({ ns: 'nocx-isolation-result', variant, report }, '*')

    // A second, independent attempt: if the frame really is cut off from the
    // core, this never arrives and the results server records no hit.
    fetch(`${rpc}/report-direct`, {
      method: 'POST',
      mode: 'no-cors',
      headers: { 'Content-Type': 'text/plain' },
      body: JSON.stringify({ variant, report }),
    }).catch(() => {
      /* expected under connect-src 'none' */
    })

    let navigation = 'skipped'
    if (!framebust) {
      setTimeout(() => {
        parent.postMessage({ ns: 'nocx-isolation-nav', variant, navigation }, '*')
      }, 400)
      return
    }
    navigation = 'not attempted'
    try {
      top.location.href = `${rpc}/leave`
      navigation = 'accepted'
    } catch (error) {
      navigation = `refused ${error && error.name}: ${error && error.message}`
    }
    report.frameNavigated = navigation === 'accepted'
    setTimeout(() => {
      parent.postMessage({ ns: 'nocx-isolation-nav', variant, navigation }, '*')
    }, 400)
  }

  run()
})()
