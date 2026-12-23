# Offline Destination Evidence Review

Developer-only consistency check for a supplied `destination-qualify` report. It
reads JSON only from stdin (at most 64 KiB, including whitespace), compares explicit
caller expectations and a separately observed successful process exit, and emits
only a fixed result. It performs no native calls, root inspection, SSH, transfer,
registry update, admission-token creation, or production gate change.

## Usage

From the repository root, with an already captured report and independently
selected identities:

```sh
go run ./tools/destination-evidence-review \
  --source-digest="$reviewed_source_digest" \
  --binary-digest="$reviewed_native_binary_digest" \
  --arch=arm64 \
  --profile=btrfs \
  --root-identity="$reviewed_root_identity" \
  --destination-policy="$reviewed_destination_policy_digest" \
  --staging-policy="$reviewed_staging_policy_digest" \
  --kernel=6.12.1-example \
  --uid=1000 \
  --exit-code="$separately_recorded_native_exit_code" \
  < "$saved_report"
```

All ten flags are mandatory, accepted as `--name=value` or `--name value`. Duplicate
flags, positionals, unknown flags, malformed expectations, and missing/nonzero exit
codes refuse before stdin is read. There is no file-input flag or default identity.
`--exit-code` must be the exact string `0`; do not substitute a pipeline's final
command status or infer it from JSON. Capture the native process status separately
at execution time; this tool does not execute the native harness.

Digests are 64 lowercase hexadecimal characters. `--arch` is `amd64` or `arm64`;
`--profile` is `xfs` or `btrfs`. Root identity is canonical lowercase hexadecimal
`device:inode:mount`, with nonzero inode and mount and no leading zeros (except
the single digit `0`). It is an identity, not a path; no filesystem lookup occurs.
UID is a canonical decimal nonzero uint32 and must match both reported UID and EUID.
Kernel release is explicitly bound, at most 64 bytes, with a numeric `major.minor`
prefix, optional numeric patch, and only ASCII letters, digits, `-+._` thereafter.
Unusual releases outside that conservative grammar refuse rather than normalize.

Success exits 0 and writes exactly:

```json
{"status":"consistent_pending_owner_review","coordinator_enabled":false}
```

Refusal exits 1, writes no result to stdout, and writes only
`destination evidence review refused` to stderr. Output write failures also exit 1;
an OS write failure can leave partial output, so always check this process's exit.
No report fields, paths, flag values or underlying errors are reflected in output.

## Checks And Limits

The closed `ygg.destination-qualification.v1` producer schema is required in full,
including nested fields, empty strings, zero values and `coordinator_enabled:false`.
Unknown, duplicate, mis-cased, null, malformed, invalid UTF-8/lossy Unicode, and
trailing JSON are refused through `internal/strictjson`; a separate recursive check
requires every field. Input acquisition stops after 64 KiB plus one overflow byte.
Stdin must eventually close; this byte bound is not a wall-clock timeout.

Only reported Linux native amd64/arm64, matching non-root UID/EUID, exact expected
identities and kernel, and consistent selected/observed filesystem profiles pass.
XFS inode accounting must be empty, exactly as produced; Btrfs must say
`dynamic_not_reported`, not claim reported or unlimited inodes. Run IDs must be
`dq-` plus 32 lowercase hex digits with the producer's UUIDv4 version/variant bits.
The eight fixed fixture names must appear once in producer order, each `passed`
with empty code. Status must be `fixtures_passed_pending_owner_review`, cleanup
`verified_removed`, error code empty, and coordinator disabled. Preflight-only,
partial, failed, skipped, retained, or cleanup-unconfirmed evidence never passes.

This checks **consistency, not authenticity or native qualification**. A fabricated
report plus fabricated expectations and exit code can pass. Select expectations
independently from trusted bundle/provenance and operator records, not by copying
them from untrusted JSON. No signature, provenance, freshness, replay database,
actual native execution, or independent removal verification is established here.
Cleanup is a checked report assertion, not a new inspection. Root identity is a
historical sample, not a reservation or permanent capability.

Historical reports may differ from the review host and current source, binary or
policy digests. Nothing is compared to the running host or current product policy.
Owner review remains mandatory, including kernel/profile suitability, independent
cleanup evidence and limitations described in the
[native qualification plan](../../docs/plans/destination-native-qualification.md).
Success does not enable the coordinator, authorize transfer, approve a transport,
complete a ticket, or persist any acceptance record.

## Validation

Synthetic tests cover both architectures/profiles, recursive omissions and closed
schema rejection, byte limits, platform/identity/outcome/run/cleanup mismatches,
CLI stdin/stdout/stderr/exit handling, and producer schema/fixture-order drift.
They do not invoke the native harness or inspect a destination. The process test
executes the already-built test binary; it does not build a second CLI binary.

Run centrally with the project's disk-backed temporary-directory lifecycle:

```sh
go test ./tools/destination-evidence-review
go vet ./tools/destination-evidence-review
```

Source-schema drift tests intentionally read the sibling producer `types.go` and
fail closed on changes; review semantics rather than blindly updating snapshots.
