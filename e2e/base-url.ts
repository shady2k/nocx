// The wails host answers here. Only the `wails-host` project uses it: what it
// proves is the desktop shell's own seam — the assets wails serves and the
// real window.go it injects — which is a different subject from the suite.
export const WAILS_PORT = process.env.NOCX_WAILS_PORT ? Number(process.env.NOCX_WAILS_PORT) : 34115
export const WAILS_URL = `http://localhost:${WAILS_PORT}`
