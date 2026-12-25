import { defineConfig } from 'vite'
import solid from 'vite-plugin-solid'

export default defineConfig(({ mode }) => ({
  plugins: [solid()],
  root: '.',
  base: './',
  build: {
    outDir: 'dist',
    // emptyOutDir wipes dist/ on every build, tracked files included — which is
    // how the //go:embed anchor was lost once already (a0fab46): the build
    // deleted frontend/dist/.gitkeep, `git commit -a` carried the deletion, and
    // every clean checkout after that failed at main.go with "pattern
    // all:frontend/dist: no matching files found". The anchor is restored from
    // public/.gitkeep, which vite copies into dist after the wipe — that empty
    // file is load-bearing, not a stray. Keeping emptyOutDir on is deliberate:
    // turning it off would leave stale hashed assets in dist forever.
    emptyOutDir: true,
    ...(mode === 'e2e' && {
      rollupOptions: {
        input: {
          app: 'index.html',
          painter: 'e2e-painter.html',
          'e2e-probes': '../e2e/browser-probes.ts',
        },
        preserveEntrySignatures: 'strict',
        output: {
          entryFileNames: (chunk) =>
            chunk.name === 'e2e-probes' ? 'e2e-probes.js' : 'assets/[name]-[hash].js',
        },
      },
    }),
  },
  server: {
    port: 5173,
  },
}))
