# Native Mac capture qualification checkpoint

## Current gate

The [capture contract](../architecture/handoff-capture.md) includes a Darwin candidate
implemented with pinned `golang.org/x/sys v0.51.0`. It is **not publicly enabled**:
`platformQualified` is false on Darwin, and public inspection/capture return
unsupported. Native fixtures can call the private engine only from tests.

Apple Silicon and Intel test binaries compile on Linux. Neither has run on a Mac.
No source edit, fixture opt-in, build success, Linux test result or agent review
automatically supplies native evidence, user acceptance or a production grant.

## Permission and environment prerequisites

Execution is a separate explicitly selected fixture-only action on an actual Mac.
Do not transfer source or test binaries, inspect private profiles, install tools,
change accounts or activate Yggdrasil merely because this page exists.

An operator must first establish:

- The selected native checkout/candidate bytes and ownership, with unrelated WIP
  preserved. No Git reset/stash/commit/push or broad sync is implied.
- Actual macOS version, architecture, ordinary local filesystem and existing trusted
  Go compiler. Building this branch requires Go 1.26+; `GOTOOLCHAIN=local` is mandatory
  for the check, and missing compiler/modules are blockers, not installation permission.
- A unique positively owned **disk-backed** run below the operator's cache test-run
  root, available space, and isolated HOME/XDG/TMPDIR/GOTMPDIR. Reuse existing verified
  disk-backed Go build/module caches; never use RAM-backed bulk fixture/build roots.
- Bounded output/deadlines, one Go owner, at most two Go jobs/test-parallel slots,
  exact teardown after owned children stop on success/failure/catchable interruption,
  and a cleanup failure report preserving the test exit status.

The session's Linux runner uses Linux-specific storage probes and source paths;
it is **not** a Mac runner. Use a separately reviewed native runner, not an unedited
copy. Framework-managed fixture cleanup does not replace compiler-output cleanup.

## Candidate test invocation contract

### Self-contained fixture bundle

A [qualification launcher](../../tools/capture-qualify/README.md) is now prepared
for a standalone binary bundle. It needs no Go/Python installation on the Mac.
Verify its separately supplied archive SHA-256, extract to a new owned folder, and
use `./qualify-macos` for read-only preflight. `--run` is separate explicit fixture
permission; no real repository, app installation or production gate is involved.

The launcher checks actual native platform, member/source/suite identity and physical
APFS/HFS cache backing, isolates the run, bounds output/children and checks exact
cleanup. OS metadata proof is fail-closed and still awaiting actual Mac execution.
Its own compiled macOS minimum can be newer than the project's Go minimum; inspect
bundle metadata and do not upgrade/install or bypass OS security automatically.
Return its JSON report; skips, missing results, truncation and cleanup failures need
review, not automatic source enablement. Packaging/guard checks on Linux are not a
native fixture result.

### Existing-toolchain alternative

The following is the command a reviewed native runner should execute, **not a
standalone setup/cleanup script**. It assumes the runner already verified and created
the owned `RUN` subdirectories, selected pre-existing disk caches, and registered
child/artifact cleanup. Do not substitute arbitrary paths or enable network fallback.

```sh
: "${RUN:?owned disk-backed run required}"
: "${GOCACHE:?existing verified disk-backed Go build cache required}"
: "${GOMODCACHE:?existing verified module cache required}"
env YGG_CAPTURE_NATIVE_TEST=1 GOTOOLCHAIN=local GOENV=off GOWORK=off \
  GOPROXY=off GOSUMDB=off GONOPROXY=none GOPRIVATE=none \
  GOFLAGS='-mod=readonly -buildvcs=false -p=2' GOMAXPROCS=2 CGO_ENABLED=0 \
  HOME="$RUN/home" XDG_CONFIG_HOME="$RUN/config" XDG_STATE_HOME="$RUN/state" \
  XDG_CACHE_HOME="$RUN/cache" TMPDIR="$RUN/tmp" GOTMPDIR="$RUN/tmp" \
  GOCACHE="$GOCACHE" GOMODCACHE="$GOMODCACHE" \
  go test -json -count=1 -timeout=120s -parallel=2 ./internal/handoff/capture
```

The test environment opt-in exercises private candidate functions with owned
fixtures. It **does not** change the public qualification constant or enable a
real repository operation. Without the opt-in, candidate fixture tests skip; that
is not native candidate qualification. Native race checking is separate and must
not trigger installation of a C compiler or developer tools.

## Required evidence and stop conditions

Record exact input revision/content, Go/macOS versions, architecture/filesystem,
command/environment scope, tests/results/skips, and owned process/artifact cleanup.
Fixtures cover read-only/executable source, exact policy/exclusions, static unsafe
leaves before open, regular-file replacement before any bytes, held-descriptor reads,
root/directory/file/hash drift, two full passes, limits, cancellation and no partials.
They never execute fixture source, create a listener or touch a private store.

Review every skip: long socket paths, filesystem permission-bit behavior, unavailable
descriptor enumeration and privilege-only ownership coverage are not passing cases.
Do not use privileged or uncontrolled device substitution to manufacture evidence.
Stop on unexpected source access, unstable/unsafe observations, cleanup failure,
wrong platform/root, missing tooling or incompatible OS behavior.

The Darwin precheck/open/handle-validation window is deliberately documented; these
tests cannot prove Linux O_PATH-style exclusion of special-file handlers during
noncooperating concurrent replacement. The supported contract requires owned,
quiescent, ordinary source trees and does not promise an adversarial sandbox.

Only after native evidence and limits are reviewed may the owner authorize a small
source change enabling public Darwin capture. Leave the gate false on failure,
missing evidence or unresolved skips. Native capture still does not complete Start,
SSH transfer, payload/recovery/apply integration or the overall outcome.

[Plans index](index.md) · [Capture contract](../architecture/handoff-capture.md)
