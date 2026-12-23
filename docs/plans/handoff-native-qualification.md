# Native Mac capture qualification checkpoint

For the new explicit-root Linux **destination** harness, use the separate
[destination checkpoint](destination-native-qualification.md). This page preserves
the Mac capture checkpoint and does not request a repeat of its completed loop.

## Current architecture admission

The [capture contract](../architecture/handoff-capture.md) includes the Darwin
backend implemented with pinned `golang.org/x/sys v0.51.0`. After native ARM evidence
review, the owner selected the small API-enable change: `platformQualified` now
admits **Darwin arm64 only**. Public inspection/capture retain all original input,
approval, identity, permission, byte and stability checks. No actual repository,
profile, transport, app install or automatic source operation is selected by this.

Apple Silicon and Intel test binaries compile on Linux. An operator-supplied ARM
report has now passed the exact candidate fixture suite on macOS 26.7.2 / Darwin
25.6.0, physical-backed APFS, with all 16 expected top-level tests, no skips/failures/
missing results and verified child/run cleanup. Its source/suite identity was reviewed
against the retained bundle and current source inputs. This qualifies that bounded
fixture checkpoint, not Intel, every Mac/filesystem or public production access.
Intel remains compile-only and public Intel calls still return unsupported. There
is no need to repeat the passed ARM disk check. The enablement changed admission
and tests/comments, not the qualified engine. New public API equivalence/guard tests
are cross-compiled, not claimed as newly executed native assertions.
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

Archived qualification bundles and receipts describe the earlier **closed-gate**
source and remain immutable. Their successful run did not enable source by itself;
the later explicit source change did. Do not rebuild those bundles from enabled
source and label them as the old evidence. The historical packager deliberately
requires closed-gate input. Current public API tests belong to normal bounded
development/integration, not another prerequisite disk-diagnostic loop.

### Self-contained fixture bundle

A [qualification launcher](../../tools/capture-qualify/README.md) is now prepared
for a standalone binary bundle. It needs no Go/Python installation on the Mac.
Verify its separately supplied archive SHA-256, extract to a new owned folder, and
use `./qualify-macos` for read-only preflight. `--run` is separate explicit fixture
permission; no real repository, app installation or production gate is involved.

The launcher checks actual native platform, member/source/suite identity and physical
APFS/HFS cache backing, isolates the run, bounds output/children and checks exact
cleanup. The corrected OS metadata proof and candidate fixtures passed the reviewed
ARM report described above; other environments and public enablement are separate.
Native operator feedback exposed canonical `WholeDisk` plus Apple Fabric's `Unknown`
classification. The corrected proof requires independent OS physical-whole-disk
membership for this known ambiguity, never a hardware-name exemption; unrelated
inventory details are not retained. A superseding bundle must be reverified and
run through preflight; feedback about the older rejected bundle is not a fixture pass.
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

The test environment opt-in exercises private/current API fixtures with owned
files. It **does not** change the public architecture constant or enable a real
repository operation. Without the opt-in, filesystem fixture tests skip; that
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

The owner-selected ARM API source change followed the evidence review above.
For any further architecture enablement, review native evidence/limits first and
keep unqualified architectures unsupported on missing evidence or unresolved skips.
Capture API availability still does not complete Start,
SSH transfer, payload/recovery/apply integration or the overall outcome.

[Plans index](index.md) · [Capture contract](../architecture/handoff-capture.md)
