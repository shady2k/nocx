// One owner for the CI and nightly product/supporting predicate (ADR-0097).
// Owner decision 2026-10-27: release tooling owes its own workflow/fixture
// checks, not the product suites it is replacing. Keep exact paths here;
// ci.yml/release.yml and product Go entrypoints intentionally stay product.
const pipelineFiles = new Set([
  '.github/workflows/nightly.yml',
  '.github/workflows/release-build.yml',
  'scripts/product-change.mjs',
  'scripts/product-change.test.mjs',
  'scripts/changed-tests.mjs',
  'scripts/changed-tests.test.mjs',
  // The agent run's publisher and the rule it shares with the commit-link gate:
  // process tooling, no product behavior (ALX-3370). Its test sits beside the
  // gate, where ci-backlog's glob already runs it.
  'scripts/agent-baseline.mjs',
  'scripts/agent-pr-branch.mjs',
  'scripts/publish-nightly.mjs',
  'scripts/publish-nightly.test.mjs',
  'scripts/helper-hashes.mjs',
  'scripts/helper-hashes.test.mjs',
  'scripts/verify-built-artifact.py',
  'scripts/verify_built_artifact_test.py',
  'scripts/verify-built-artifact.md',
  'scripts/test-nightly.sh',
  'Casks/nocx.rb',
  'Casks/nocx@nightly.rb',
  'scripts/release/promotion.mjs',
  'scripts/release/promotion-github.mjs',
  'scripts/release/promotion.test.mjs',
  'scripts/release/promotion-github.test.mjs',
  'scripts/release/nightly-schedule-guard.mjs',
  'scripts/release/nightly-schedule-guard.test.mjs',
  // The nightly guard's user units: the publication pipeline's own machinery,
  // which the repository ships beside the script it runs and no product
  // behaviour depends on (nocx-vh2hr.1.37).
  'scripts/systemd/nocx-nightly-guard.service',
  'scripts/systemd/nocx-nightly-guard.timer',
  'scripts/release/generate-casks.py',
  'scripts/release/generate-casks.test.mjs',
  'scripts/release/README.md',
  'scripts/release/testdata/stable.rb',
  'scripts/release/testdata/nightly-20261026.json',
  'scripts/release/testdata/nightly-20261027.json',
])
export function isProductFile(file) {
  if (pipelineFiles.has(file)) return false
  if (/^(?:\.beads|docs|\.internal|\.githooks\/backlog-gate)\//.test(file)) return false
  if (/^\.githooks\/(?:pre-commit|commit-msg|pre-merge-commit|pre-push)$/.test(file)) return false
  if (file === 'scripts/connect-clone.sh') return false
  if (/^\.githooks\/(?:adr-.*\.mjs|check-adr-identifiers[^/]*)$/.test(file)) return false
  return file.includes('/') || !file.endsWith('.md')
}
export function touchesProduct(files) {
  return files.length === 0 || files.some(isProductFile)
}
