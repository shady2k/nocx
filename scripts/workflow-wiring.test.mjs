// node --test scripts/workflow-wiring.test.mjs
//
// A workflow names files that must exist in the tree it runs from, and GitHub
// resolves none of them: a step that imports a moved module fails at run time,
// on its schedule, long after the rename was reviewed.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  writeFileSync,
} from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'

const ROOT = join(dirname(fileURLToPath(import.meta.url)), '..')
const WORKFLOWS = join(ROOT, '.github/workflows')

// A path-shaped module reference: it carries a directory component, so a bare
// `check.mjs` named beside a `$gate/` variable is not one, and neither is a
// `$gate/module.mjs` -- that is a shell expansion and the variable is resolved
// at run time. The leading lookbehind drops it and any word-adjacent suffix of
// it.
const MODULE = /(?<![$\w])[\w.-]+(?:\/[\w.-]+)+\.mjs\b/g

const referenced = (text) => [...text.matchAll(MODULE)].map((match) => match[0])

test('Darwin publication checks the packaged server and staged deploy files', () => {
  const workflow = readFileSync(join(WORKFLOWS, 'release-build.yml'), 'utf8')
  assert.match(
    workflow,
    /name: Stage the signed helper binaries for publication[\s\S]*?verify-deploy darwin-helper-provenance\.json helper-dist "\$VERSION"[\s\S]*?name: helper-binaries\n\s+path: helper-dist\/nocx-helper-/,
  )
  assert.match(
    workflow,
    /ditto -x -k "dist\/\$\{base\}\.zip" "\$probe"[\s\S]*?verify-local[\s\S]*?darwin-helper-provenance\.json "\$probe\/nocx\.app"[\s\S]*?sort "\$probe\/local-hashes\.txt" > embedded-local-hashes\.txt/,
  )
})

test('CI cancels running checks only on pull requests', () => {
  const workflow = readFileSync(join(WORKFLOWS, 'ci.yml'), 'utf8')
  assert.match(
    workflow,
    /^concurrency:\n {2}group: ci-\$\{\{ github\.workflow \}\}-\$\{\{ github\.event\.pull_request\.number \|\| github\.run_id \}\}\n {2}cancel-in-progress: \$\{\{ github\.event_name == 'pull_request' \}\}$/m,
  )
})

test('each changed Go test pass in CI repeats five times', () => {
  const workflow = readFileSync(join(WORKFLOWS, 'ci.yml'), 'utf8')
  const counts = [
    ...workflow.matchAll(/node scripts\/changed-tests\.mjs run [^\n]*--count (\d+)\b/g),
  ]
  assert.deepEqual(
    counts.map(([, count]) => Number(count)),
    [5, 5, 5, 5, 5],
  )
})

