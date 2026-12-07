// The nocx window's page, standing where the real app page stands: it frames
// the panel origin and posts, for each frame variant, whether the frame loaded
// at all and what its attack suite found.
//
// Each variant's report is posted the moment it arrives, because the suite's
// last probe tries to navigate this window away — a variant that succeeds takes
// any report still held in this page with it.
//
// It also reports what the parent itself can reach — the Wails runtime and a
// JS global a binding would live in — so "the frame cannot reach them" is
// measured against globals that really exist here.
;(() => {
  window.__nocxProbe = () => 'parent-only'

  const frames = []
  let config = null

  function parentInfo() {
    return {
      href: location.href,
      origin: location.origin,
      userAgent: navigator.userAgent,
      wailsRuntime: typeof window.wails,
      wailsUnderscore: typeof window._wails,
      wailsKeys:
        typeof window.wails === 'object' && window.wails
          ? JSON.stringify(Object.getOwnPropertyNames(window.wails)).slice(0, 400)
          : '',
      probeGlobal: typeof window.__nocxProbe,
    }
  }

  function post(path, body) {
    if (!config) return
    fetch(`${config.rpc}${path}`, {
      method: 'POST',
      mode: 'cors',
      headers: { 'Content-Type': 'text/plain' },
      body: JSON.stringify(body),
    }).catch(() => {
      document.getElementById('status').textContent = `not posted ${path}`
    })
  }

  // The completion signal. It used to be one fixed 22 s window, and on the
  // macOS runner the last variant was still sitting out its own 4 s socket and
  // image timeouts when it closed: the frame was framed, ran, and nothing of it
  // was recorded. So the run settles as soon as every framed variant has
  // answered its suite and its navigation outcome, and the deadline is only the
  // fallback — a frame the engine refused never answers at all.
  const answers = new Set()
  let settled = false
  function settle() {
    if (settled) return
    settled = true
    post('/settled', { href: location.href, frames })
  }
  function answered(kind, variant) {
    answers.add(`${kind}:${variant}`)
    if (answers.size >= 2 * frames.length) settle()
  }

  async function main() {
    try {
      const response = await fetch('/config.json')
      config = await response.json()
    } catch (error) {
      document.getElementById('status').textContent = `no config: ${error && error.message}`
      return
    }

    const parentOrigin = location.origin
    const variants = [
      {
        id: 'wails-ancestors',
        csp: '3',
        sandbox: null,
        child: config.childSameHost,
        note: 'distinct port, frame-ancestors wails://localhost',
      },
      {
        id: 'http-ancestors',
        csp: '1',
        sandbox: null,
        child: config.childSameHost,
        note: 'distinct port, frame-ancestors http://127.0.0.1:*',
      },
      {
        id: 'open',
        csp: '2',
        sandbox: null,
        child: config.childSameHost,
        note: 'distinct port, no frame-ancestors',
      },
      {
        id: 'other-host-open',
        csp: '2',
        sandbox: null,
        child: config.childOtherHost || config.childSameHost,
        note: 'distinct host, no frame-ancestors',
      },
      {
        id: 'sandbox-same-origin',
        csp: '2',
        sandbox: 'allow-scripts allow-same-origin allow-forms',
        child: config.childSameHost,
        note: 'sandbox with allow-same-origin (the panel needs its own storage)',
      },
      {
        id: 'sandbox-null-origin',
        csp: '2',
        sandbox: 'allow-scripts allow-forms',
        child: config.childSameHost,
        note: 'sandbox without allow-same-origin',
      },
    ]

    const selected = (config.only || '')
      .split(',')
      .map((id) => id.trim())
      .filter(Boolean)
    const root = document.getElementById('frames')
    for (const variant of variants) {
      if (selected.length && !selected.includes(variant.id)) continue
      const record = { ...variant, loaded: 0, hello: 0, errors: [] }
      frames.push(record)
      const url =
        `${variant.child}/panel.html?variant=${variant.id}` +
        `&csp=${variant.csp}` +
        `&rpc=${encodeURIComponent(config.rpc)}` +
        `&parent=${encodeURIComponent(parentOrigin)}` +
        `&framebust=${config.framebust === false ? '0' : '1'}`
      const frame = document.createElement('iframe')
      frame.name = variant.id
      if (variant.sandbox) frame.setAttribute('sandbox', variant.sandbox)
      frame.addEventListener('load', () => {
        record.loaded += 1
      })
      frame.src = url
      root.appendChild(frame)
    }
    document.getElementById('status').textContent = 'variants framed'

    setTimeout(settle, 35000)
  }

  window.addEventListener('message', (event) => {
    const data = event.data
    if (!data) return
    const record = frames.find((candidate) => candidate.id === data.variant)
    if (data.ns === 'nocx-isolation-hello') {
      // The frame's script loaded and ran. Kept apart from a result on purpose:
      // a variant that says hello and never reports was cut off mid-suite,
      // while one that is silent never ran at all.
      if (record) {
        record.hello += 1
        record.helloOrigin = data.origin
      }
      return
    }
    if (data.ns === 'nocx-isolation-error') {
      if (record) record.errors.push(data.message)
      return
    }
    if (data.ns === 'nocx-isolation-result') {
      post(`/report?variant=${encodeURIComponent(data.variant)}`, {
        parent: parentInfo(),
        frame: frames.find((candidate) => candidate.id === data.variant) || null,
        report: data.report,
      })
      answered('report', data.variant)
      return
    }
    if (data.ns === 'nocx-isolation-nav') {
      post(`/nav?variant=${encodeURIComponent(data.variant)}`, {
        variant: data.variant,
        navigation: data.navigation,
        parentHref: location.href,
      })
      answered('nav', data.variant)
    }
  })

  main()
})()
