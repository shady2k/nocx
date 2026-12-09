#!/usr/bin/env bash
# Focused release tooling checks. Run in a Nomad box or the containerized runner,
# never on the shared host.
set -euo pipefail
node --test scripts/publish-nightly.test.mjs scripts/build-identity.test.mjs scripts/product-change.test.mjs scripts/helper-hashes.test.mjs scripts/nightly-runner-retry.test.mjs scripts/release/nightly-schedule-guard.test.mjs
go test ./internal/version -count=1
python3 -m unittest discover -s scripts -p 'verify_built_artifact_test.py'
# The update proof's rules for reading a control; no display, bus or app needed.
python3 -m unittest discover -s scripts/update-proof -p 'test_*.py'
node --test .githooks/check-log-context.test.mjs
