# Native destination fixture checkpoint

## Prepared evidence path, not execution authority

The [destination developer harness](../../tools/destination-qualify/README.md) and
offline packager now prepare a self-contained Linux amd64/arm64 qualification bundle.
It exercises only bounded inert destination fixtures through public admission,
Receive and direct Stage. Cross-build/archive/unit-test success is not native
qualification and never opens the coordinator's empty admitted set.

This checkpoint is separate from the completed [Mac capture checkpoint](handoff-native-qualification.md).
Do not repeat that disk/fixture loop, relabel old receipts or infer native destination
eligibility from source capture evidence. No actual operator root is selected by
this document, packaging, a hostname or the active tool harness.

## Operator-selected prerequisites

Before any native invocation, the operator must select:

- The exact separately checksum-verified bundle, native Linux architecture and its
  unchanged regular members. Only the native bundled ELF is invoked, not a received
  helper/source/application command or a binary mixed from another bundle.
- One pre-existing, empty, physical private owner0700 directory on the intended
  candidate filesystem, outside the extracted bundle. No selected root is created,
  chmodded, emptied or discovered automatically. Nonempty/unsafe/unsupported roots
  refuse without recursive inspection or fallback.
- Exact `xfs` or `btrfs` profile and explicit quiescence/stable administration for
  admission metadata. Missing evidence is a blocker, not permission for sudo, mount
  changes, storage-option changes, package/tool installation or another root.

The dedicated-root emptiness rule belongs to this harness, not general destination
admission. Candidate details are authoritative in [destination](../architecture/handoff-destination.md)
and [Btrfs](../architecture/handoff-btrfs.md) contracts. Resource observations are
snapshots, not reservations for the suite or guarantees against ENOSPC/EDQUOT.

## Default preflight, then separately confirmed fixtures

The native ELF with explicit root/profile/quiescence defaults to preflight. It checks
compiled source binding, exact bundle/current-image identity, fixed fixture list,
native root/backing/resource profile and emptiness, and closes all inspections.
It writes no run/workspace. Success is `preflight_only_no_fixtures_run`, never tests.
Normal metadata reads can update atime.

Only a separate explicit `--run` with exact reviewed root identity and current
destination/staging policy digests creates one owned random `dq-*`. Root identity
is a sample, not permanent token or path reservation; native preflight repeats and
the reopened root is bound before mkdir. Every fixture root lives inside that run,
uses its own current RootRef/approval, and public staging performs its normal checks.

The fixed eight outcomes are admission, TS Receive, direct Python Stage, wrong-header
and wrong-grant refusal, truncated/trailing partial retention, and deliberate replay
refusal against a known successful fixture. Source bytes are inert; no Git, SSH,
original repository, application install/build/test/setup/migration or account/config
operation occurs. This is not an actual Mac-to-SSH roundtrip.

## Evidence, interruption and cleanup

Require all expected outcome names/statuses, matching source/binary/policy/profile
identity, successful process exit and independent verified cleanup. A complete-looking
JSON report without successful exit is not acknowledged evidence. Passing says only
`fixtures_passed_pending_owner_review`; operator/owner review remains separate.

The separate [offline evidence reviewer](../../tools/destination-evidence-review/README.md)
checks a supplied report against explicit source/binary/policy, root and platform
expectations plus separately observed successful process exit. It requires the
complete closed schema, all eight ordered passing outcomes and the report's verified
cleanup assertion. It reads no native root and runs no fixture or helper. Its
`consistent_pending_owner_review` result checks consistency only: supplied identities,
exit status and cleanup assertions are not authenticated or independently observed.
Do not derive expected identities from the same untrusted report or treat that result
as acceptance, current root suitability or execution authority.

Cleanup begins only after fixture calls return. It validates the entire bounded known
run against retained creation/trusted fixture-evidence identities, names, permissions,
types, device and mount IDs before any deletion. Unknown/substituted entries, mounts,
links or unsupported interrupted publication states retain the run. Bottom-up
descriptor cleanup rechecks bindings and removes only the exact owned run, not the
selected parent/siblings/private data/product workspaces or global caches.

Signals request cooperative cancellation; work/cleanup/reporting fit a15-minute
watchdog budget under ordinary conditions. Native calls are not universally
interruptible. Watchdog exit124 can leave no complete report and a retained run.
No concurrent deletion occurs while an API call is active. After retention, the
selected root is nonempty and subsequent invocation refuses—never automatic resume,
garbage collection, lock breaking or deletion by age.

## Remaining acceptance

Prepared archives and parent unit/static checks are recorded in canonical delivery
evidence, with their actual identities and retained locations—not private paths in
this reusable plan. An actual selected environment's native report has not been
supplied merely because packaging is available. Separate review must assess exact
kernel/profile, source/binary match, all outcomes, no missing/skipped evidence,
cleanup and any limitations before recording native checkpoint acceptance.

Even a reviewed pass would not automatically authorize source export, open public
coordinator execution, qualify a helper/transport/SSH adapter, deliver Collect or
complete ARC-0060/0061. Preserve existing IDs, receipts and unrelated work. No
installation, commit, deployment or global configuration change follows implicitly.

[Plans index](index.md) · [Remote handoff plan](remote-handoff.md)
