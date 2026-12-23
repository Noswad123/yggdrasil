# Explicit-root destination qualification bundle

This developer tool is not `ygg`, an installer, an SSH client or a production send
command. It exercises native destination admission/receive/staging only on inert
owned fixtures. It never opens the coordinator's empty qualification gate.

## Operator contract — not executed during bundle preparation

Verify the separately supplied archive SHA-256, then extract to a new safely owned
directory. Keep the exact bundle together; do not mix architectures or edit files.
Use only the native `qualify-linux-amd64` or `qualify-linux-arm64` ELF. No Go, Python,
tool installation, privilege acquisition or security-protection override is needed.

Select a **pre-existing empty physical directory, owned by you with exact0700 mode**,
outside the extracted bundle, on the candidate filesystem. The tool does not create,
chmod, empty, repair or select this root for you. Ancestors must satisfy destination
admission policy. The exact profile must be `xfs` or `btrfs`; there is no fallback.

```text
./qualify-linux-amd64 --root ABSOLUTE_EMPTY_PRIVATE_ROOT --profile btrfs --quiescent
```

This defaults to read-only preflight: bundle/source/current-image consistency,
native profile/backing/resource admission and empty-root checks. It creates no run
or workspace; ordinary metadata reads can update access times. `--quiescent` is
required even for admission preflight, not inferred from ownership or emptiness.
Success is `preflight_only_no_fixtures_run`, not fixture or final product acceptance.

Unsupported kernels/ABIs/topologies/options/features, wrong profile, privilege/root
execution, unsafe members/roots, missing metadata, nonempty selected root or changed
identity refuse. Do not retry by bypassing proof, using sudo, changing storage flags,
installing tools or redirecting to `/tmp`, memory/network filesystems or another root.

Only after reviewing preflight's root/policy observations, explicit fixture writes
use those exact current values:

```text
./qualify-linux-amd64 --root ABSOLUTE_EMPTY_PRIVATE_ROOT --profile btrfs --quiescent --run --confirm-root ROOT_ID --confirm-destination-policy DIGEST --confirm-staging-policy DIGEST
```

Use the arm64 name on native arm64. There is no architecture wrapper, arbitrary
binary/test selection or environment-selected backend. Root ID is a sample, not
permanent identity or a reservation; writers/administration must remain stable.
Preflight is repeated before effects. Capacity is sampled, not reserved for the
whole suite, and each public fixture admission/stage rechecks its own resources.

## Owned run, evidence and cleanup

Run mode exclusively creates one random `dq-*` under the selected root and only
compiled fixture roots beneath it. Parent/root identities are pinned/revalidated;
no test stages directly in the selected parent. The eight fixed outcomes cover
native admission, TS Receive, direct Python Stage, bad header/grant refusal,
truncated/trailing partial retention and deliberate replay refusal of a known
successful fixture—not a retry of uncertain work.

Source is embedded inert bytes, without Git/private/application modules, install,
setup/test commands, external helper launch, account/config discovery or network.
All native API calls are synchronous; the harness's owned inspections/admissions,
stream readers and bundle pins must close before success. It does not claim to
qualify Mac producer, process/SSH adapter, Collect or full roundtrip acceptance.

Before deletion, cleanup scans the entire known run against retained creation/trusted
fixture-evidence identities, not fresh occupants of merely allowed path names. It
requires strict compiled-path,
node/depth/byte/type/mode/owner/device/mount bounds. Unexpected entries, substituted
identities, mounts, links or unsupported partial states retain the run without
starting deletion. In particular, a two-link interrupted ready/stage publication
pair is conservatively retained, not treated as ordinary single-link files.
Descriptor-relative bottom-up cleanup revalidates every parent/name and removes
only this owned run; never the selected parent, siblings, old product workspaces,
unknown files or global caches. A midway failure remains incomplete cleanup, not
rollback or proof that all data was removed.

One bounded JSON report contains source/binary identities, selected profile and
policy digests, root identity, run ID, fixed outcomes and independent cleanup state.
`fixtures_passed_pending_owner_review` requires all expected outcomes plus required
cleanup/closes, and never enables public execution. Missing/incomplete/skipped/error
outcomes or failed cleanup are not acceptance.
Inspect the process exit status too: cancellation or output loss during report
delivery can return failure even if complete-looking JSON was already written.
No second replacement report is attempted, and JSON alone is not an acknowledged run.

The ordinary work context is14 minutes, reserving cleanup/reporting within a15-minute
process watchdog. Signals request cooperative cancellation. Arbitrary kernel calls
are not hard-interruptible; watchdog exit124 may leave no complete JSON and a retained
`dq-*`. No concurrent deletion is attempted while a fixture call is active. A retained
run makes the dedicated selected root nonempty; subsequent attempts refuse rather
than adopt/resume/automatically clean it. Review retained data explicitly first.

## Developer preparation

The parent-owned offline packager builds only Linux amd64/arm64 with the existing
Go compiler, `GOTOOLCHAIN=local`, `CGO_ENABLED=0`, readonly modules, trimmed paths and
no automatic VCS stamping. Source-input identity excludes generated binary/manifest
outputs, includes the harness/build recipe and relevant library/module/notices, and
is compiled into each native executable before final binary hashes are listed.
The existing active compiler is a trusted developer input, not newly authenticated
by the packager. Package-manager toolchain ancestors may be group-managed; the
packager resolves/pins the actual local GOROOT binary without changing permissions.
Source/output/bundle/operator-root safety checks remain separate and strict.

The archive contains exactly manifest, SOURCE, README, notices, Go license and the
two static native ELFs. Binary/source/member hashes detect consistency and corruption,
not authenticated publisher identity; archive SHA is a separate trust input, not a
signature. Keep reports/archive checksum sidecars outside the extracted membership.

Development tests use private harness-level fake decisions and owned ordinary
filesystem cleanup, never actual native Btrfs/XFS admission. Cross-build, manifest,
archive and unit-test evidence is not an operator native result. Existing capture
qualification bundles/source/receipts remain immutable and separate.

[Destination contract](../../docs/architecture/handoff-destination.md) ·
[Btrfs candidate](../../docs/architecture/handoff-btrfs.md) ·
[Qualification plan](../../docs/plans/destination-native-qualification.md)