test('every module a workflow names exists in the tree', () => {
  const missing = []
  for (const name of readdirSync(WORKFLOWS).filter((file) => file.endsWith('.yml'))) {
    const text = readFileSync(join(WORKFLOWS, name), 'utf8')
    for (const reference of referenced(text)) {
      const path = reference.replace(/^\.\//, '')
      if (!existsSync(join(ROOT, path))) missing.push(`${name}: ${reference}`)
    }
  }
  assert.deepEqual(missing, [], `workflows name modules that do not exist:\n${missing.join('\n')}`)
})

test('tracker synchronization uses the external tracker ref', async () => {
  const recipe = await import(pathToFileURL(join(ROOT, 'scripts/tracker/trackers/br.mjs')).href)
  assert.match(recipe.default?.ref ?? '', /^refs\//)
  assert.doesNotMatch(recipe.default.ref, /^refs\/(heads|tags)\//)
})

// THE NATIVE FISH ARCHIVE'S CACHE IDENTITY HAS ONE OWNER (nocx-ouru5.1.12).
// scripts/install-fish-ci.sh prints it (--identity) and reads it back when it
// installs; the workflow may only pass it through. The three jobs that install
// native Fish each failed at that step whenever the release host answered 504,
// so a warm cache is what keeps the Linux jobs landing — and a hardcoded key or
// path here would be a second owner that agrees only until one of them moves.
test('the native Fish archive is cached under the identity its installer owns', () => {
  const workflow = readFileSync(join(WORKFLOWS, 'ci.yml'), 'utf8')

  const printed = execFileSync('sh', [join(ROOT, 'scripts/install-fish-ci.sh'), '--identity'], {
    cwd: ROOT,
    encoding: 'utf8',
  })
  const fields = Object.fromEntries(
    printed
      .trim()
      .split('\n')
      .map((line) => {
        const at = line.indexOf('=')
        assert.ok(at > 0, `--identity printed a line that is not name=value: ${line}`)
        return [line.slice(0, at), line.slice(at + 1)]
      }),
  )
  assert.deepEqual(
    Object.keys(fields).sort(),
    ['key', 'path'],
    '--identity must print $GITHUB_OUTPUT fields',
  )
  assert.match(
    fields.key,
    /^nocx-fish-\d+\.\d+\.\d+-[a-z0-9_-]+$/,
    `key names no pinned version and platform: ${fields.key}`,
  )
  assert.match(
    fields.path,
    /\/nocx-fish-archive$/,
    `path is not the archive's own directory: ${fields.path}`,
  )

  const installs = [...workflow.matchAll(/^(\s*)- name: Install the pinned native Fish$/gm)]
  assert.equal(installs.length, 3, 'the three jobs this repository installs native Fish on')

  for (const install of installs) {
    const before = workflow.slice(0, install.index)
    const restore = before.lastIndexOf('- name: Cache the pinned native Fish archive')
    const identity = before.lastIndexOf("- name: The pinned native Fish archive's cache identity")
    assert.ok(identity > -1, 'an install step is not preceded by the identity step')
    assert.ok(restore > identity, 'the cache restore does not follow the identity step')
    const steps = workflow.slice(before.lastIndexOf('\n', identity), install.index)
    assert.match(steps, /id: fish-cache/, 'the identity step has no id for the restore to read')
    assert.match(
      steps,
      /run: scripts\/install-fish-ci\.sh --identity/,
      'the identity step is not the installer itself',
    )
    assert.match(
      steps,
      /uses: actions\/cache@v\d+/,
      'no cache restore stands between the identity and the install',
    )
    assert.match(
      steps,
      /key: \$\{\{ steps\.fish-cache\.outputs\.key \}\}/,
      'the restore keys on something other than the installer key',
    )
    assert.match(
      steps,
      /path: \$\{\{ steps\.fish-cache\.outputs\.path \}\}/,
      'the restore caches a directory other than the installer one',
    )
    const installStep = workflow.slice(install.index, workflow.indexOf('\n\n', install.index))
    assert.match(
      installStep,
      /scripts\/install-fish-ci\.sh "\$RUNNER_TEMP\/fish-ci"/,
      'the install step no longer runs the installer as it did',
    )
  }

  // NO SECOND COPY of either half of the identity.
  assert.doesNotMatch(
    workflow,
    /nocx-fish-\d/,
    'a cache key is spelled in the workflow; the installer owns it',
  )
  assert.doesNotMatch(
    workflow,
    /nocx-fish-archive/,
    'a cache path is spelled in the workflow; the installer owns it',
  )
})

// A COLD CACHE MISS IS THE ONLY NETWORK REQUEST THE INSTALLER MAKES, and it used
// to be a single attempt: PR #913's ci-backend job failed at "Install the pinned
// native Fish" when the release host answered 618 once. The download now retries
// network and HTTP failures, and both halves of the rule are held here — the
// retry flags on the download, and the pin that checks the bytes BEFORE they are
// moved into the directory the workflow caches. A reverted flag or a moved
// verify() fails this test without touching the network.
test('a cold Fish download retries a failing release host and verifies before caching', () => {
  const script = readFileSync(join(ROOT, 'scripts/install-fish-ci.sh'), 'utf8')

  const download = script
    .split('\n')
    .find((line) => /curl\b.*releases\/download/.test(line) && !/^\s*#/.test(line))
  assert.ok(download, 'install-fish-ci.sh no longer downloads the pinned release')
  assert.match(download, /-fsSL\b/, 'the download lost its fail/quiet flags')
  assert.match(download, /--retry 5\b/, 'the cold download makes a single attempt')
  assert.match(download, /--retry-all-errors\b/, 'the retry does not cover HTTP errors')
  assert.match(download, /--connect-timeout \d+\b/, 'a dead host is not bounded')
  assert.match(download, /--max-time \d+\b/, 'a stalled transfer is not bounded')

  // The pin is the guard on the path the retries walk: verify() must follow the
  // download, and mv() must follow verify(), or a retried attempt could cache
  // bytes the pin never checked.
  const at = (pattern) => {
    const index = script.search(pattern)
    assert.ok(index > -1, `install-fish-ci.sh lost ${pattern}`)
    return index
  }
  const fetch = at(/curl\b[^\n]*releases\/download/)
  const verify = at(/\n\s*verify "\$TMP\/archive"/)
  const cache = at(/\n\s*mv "\$TMP\/archive" "\$ARCHIVE"/)
  assert.ok(fetch < verify, 'the downloaded archive is not the one the pin checks')
  assert.ok(verify < cache, 'an unverified archive is moved into the cache')
})

// THE macOS JOB HOLDS ONLY WHAT NEEDS A MAC (nocx-ouru5.1.13). The selection is
// derived from the build constraints by scripts/mac-only-tests.mjs and asked for
// over `make -s`, so the workflow may not carry a second copy of it: a test name
// written here, or a package set spelled beside the derivation, would drift the
// day a darwin file is added — and the drift would show up as a test that ran on
// neither side.
test('ci-mac runs the derived macOS-only selection, and ci-linux excludes it', () => {
  const workflow = readFileSync(join(WORKFLOWS, 'ci.yml'), 'utf8')
  const block = (from) =>
    workflow.slice(workflow.indexOf(from), workflow.indexOf('\n\n', workflow.indexOf(from)))

  // The resolution: both halves come from the Makefile's targets, which ask the
  // one owner.
  const mac = block('name: Resolve the macOS-only test selection')
  assert.ok(mac.length > 0, 'ci-mac no longer resolves a macOS-only test selection')
  assert.match(mac, /id: mac/, 'the Mac selection has no step id for the test step to read')
  assert.ok(
    mac.includes('make -s print-mac-pkgs'),
    'the Mac package set is not asked of the Makefile',
  )
  assert.ok(
    mac.includes('make -s print-mac-select'),
    'the Mac test selection is not asked of the Makefile',
  )

  // THE SELECTION IS DERIVED IN THE JOB (review of PR #776, round 4). It was
  // committed and compared, and the comparison failed on the real Mac because the
  // analysis is the HOST build's: nothing off a Mac can stand in for a Mac's
  // answer. So the Mac derives what it runs, at the start of the job, into build/
  // — build output, never a committed copy.
  assert.ok(
    workflow.includes('- name: Derive the macOS-only test selection'),
    'ci-mac no longer derives its macOS-only selection at the start of the job',
  )
  assert.match(
    block('name: Derive the macOS-only test selection'),
    /run: make mac-selection/,
    'the derivation step does not run the target that writes the selection',
  )
  assert.ok(
    !existsSync(join(ROOT, 'scripts/mac-only-tests.txt')),
    'a committed reachability selection is back: the Mac derives what it runs',
  )
  assert.ok(
    !existsSync(join(ROOT, 'scripts/mac-only-tests-tagged.txt')),
    'a committed tagged reachability selection is back',
  )
  const gitignore = readFileSync(join(ROOT, '.gitignore'), 'utf8')
  assert.match(
    gitignore,
    /^\/build\/\*/m,
    'build/ is not ignored, so the derived selection could be committed',
  )

  // GENERATE BEFORE YOU CHECK (review of PR #776, round 5). Both files are
  // ignored build output, so a `make ci-mac` that checked first exited "does not
  // exist" on a fresh checkout before a single test. The job and the local target
  // must run the same order, or one of them is the untested path.
  const makefile = readFileSync(join(ROOT, 'Makefile'), 'utf8')
  const recipe = (name) => {
    const at = makefile.indexOf(`\n${name}:\n`)
    assert.ok(at > -1, `no ${name} target`)
    return makefile.slice(at, makefile.indexOf('\n\n', at))
  }
  const ciMac = recipe('ci-mac')
  const selectAt = ciMac.indexOf('$(MAC_SELECTION_CMD)')
  const checkAt = ciMac.indexOf('$(MAC_CHECK_CMD)')
  assert.ok(selectAt > -1, 'make ci-mac no longer derives the selection')
  assert.ok(checkAt > selectAt, 'make ci-mac checks the selection before deriving it')
  assert.ok(
    ciMac.indexOf('test -race') > checkAt,
    'make ci-mac runs its tests before the selection it derived is verified',
  )
  assert.ok(
    !ciMac.includes('$(MAKE)'),
    'make ci-mac recurses into make, which runs under -n and is not a dry run',
  )
  const deriveStep = workflow.indexOf('run: make mac-selection')
  const currentStep = workflow.indexOf('run: make mac-check')
  assert.ok(
    deriveStep > -1 && currentStep > deriveStep,
    'ci-mac derives and checks out of the order the local target uses',
  )
  assert.ok(
    currentStep < workflow.indexOf('name: Test (the macOS-only tests'),
    'ci-mac verifies the selection after it starts testing',
  )

  // The Mac runs it with -run, over the packages that hold at least one.
  const macTests = workflow.slice(workflow.indexOf('name: Test (the macOS-only tests'))
  const macTestStep = macTests.slice(0, macTests.indexOf('\n\n'))
  assert.ok(
    macTestStep.includes('-run "$RUN" $PKGS'),
    'the mac test step does not run the derived selection',
  )
  assert.ok(
    macTestStep.includes('steps.mac.outputs.pkgs'),
    'the mac test step does not take the derived package set',
  )
  assert.ok(
    macTestStep.includes('steps.mac.outputs.run'),
    'the mac test step does not take the derived selection',
  )

  // THE TAGGED HALF IS DERIVED TOO (review of PR #776). A nocx_local_ssh-tagged
  // test can reach a darwin implementation just as an untagged one can, and the
  // tagged pass on the Mac is where such a test runs — so the Mac runs the
  // TAGGED selection with the tag, which can only come from its own committed
  // file (the analysis differs: the tag selects which files exist).
  const taggedStep = workflow.slice(
    workflow.indexOf('name: Test (the macOS-only tests, nocx_local_ssh)'),
  )
  assert.ok(taggedStep.length > 0, 'the Mac no longer runs the tagged half of the selection')
  const taggedBlock = taggedStep.slice(0, taggedStep.indexOf('\n\n'))
  assert.ok(
    taggedBlock.includes('-tags gtk3,nocx_local_ssh,nocx_framecheck'),
    'the tagged Mac pass does not pass the tag',
  )
  assert.ok(
    taggedBlock.includes('-run "$RUN" $PKGS'),
    'the tagged Mac pass does not run only its own selection',
  )
  assert.ok(
    taggedBlock.includes('steps.mac.outputs.tagged_pkgs'),
    'the tagged Mac pass does not take its package set from the Makefile',
  )
  assert.ok(
    taggedBlock.includes('steps.mac.outputs.tagged_run'),
    'the tagged Mac pass does not take its selection from the Makefile',
  )
  const macResolve = block('name: Resolve the macOS-only test selection')
  assert.ok(
    macResolve.includes('make -s print-mac-tagged-pkgs'),
    'the mac selection step asks for no tagged package set',
  )
  assert.ok(
    macResolve.includes('make -s print-mac-tagged-select'),
    'the mac selection step asks for no tagged selection',
  )

  // LINUX RUNS EVERYTHING (owner's rule, 2026-11-09): the selection limits what
  // the MAC runs. A test that reaches a platform seam exercises the linux
  // implementation there, and Linux ships too, so the Linux job passes no
  // selection at all — a `-skip` here, or a skip list resolved for it, would be
  // coverage lost on the side that runs the other half of the same code.
  const linux = workflow.slice(workflow.indexOf('\n  ci-linux:'))
  assert.ok(
    !linux.includes('print-mac-select'),
    'ci-linux resolves a mac selection it has no business acting on',
  )
  assert.ok(!/-skip "\$MAC_SKIP"/.test(linux), 'a Linux OS run excludes the macOS-only tests')
  assert.ok(!/MAC_SKIP/.test(linux), 'ci-linux carries a mac skip list')
  assert.ok(!/--skip "\$MAC_SKIP"/.test(linux), 'the Linux repeat excludes the macOS-only tests')
  const ciLinuxScript = readFileSync(join(ROOT, 'scripts/ci-linux.sh'), 'utf8')
  assert.ok(!/MAC_SKIP|-skip/.test(ciLinuxScript), 'scripts/ci-linux.sh can exclude tests')

  // The Mac's repeat follows the Mac's rule.
  assert.ok(
    workflow.includes('--only "$RUN"'),
    'the mac repeat does not run only the macOS-only tests',
  )

  // The Mac lints what Linux cannot see, and nothing else.
  assert.ok(
    !workflow.includes('golangci-lint run ./...'),
    'a whole-tree lint is back on a job; that pass belongs to ci-linux',
  )
  assert.ok(
    workflow.includes('golangci-lint run $(make -s print-darwin-pkgs)'),
    'the mac lint no longer scopes to the darwin packages',
  )
  assert.ok(
    linux.includes('golangci-lint run --build-tags=gtk3 ./...'),
    'ci-linux does not run the whole-tree lint the Mac gave up',
  )

  // No macOS-only test NAME is USED in the workflow — no `-run` list, no
  // `--only`. Prose is exempt and has to be: ci-linux's own comment explains
  // internal/pty with one of these names, and a rule that forbade writing a test
  // name in a sentence would be a rule about comments rather than about
  // selectors.
  const code = workflow
    .split('\n')
    .filter((line) => !/^\s*#/.test(line))
    .join('\n')
  const select = execFileSync('make', ['-s', 'print-mac-select'], {
    cwd: ROOT,
    encoding: 'utf8',
  }).trim()
  for (const name of select.replace(/^\^\(|\)\$$/g, '').split('|')) {
    assert.ok(!code.includes(name), `${name} is written in ci.yml; the selection has one owner`)
  }
})

test('CI runs the changed-spec repeat regression tests', () => {
  const workflow = readFileSync(join(WORKFLOWS, 'ci.yml'), 'utf8')
  const runLines = workflow.split('\n').filter((line) => /^\s+run:/.test(line))
  assert.ok(
    runLines.some((line) =>
      /\bnode --test\s+.*\bscripts\/repeat-changed-specs\.test\.mjs(?:\s|$)/.test(line),
    ),
    'no CI run line runs scripts/repeat-changed-specs.test.mjs',
  )
})

test('changed e2e repeats follow the ordinary run on every chromium leg outside quarantine', () => {
  const workflow = readFileSync(join(WORKFLOWS, 'ci.yml'), 'utf8')
  const job = workflow.slice(workflow.indexOf('  ci-e2e:'))
  assert.match(job, /timeout-minutes: 90/)
  assert.match(job, /shard: \[1, 2\]/)
  assert.match(job, /PROJECT_TOTAL: 2\n\s+SHARD_TOTAL: 2/)
  const repeatAt = job.indexOf('- name: Repeat the specs this pull request adds or changes')
  assert.ok(job.indexOf('scripts/ci-run-logged.sh "e2e-') > -1)
  assert.ok(repeatAt > job.indexOf('scripts/ci-run-logged.sh "e2e-'))
  const step = job.slice(repeatAt, job.indexOf('\n\n', repeatAt))
  assert.match(step, /matrix.project == 'chromium'/)
  assert.match(step, /SHARD_NUMBER: \$\{\{ matrix.shard \}\}/)
  assert.match(step, /SHARD_TOTAL: 2/)
  assert.match(step, /REPEAT_SPECS: \$\{\{ needs.changes.outputs.e2e_specs \}\}/)
  assert.match(step, /run: node scripts\/repeat-changed-specs.mjs/)
  assert.doesNotMatch(step, /ci-run-logged|quarantine/)
})

// ── The Darwin helper a release ships is signed, in both directories ────────
//
// Measured 2026-12-05 (ALX-2936): only the LOCAL darwin helpers were signed,
// and the two published `nocx-helper-*-darwin-*` files left the workflow ad-hoc
// (`Signature=adhoc`, `Identifier=a.out`, `Info.plist=not bound`). Two helper
// generations still serving panes on mac-mini were exactly those published
// bytes, so those panes had no Local Network identity macOS could keep across a
// nightly. Nothing in the workflow said the two directories were one rule; the
// job signed `bin/local` and called the deployable pair "not their question".
//
// These tests read the job boundaries out of the file, because the failure was
// a JOB boundary: which job stages `helper-binaries`, and which artifact the
// build jobs download, are the two facts that decide whether an unsigned darwin
// helper can reach a user.
const releaseBuild = () => readFileSync(join(WORKFLOWS, 'release-build.yml'), 'utf8')

// jobBlocks splits a workflow into `{ name: body }` by its two-space job keys.
function jobBlocks(text) {
  const blocks = {}
  let name = null
  for (const line of text.split('\n')) {
    const key = /^ {2}([a-z][a-z-]*):$/.exec(line)
    if (key) {
      name = key[1]
      blocks[name] = []
      continue
    }
    if (name) blocks[name].push(line)
  }
  for (const key of Object.keys(blocks)) blocks[key] = blocks[key].join('\n')
  return blocks
}

test('the published helper binaries are staged by the job that signs them', () => {
  const jobs = jobBlocks(releaseBuild())
  assert.equal(
    jobs['sign-darwin-helpers'],
    undefined,
    'sign-darwin-helpers must stay merged into build-macos so pre-publish acquires macos-15 once',
  )
  const uploads = /- uses: actions\/upload-artifact@v\d+\n {8}with:\n {10}name: helper-binaries\n/
  const staging = Object.entries(jobs).filter(([, body]) => uploads.test(body))
  assert.deepEqual(
    staging.map(([name]) => name),
    ['build-macos'],
    'helper-binaries must come from the job that signs: an unsigned darwin helper reaching publish is the defect ALX-2936 records',
  )
  assert.match(
    jobs['build-macos'],
    /if: \$\{\{ !inputs\.linux-only \}\}/,
    'build-macos must skip on linux-only so no macos-15 runner is requested',
  )
  assert.match(
    jobs['build-macos'],
    /run: node scripts\/darwin-helper-reuse\.mjs/,
    'the job that publishes the helpers no longer signs them',
  )
  assert.match(
    jobs['build-macos'],
    /name: helper-binaries\n {10}path: helper-dist\/nocx-helper-\*/,
    'helper-binaries must be staged outside dist/ so macos-universal does not duplicate them',
  )
})

test('the signing job signs both helper directories, not only the local one', () => {
  const job = jobBlocks(releaseBuild())['build-macos']
  const script = readFileSync(join(ROOT, 'scripts/darwin-helper-reuse.mjs'), 'utf8')
  assert.match(script, /const variants = \['deploy', 'local'\]/)
  assert.match(script, /'helper-local-hashes\.txt' : 'helper-hashes\.txt'/)
  assert.match(script, /const expected = lookupHash\(hashes, platform\)/)
  assert.match(
    script,
    /command\('codesign', \['--force', '--sign', certificate, '-i', 'dev\.nocx\.helper', bin\]\)/,
  )
  assert.match(script, /verifyDarwinFile\(verifier, certificate, platform, bin\)/)
  assert.match(script, /command\(verifier, \['-certificate-sha1', certificate, path\]\)/)
  assert.match(job, /permissions:\n {6}contents: read\n {4}env:/)
  assert.doesNotMatch(job, /actions: (read|write)/)
  assert.match(job, /name: darwin-helper-store-candidate/)
  const nightly = jobBlocks(readFileSync(join(WORKFLOWS, 'nightly.yml'), 'utf8'))
  assert.match(nightly.build, /darwin-helper-store: true/)
  assert.match(nightly.publish, /permissions:\n {6}contents: write/)
  assert.match(nightly.publish, /input\.beforeDated = \(\) =>/)
  assert.match(nightly.publish, /stageHelperStore\(store, previous,/)
  const signer = jobBlocks(releaseBuild()).sign
  assert.ok(
    signer.indexOf('Include the Darwin helper index') < signer.indexOf('Sign candidate provenance'),
  )
})

test('a Nightly lost to a missing hosted runner re-dispatches instead of publishing nothing', () => {
  // nocx-vh2hr.1.36: runs 48080423529 and 47829109951 lost their whole
  // publication to a macOS queue that never handed over a machine, and the next
  // attempt was a day away. The decision itself is tested in
  // scripts/nightly-runner-retry.test.mjs against those two runs' records; this
  // asserts the job that carries it is wired to run when everything else was
  // skipped, can re-dispatch, and cannot do it by re-running this run.
  const text = readFileSync(join(WORKFLOWS, 'nightly.yml'), 'utf8')
  const nightly = jobBlocks(text)
  const retry = nightly['retry-runner-shortage']
  assert.ok(retry, 'nightly.yml has no retry-runner-shortage job')
  assert.match(
    retry,
    /needs: \[prepare, build, publish, prove-linux, prove-macos\]\n(?: {4}#.*\n)* {4}if: always\(\)/,
    'the retry job must run when the jobs it rescues were skipped or cancelled',
  )
  assert.match(retry, /actions: write/, 're-dispatching a workflow run needs actions: write')
  assert.match(retry, /checks: read/, 'the cancellation reason is a check-run annotation')
  assert.match(retry, /node scripts\/nightly-runner-retry\.mjs plan >> "\$GITHUB_OUTPUT"/)
  assert.match(retry, /gh workflow run nightly\.yml --repo "\$GH_REPO" --ref main/)
  assert.match(retry, /-f dry-run=false -f linux-only=false -f retry-depth="\$NEXT_DEPTH"/)
  assert.match(retry, /if: steps\.plan\.outputs\.exhausted == 'true'[\s\S]*?exit 1/)
  assert.match(
    retry,
    /if: steps\.plan\.outputs\.unpromotable == 'true'[\s\S]*?rebuild-same-sha=true[\s\S]*?exit 1/,
  )
  // A rerun of this run's cancelled jobs would publish bytes under the build
  // instant `validate` already stamped, which is the reason nightly.md records
  // for recovering publication by a fresh dispatch instead.
  assert.doesNotMatch(retry, /rerun/)
  // The bound is data, not a comment: the dispatch carries its own depth.
  assert.match(text, /retry-depth:\n {8}description:.*\n {8}type: string\n {8}default: '0'/)
  assert.match(text, /rebuild-same-sha:\n {8}description:.*\n {8}type: boolean\n {8}default: false/)
  assert.match(
    nightly.prepare,
    /if: \$\{\{ !\(github\.event_name == 'workflow_dispatch' && inputs\.proof-only && !inputs\['rebuild-same-sha'\]\) \}\}/,
  )
  assert.match(
    nightly.prepare,
    /PROOF_ONLY: \$\{\{ github\.event_name == 'workflow_dispatch' && inputs\.proof-only \}\}/,
  )
  assert.match(
    nightly.prepare,
    /REBUILD_SAME_SHA: \$\{\{ github\.event_name == 'workflow_dispatch' && inputs\['rebuild-same-sha'\] \}\}/,
  )
  assert.match(nightly.prepare, /proofOnly: process\.env\.PROOF_ONLY === 'true'/)
  assert.match(nightly.prepare, /actions: read/)
  assert.match(nightly.prepare, /checks: read/)
  assert.match(nightly.prepare, /readRunRecord\(\{/)
  assert.match(nightly.prepare, /previousRun,/)
  assert.match(nightly.prepare, /rebuildSameSha/)
  for (const leg of ['prove-linux', 'prove-macos']) {
    assert.match(
      nightly[leg],
      /github\.event_name == 'workflow_dispatch' && inputs\.proof-only && !inputs\['rebuild-same-sha'\]/,
      `${leg} must not run on proof-only when rebuild-same-sha is also set`,
    )
  }
  assert.match(retry, /RETRY_DEPTH: \$\{\{ inputs\['retry-depth'\] \}\}/)
})

test('a CI job cancelled before its first step is retried once from the completed run', () => {
  // nocx-cl16d: ci-mac on a congested macos-latest ended cancelled with
  // steps: [] and no runner ever assigned, and nothing retried it. The
  // decision itself is tested in scripts/ci-runner-retry.test.mjs; this asserts
  // the companion workflow is wired to the completed run, can re-run a job,
  // comes from the default branch rather than the triggering PR, and never
  // asks GitHub to re-run all failed jobs.
  const text = readFileSync(join(WORKFLOWS, 'ci-runner-retry.yml'), 'utf8')
  const retry = jobBlocks(text)['retry-cancelled-before-start']
  assert.ok(retry, 'ci-runner-retry.yml has no retry-cancelled-before-start job')
  assert.match(text, /^name: CI runner retry$/m)
  assert.match(
    text,
    /^on:\n {2}workflow_run:\n {4}workflows: \[CI\]\n {4}types: \[completed\]$/m,
    'the retry must run when the CI run has completed',
  )
  assert.match(retry, /actions: write/, 're-running a cancelled job needs actions: write')
  assert.match(retry, /checks: read/, 'the cancellation reason is a check-run annotation')
  assert.match(retry, /contents: read/)
  assert.match(retry, /persist-credentials: false/)
  assert.match(retry, /if: \$\{\{ github\.event\.workflow_run\.event != 'workflow_call'/)
  assert.match(retry, /github\.event\.workflow_run\.conclusion != 'success'/)
  assert.match(retry, /github\.event\.workflow_run\.conclusion != 'skipped'/)
  assert.match(
    retry,
    /ref: \$\{\{ github\.event\.repository\.default_branch \}\}/,
    'the retry must execute the default branch script, not untrusted PR code',
  )
  assert.match(retry, /RUN_ID: \$\{\{ github\.event\.workflow_run\.id \}\}/)
  assert.match(retry, /node scripts\/ci-runner-retry\.mjs apply/)
  assert.doesNotMatch(retry, /rerun-failed-jobs/, 'a failed test job must never be retried')
})

test('both build jobs embed the signed helper artifacts', () => {
  const jobs = jobBlocks(releaseBuild())
  const macos = jobs['build-macos']
  assert.match(
    macos,
    /node scripts\/darwin-helper-reuse\.mjs/,
    'build-macos does not sign the darwin helpers before building',
  )
  assert.ok(
    macos.indexOf('node scripts/darwin-helper-reuse.mjs') <
      macos.indexOf('- name: Build universal bundle'),
    'build-macos must sign the helpers before building the bundle that embeds them',
  )
  assert.match(
    macos,
    /name: helper-artifacts-signed/,
    'build-macos does not upload the signed deployable helpers',
  )
  assert.match(
    macos,
    /name: helper-local-artifacts-signed/,
    'build-macos does not upload the signed local helpers',
  )
  const linux = jobs['build-linux']
  assert.match(
    linux,
    /needs: \[validate, helpers, build-macos\]/,
    'build-linux must wait for build-macos on full builds',
  )
  assert.match(
    linux,
    /if: \$\{\{ !inputs\.linux-only \}\}\n\s+uses: actions\/download-artifact@v\d+\n\s+with:\n\s+name: helper-artifacts-signed/,
    'build-linux does not download the signed deployable helpers on full builds',
  )
  assert.match(
    linux,
    /if: \$\{\{ inputs\.linux-only \}\}\n\s+uses: actions\/download-artifact@v\d+\n\s+with:\n\s+name: helper-artifacts\n/,
    'build-linux must download unsigned deployable helpers only when linux-only is true',
  )
  assert.match(
    linux,
    /if: \$\{\{ !inputs\.linux-only \}\}\n\s+uses: actions\/download-artifact@v\d+\n\s+with:\n\s+name: helper-local-artifacts-signed/,
    'build-linux does not download the signed local helpers on full builds',
  )
  assert.match(
    linux,
    /if: \$\{\{ inputs\.linux-only \}\}\n\s+uses: actions\/download-artifact@v\d+\n\s+with:\n\s+name: helper-local-artifacts\n/,
    'build-linux must download unsigned local helpers only when linux-only is true',
  )
  assert.match(
    jobs['sign'],
    /if: \$\{\{ !inputs\.linux-only \}\}/,
    'sign must remain skipped on linux-only runs',
  )
  assert.match(
    jobs['sign'],
    /needs: \[validate, helpers, build-macos, build-linux\]/,
    'sign must wait on validate, helpers, build-macos, and build-linux',
  )
  assert.match(
    jobs['sign'],
    /hashes\/signed\/helper\$\{sfx\}-hashes-signed\.txt/,
    'sign compares the embedded helpers against something other than the signed hashes',
  )
})

test('build-macos builds the frontend before importing the signing identity', () => {
  const macos = jobBlocks(releaseBuild())['build-macos']
  const setupNode = macos.indexOf('- uses: actions/setup-node@v7')
  const buildFrontend = macos.indexOf('- name: Build frontend')
  const importKey = macos.indexOf('- uses: ./.github/actions/macos-signing-identity')
  const signHelpers = macos.indexOf('node scripts/darwin-helper-reuse.mjs')
  const buildBundle = macos.indexOf('- name: Build universal bundle')

  assert.ok(setupNode > -1, 'build-macos no longer sets up Node')
  assert.ok(buildFrontend > -1, 'build-macos no longer builds the frontend')
  assert.ok(importKey > -1, 'build-macos no longer imports the signing identity')
  assert.ok(signHelpers > -1, 'build-macos no longer signs the darwin helpers')
  assert.ok(buildBundle > -1, 'build-macos no longer builds the universal bundle')
  assert.equal(
    buildFrontend,
    macos.lastIndexOf('- name: Build frontend'),
    'build-macos must build the frontend once',
  )
  assert.ok(setupNode < buildFrontend, 'build-macos must set up Node before building the frontend')
  assert.ok(
    buildFrontend < importKey,
    'build-macos must build the frontend before importing the Developer ID key so npm lifecycle scripts cannot access codesign',
  )
  assert.ok(
    importKey < signHelpers && signHelpers < buildBundle,
    'build-macos must import the Developer ID key and sign the helpers before building the bundle',
  )
})

test('the helper build carries no per-commit VCS stamp', () => {
  const makefile = readFileSync(join(ROOT, 'Makefile'), 'utf8')
  const definition = makefile.slice(makefile.indexOf('define build_helper_artifacts'))
  const line = definition
    .split('endef')[0]
    .split('\n')
    .find((l) => l.includes('$(GO) build'))
  assert.ok(line, 'build_helper_artifacts no longer builds with $(GO) build')
  assert.match(
    line,
    /-buildvcs=false/,
    "the helper build re-acquired Go's VCS stamp: every commit would then be a new darwin code identity",
  )
})

// ── A cheap refusal spends no runner-minutes on the expensive jobs ───────────
//
// Measured 2026-12-12 (ALX-3842): a pull request's lockfile named the owner's
// private Nexus, ci-pipeline said so in 1.4 minutes, and the eight ci-e2e legs
// had already started — 21–27 minutes each, ~185 runner-minutes spent proving
// what the cheap job had answered. The dependency is what makes that
// impossible, and it is one line that a future edit can quietly delete, so the
// wiring itself is asserted here rather than trusted to a comment.
test('ci-e2e starts only after the cheap invariants pass', () => {
  const workflow = readFileSync(join(WORKFLOWS, 'ci.yml'), 'utf8')
  const job = workflow.slice(workflow.indexOf('  ci-e2e:'))
  assert.match(job.slice(0, 400), /^ {4}needs: \[changes, ci-pipeline\]$/m)

  // The product suites keep running beside ci-pipeline rather than behind it:
  // their own result is the signal, and waiting would only delay the answer.
  for (const name of ['ci-mac', 'ci-backend', 'ci-linux', 'ci-frontend']) {
    const blocks = jobBlocks(workflow)
    assert.match(blocks[name], /^ {4}needs: changes$/m, `${name} gained a dependency`)
  }
})

// The gate is only cheap while nothing has installed ahead of it: `npm ci` is
// what a private registry kills, and the job's own `Executable invariants` step
// installs before it checks anything (measured on PR #1118's merge, ALX-3878).
// So the order here is functional, not cosmetic, and it is asserted rather than
// left to the comment above the step.
test('ci-pipeline refuses a lockfile before anything installs from it', () => {
  const workflow = readFileSync(join(WORKFLOWS, 'ci.yml'), 'utf8')
  const job = jobBlocks(workflow)['ci-pipeline']
  assert.match(job, /run: node scripts\/check-lockfile-registry\.mjs/)
  assert.match(job, /scripts\/check-lockfile-registry\.test\.mjs/)

  const gate = job.indexOf('- name: Lockfiles resolve from sources a runner can reach')
  assert.ok(gate !== -1, 'ci-pipeline lost the lockfile registry step')
  for (const later of ['- uses: actions/setup-go@v7', '- name: Executable invariants']) {
    const index = job.indexOf(later)
    assert.ok(index !== -1, `ci-pipeline lost ${later}`)
    assert.ok(
      gate < index,
      `the lockfile gate runs after ${later}, so npm ci reaches a private registry first`,
    )
  }
  assert.match(
    job.slice(gate),
    /^ {6}- name: Executable invariants$/m,
    'the step the gate guards is no longer named the same, so the order is unproven',
  )
})

// ── The commit hook judges the index, because the index is what ships ────────
//
// Measured 2026-12-12 (ALX-3859): a lockfile staged with the owner's Nexus and
// then fixed on disk WITHOUT restaging it was committed with the Nexus in it,
// and the hook passed, because the hook read the working tree. The gate is one
// line in `.githooks/pre-commit`, so the wiring is asserted here: deleting the
// call, or dropping `--staged`, fails this test instead of silently reopening
// the hole the reviewer reproduced.
const LOCKFILE_GATE = /^host_gate "[^"]+" (node scripts\/check-lockfile-registry\.mjs(?: --\w+)?)$/m
const CLEAN_LOCKFILE = '{"lockfileVersion":3,"packages":{}}'
const NEXUS_LOCKFILE =
  '{"lockfileVersion":3,"packages":{"node_modules/x":{"version":"1.0.0",' +
  '"resolved":"https://nexus.inside.shady2k.ru/repository/npm/x/-/x-1.0.0.tgz"}}}'

function stagedLockfileCheckout() {
  const root = mkdtempSync(join(tmpdir(), 'pre-commit-lockfile-'))
  const write = (name, text) => {
    mkdirSync(dirname(join(root, name)), { recursive: true })
    writeFileSync(join(root, name), text)
  }
  write('package-lock.json', CLEAN_LOCKFILE)
  write('frontend/package-lock.json', CLEAN_LOCKFILE)
  // The hook's own command line needs the script at the path it names.
  mkdirSync(join(root, 'scripts'), { recursive: true })
  copyFileSync(
    join(ROOT, 'scripts/check-lockfile-registry.mjs'),
    join(root, 'scripts/check-lockfile-registry.mjs'),
  )
  const git = (...args) =>
    execFileSync('git', args, { cwd: root, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] })
  git('init', '-q')
  git('add', '.')
  git('-c', 'user.email=gate@example.com', '-c', 'user.name=gate', 'commit', '-q', '-m', 'clean')
  // The commit's own case: staged with the Nexus, fixed on disk, not restaged.
  write('package-lock.json', NEXUS_LOCKFILE)
  git('add', 'package-lock.json')
  write('package-lock.json', CLEAN_LOCKFILE)
  return root
}

test('the commit hook refuses a staged lockfile the working tree hides', () => {
  const hook = readFileSync(join(ROOT, '.githooks/pre-commit'), 'utf8')
  const call = hook.match(LOCKFILE_GATE)
  assert.ok(call, 'the lockfile gate is not invoked from .githooks/pre-commit')
  assert.equal(
    call[1].split(/\s+/).pop(),
    '--staged',
    'the hook reads the working tree: a lockfile fixed after `git add` is not what it judges',
  )

  const root = stagedLockfileCheckout()
  const [binary, ...argv] = call[1].split(/\s+/)
  const run = (args) => spawnSync(binary, args, { cwd: root, encoding: 'utf8' })

  // The working tree is clean, so only the stale index can fail the staged run.
  assert.equal(run(argv.filter((arg) => arg !== '--staged')).status, 0)
  const refused = run(argv)
  assert.equal(refused.status, 1, 'the hook passed a commit whose index names the private host')
  assert.match(refused.stderr, /package-lock\.json: https:\/\/nexus\.inside\.shady2k\.ru/)
})
