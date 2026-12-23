# Fixture-only Mac qualification launcher

This developer helper is **not `ygg`**, an installer or a source-handoff command.
It launches only a pinned synthetic test suite and never changes capture admission.
Archived bundles contain the earlier disabled-gate source; current Darwin arm64 API
availability came from a later explicit owner-selected source change. See the
[qualification checkpoint](../../docs/plans/handoff-native-qualification.md).

## Prepared binary bundle

An operator bundle contains native arm64/amd64 launchers and capture fixture test
binaries, an architecture selector, source-input identity, checksums and notices.
The launcher needs no Go, Python or developer-tool installation on the Mac.
Cross-building the bundle on Linux is not native qualification; the Mac-specific
preflight/fixtures subsequently passed the scoped operator ARM report. Old artifacts,
their false-gate metadata and test IDs stay unchanged. The historical packager
refuses enabled source; do not relabel new API tests as that old qualification.

After verifying the archive's separately supplied SHA-256 and extracting to a new
owned directory, `./qualify-macos` performs preflight only. It creates no fixtures.
Only explicit `./qualify-macos --run` permits a unique owned synthetic run.

Preflight refuses wrong OS/architecture, translated execution, root/sudo, damaged
or mismatched bundle members, unsafe ownership, and unproven cache storage. The
runner checks compiled-in fixture/source/test bindings, not a peer-supplied program
path. Checksums detect corruption/substitution; they are not publisher signatures,
notarization or a complete source/security audit. Stop on macOS security blocks;
do not automatically remove security attributes or disable OS protections.

## Storage and execution

- Use `${XDG_CACHE_HOME:-$HOME/.cache}/agent-test-runs` with a unique `yc-*` directory.
  Read-only bounded `diskutil` metadata must positively establish physical APFS/HFS
  backing before fixture creation. Disk images, RAM/virtual/unproven backing and
  unknown schemas refuse, not fall back to `/tmp`. This trusts host OS reporting,
  not a hypervisor-proof hardware claim.
- Query detailed metadata only for selected containers/stores. If a selected store
  or whole reports the known `Unknown` classification, one bounded physical-disk
  inventory supplies exact whole-disk ID membership; unrelated inventory details
  are ignored and never returned or queried further. No serials, credentials,
  accounts or volume names are retained.
- Isolate HOME/XDG/TMPDIR/GOTMPDIR and child environment. No Go/build/network/Git/SSH,
  real-repository operation, profile load, installer or production activation occurs.
- Launch one fixed test binary/argument vector in an owned process group. A single
  Wait4 owner signals only while the direct child remains unreaped; there are no
  post-reap destructive signals or name/PID scans. This is not a hostile process
  escape sandbox; the pinned suite has no subprocess launcher.
- Retain at most 128 KiB per output channel, bound lines/outcomes and duration, and
  require the complete expected root-test results. Every skip/missing/truncated
  result is incomplete, never silently accepted.
- Remove only the exact newly owned directory after positive child teardown and
  current directory identity checks. Unknown teardown/identity or cleanup failure
  retains that run for review; never remove another session or shared cache root.

The launcher writes one bounded JSON report to stdout. A successful preflight says
`preflight_only_no_tests_run`; a passing fixture run says
`fixtures_passed_pending_owner_review`. Neither enables capture. Exit 3 denotes
incomplete evidence, 1 failure, and 130 interruption; inspect cleanup separately.

## Development checks and limits

Linux tests use synthetic manifests/plists, mocked Mac platform/execution and only
the current Go test binary for owned-process cancellation tests. No native Mac
behavior is claimed by those tests. Privilege-only branches may skip and must be
reported. The runner's disk proof uses `BusProtocol`, not the terminal display label
`Protocol`, and canonical typed `WholeDisk` (legacy `Whole` is accepted only when
typed and consistent). `Unknown` is never accepted from an Apple Fabric name,
device number or missing field alone: it additionally requires membership in the
OS `diskutil list -plist physical` `WholeDisks` list. Explicit virtual/image/RAM,
contradictions, missing or malformed classifications and unlisted IDs refuse.
The optional inventory is parsed once per verification with at most 64 valid,
unique whole-disk IDs and at most 19 total bounded metadata queries. Unsupported
actual schemas still stop preflight conservatively; no storage-check bypass exists.

Prepare bundles only from reviewed source inputs, using a pinned existing compiler,
offline modules and owned disk-backed build outputs. Pin fixture hashes/source
identity/test roots in each architecture's runner and independently verify archive
contents. Keep distribution notices; no account, source transfer, signing/notarization,
global configuration or public-enablement action is implied by building this helper.
