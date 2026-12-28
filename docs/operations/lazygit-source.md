# Lazygit source maintenance

## Provenance and local changes

[`third_party/lazygit.source.json`](../../third_party/lazygit.source.json) is the
authoritative repository/tag/commit, Go module sums, archive checksum, import rules
and ordered patch index. The source is a complete normalized Go module-zip snapshot,
not a byte-identical export of the complete upstream Git tree. No source files are
excluded; executable bits are retained while file modes normalize to 0644/0755.

The carried module keeps its original import path. Root `go.mod` uses a local replace;
root application code and Git history are not replaced by the upstream repository.
Keep [MIT](../../third_party/lazygit/LICENSE) and all in-tree notices. No new license
is inferred for original Yggdrasil code. Integration changes are maintained locally.
The indexed patch removes upstream's contribution guide, PR template and agent PR
notice/refusal rules; those contribution policies do not govern this Yggdrasil checkout.

The indexed consolidated patch contains the neutral read service and optional
reviewed lifecycle/session interface, isolated returning bootstrap/configuration,
immutable policy, inventory/switch and raw-mutation guards, source-safe branch actions,
explicit-review input, reader cancellation/join ownership, editor-worker routing and
their tests. Nil embedding services preserve standalone upstream behavior.

**Removal condition:** replace local hooks only when a reviewed upstream/library seam
provides the same boundaries and regression behavior. An upstream version bump alone
does not justify dropping isolation, identity, refusal, worker or shutdown checks.
Review each local change when updating the pin; replay and rerun relevant tests.

## Reproduce and record patches

Use the pinned archive in the shared Go module cache; the maintenance helper does not
download source or modify that cache. `make check-vendor` explicitly retrieves the
declared upstream module with the local toolchain if the archive is absent.

```sh
make check-vendor VENDOR_SCRATCH_ROOT=/verified/disk-backed/scratch-parent
# After intentional local source edits:
make record-vendor-patch VENDOR_SCRATCH_ROOT=/verified/disk-backed/scratch-parent
```

The helper checks the archive checksum, refuses non-regular/unsafe members, replays
indexed patches into an owned temporary tree and compares every file/content/mode
with the carried source. It refuses drift and missing patches. Patch recording uses
an owned synthetic Git index, never commits/stages the application checkout, and
captures additions, deletions, ignored files and binary changes.

Do not edit the shared module cache or hand-maintain a second pristine source copy.
For an upstream update, select and verify the new artifact, amend the manifest and
reconcile/re-record changes deliberately; import refuses an existing destination.

## Validation

Use Go 1.27+, Just, Python 3 and Git. Root `go test ./...` does **not** test the nested
module. `make check` covers vendor replay, all root packages, the nested upstream short
unit suite and Python maintenance tests; `make check-git-ui` runs the nested suite.
Upstream e2e is separate, not implied by its short unit checks.

For agent/CI runs, use unique verified disk-backed HOME/XDG/TMPDIR/GOTMPDIR roots,
reuse shared Go caches, register interruption cleanup and wait for owned children
before removing the exact run. Set `GOTOOLCHAIN=local` to avoid toolchain provisioning.
Keep fixture output and logs bounded; upstream e2e defaults need separate inspection
because ordinary defaults put results under the source tree.

For a verified, private disk-backed run directory whose child directories already
exist, explicitly select the integration harness's output and child HOME:

```sh
export LAZYGIT_TEST_RESULTS_DIR="$run/results"
export LAZYGIT_TEST_HOME="$run/home"
export TMPDIR="$run/tmp" GOTMPDIR="$run/go-tmp"
export XDG_CONFIG_HOME="$run/config" XDG_STATE_HOME="$run/state"
export XDG_CACHE_HOME="$run/cache" XDG_DATA_HOME="$run/data"
export XDG_RUNTIME_DIR="$run/runtime"
just e2e commit/commit
```

The harness forwards only these explicit temporary/XDG paths to fixture and app
children. Configured paths must be absolute and nonempty; invalid values refuse
before build/fixture work rather than silently falling back. The harness does not
prove disk backing, ownership or free space: the caller must verify those, supervise
detached descendants, wait for them and remove only the owned run. Unset overrides
preserve the upstream defaults. Fixture Git configuration remains explicit; arbitrary
host Git controls and credentials are not inherited. Upstream e2e starts standalone
`app.Start`, not embedded Yggdrasil, so it cannot substitute for combined native PTYs.

**Native qualification must not export `GIT_*` controls into the application or root
test process**, even empty ones or configuration-isolation settings. Native mutation
intentionally refuses those inherited controls. Use owned HOME/configuration and
fixture-local Git settings; any extra environment for direct fixture Git commands
must stay separate from the app/test environment. A refusal caused by a contaminated
launcher is not evidence of a saved-plan identity regression.

The existing permission-refusal fixture expects child `umask 022` so a deliberately
unsafe 0644 file remains unsafe; keep the owned parent directory private. Verbose
serialized checks provide bounded diagnosis of the long core suite:

The combined handoff fixtures have additional temporary-storage requirements:
`TMPDIR` must be physically beneath the effective isolated
`$XDG_CACHE_HOME/agent-test-runs/`. With the selected Go toolchain, `testing.T.TempDir`
uses `GOTMPDIR`, so keep `GOTMPDIR` equal to or beneath `TMPDIR`, not a sibling.
Keep run names and directory nesting short; Unix socket fixtures have path limits.

The legacy attachment guard retains its finite 16,384-node metadata budget. Deep
fixture ancestors can legitimately exhaust it, including on the pre-merge baseline.
When one temporary layout cannot satisfy both fixture families, run the affected
packages separately with their appropriate verified disk-backed layouts and record
that per-package coverage explicitly. Do not skip tests, raise the production cap,
or describe a failed single-invocation aggregate as passing.

```sh
(umask 022; GOFLAGS='-mod=readonly -p=1 -v' make check VENDOR_SCRATCH_ROOT="$TMPDIR")
```

For race checks, `GORACE=atexit_sleep_ms=0` removes only race-runtime exit sleeps from
helpers, not instrumentation/assertions. Native PTY acceptance and changed upstream
e2e/race cases are separate gates. Exact completed commands/results/limits belong
to the owning project tickets, not a second release ledger here.

## Development is not installation

Build with `make build`; plain `make` and `make install` replace an installed payload.
Do not change Arcana selection, existing lazygit/Ygg settings, launchers or live
sessions merely to test the source. Final unified-app packaging and rollout require
their own qualification, explicit approval and rollback record.

[Preview guide](../guides/git-ui.md) · [Architecture](../architecture/git-ui.md) · [Operations index](index.md)
