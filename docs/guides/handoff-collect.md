# Preview and retain a local Collect fixture

## Overview

Without `--remote`, `ygg handoff collect` is a **local-file recovery/review candidate**,
not SSH capture. The separate [SSH Collect guide](ssh-collect.md) covers remote mode;
the two modes cannot mix flags. Here you select an already reviewed local Collection
and framed returned-inventory stream. Default preview is offline; separately confirmed
`--recover-local` may retain verified recovery evidence and review affected paths
in the matching lifecycle checkout. Neither mode applies source or writes the index.
Separate [Apply review/attempt](handoff-apply.md) and
[interactive remote composition](handoff-interactive.md) are implemented; public
source mutation remains qualification-blocked. See [completion gates](../plans/handoff-completion.md).

**Implementation updated; native validation pending (source-reviewed implementation,
not native qualification).** Darwin arm64 now uses a fresh libSystem filesec object,
matching FD metadata and a successful positive MODE-property witness before accepting
a successful ACL-property validity query of zero as absence. This removes the
documented no-ACL ambiguity in code; ordinary-root native API availability/behavior
still needs positive operator fixtures. Present ACLs reuse the strict `fgetattrlist`
parser: only explicit empty/NOACL with zero header flags is accepted; nonempty,
unknown or missing strict-parser bits still refuse. See the
[protocol and pending evidence](../architecture/handoff-collect.md#darwin-fd-privacy-protocol).
`ErrRecoveryPrivacy` maps to CLI `recovery_privacy`. There is no ACL removal, permission
repair/bypass, override or automatic installation. These examples do not establish
native Mac Collect qualification.

Public recovery admits Mac arm64 only; Intel Mac and other platforms refuse.
`ObserveAffected` remains native-unqualified. Earlier scoped native `Capture`
evidence does not qualify this observer, recovery or the complete workflow.

## API / Interfaces

All invocations require these **eight explicit selections**:

| Flag | Operator-supplied input |
| --- | --- |
| `--profile FILE` | Historical profile, still exactly matching acknowledged Start provenance. |
| `--machine SSH_ALIAS` | Exact historical declared alias, mandatory even for v1; no machine is contacted. |
| `--operation-id UUID` | Original opaque lowercase UUIDv4 from local Start, not a new operation. |
| `--local-ready-file FILE` | Complete saved successful Start CLI envelope, originally observed with successful exit and output. |
| `--policy-file FILE` | Separate current local ingress policy, described below. |
| `--collection-file FILE` | Complete strict local Collection JSON, not an Export or a changes-only list. |
| `--stream-file FILE` | Already supplied full returned-inventory transfer stream, not tar/rsync output. |
| `--recovery-root DIRECTORY` | Separate external recovery root; must already exist privately for recovery. |

Output is always JSON (`--json` is optional); `ygg handoff collect help` emits JSON
help. Duplicate/unknown flags and positional arguments refuse. Recovery additionally
requires **all four**: `--recover-local --confirm-preview DIGEST
--acknowledge-local-ready --quiescent`. Recovery-only flags are refused in preview.
There is no runtime test, backend, platform or qualification bypass flag.

The saved readiness file is the full `ygg.handoff.cli.v1` envelope with
`disposition: "local_ready"`, not a plain result, Start preview or payload marker.
Acknowledgment is your trusted local assertion of original successful exit/output;
files cannot prove it. Recovery checks the complete original intent, successful
nonhistorical lifecycle create result, source/capture/policy and payload records.
It never adopts a saved marker, recreates a checkout or replays Start.

### Separate current policy

Do **not** edit the historical profile/source policy to express new ingress
approval. That profile must retain the exact Start provenance; v2 selection resolves
with the same existing v1 digest semantics (selected/shared intent must match;
valid unselected edits/order alone do not change the resolved identity).

Supply one closed JSON document, for example, after independently reviewing these
illustrative paths and replacing `profile_id` with the historical profile's ID:

```json
{
  "contract": "ygg.handoff.collect-policy.v1",
  "version": 1,
  "profile_id": "my-project",
  "revision": 1,
  "paths": ["README.md", "src/main.ts", "src/new.ts"],
  "excluded": []
}
```

Every field is required. Version is integer 1; revision is a positive integer.
`paths` is nonempty, strictly sorted by exact UTF-8 path bytes, at most 20,000
portable relative **file** paths, with no globs, directory grants, duplicates or
case/Unicode/ancestor collisions. `excluded` is an explicit sorted nonnull array
of excluded prefixes (`[]` when empty); approved paths cannot fall under exclusions.
Unknown/duplicate/aliased keys, omissions, nulls and noncanonical integer spellings
refuse. Input and canonical policy JSON are bounded to 64 KiB.

**Every baseline and returned path must remain currently approved, even unchanged
or deleted paths.** Additions need explicit current local coverage; received names
never grant themselves approval. Narrowing/revocation refuses before stream/blob
bytes or new recovery effects. A new policy digest is separate from immutable
baseline lineage, not a rewrite of the historical export's policy.

### Collection and stream prerequisites

The Collection uses the [manifest contract](../architecture/handoff-manifests.md):
`contract`, `version`, `operation_id`, `workspace_id`, `incarnation`, `capture_id`,
`baseline_digest`, complete sorted `files`, and exact sorted `changes` (`add`,
`modify`, `delete`, including mode-only modification). Its baseline digest must
match the acknowledged retained Start manifest; workspace/incarnation and the exact
delta are verified during recovery, not established by offline preview.

The stream carries the existing **Export**, not Collection. Its manifest must equal
`collect.ReturnExport`: original operation/workspace/incarnation, **current policy
digest**, and **all returned files, including unchanged files**. Collection/baseline/
CaptureID bindings are recorded separately in recovery evidence. Deleted files have
no bodies. An all-deleted return works with zero files, but still requires complete
framing, terminal frame and **actual EOF**. See the
[framing and recovery contract](../architecture/handoff-collect.md).

You must supply an already reviewed local fixture stream conforming to that Export.
The separate [developer read-only Linux capture helper](remote-collect-helper.md)
now exists, but its stdout includes a **new outer capture envelope**. Do not feed
that full output directly to `--stream-file`: this flag still expects plain existing
transfer framing. The separate `--remote` mode now retrieves and adapts that envelope
internally; this local-file mode performs no SSH or arbitrary archive import.
Hash/framing consistency is not authentication, complete-workspace capture or proof
of current capture freshness.

### Input and recovery storage

Keep all five external files (profile, readiness, current policy, Collection,
stream) outside **source, entire worktree placement parent, operation, lifecycle
state/data and recovery roots**. Use bounded effective-user-owned single-link
regular files with physical spelling, no symlinks/aliased ancestors, group/other
write or unsafe special bits. Metadata/identity are rechecked; stream identity in
preview is a sampled stat identity, **not a body hash**.

Recovery root must be disjoint in both directions from all five profile roots.
Protected roots pass an absent-safe `CanonicalPath` physical-spelling fence:
missing leaves do not create anything or authorize symlink-alias adoption. Preview
does not establish recovery usability. Actual recovery requires a pre-existing
owned `0700` root, safe anchored ancestors, private ACL authority, native physical
APFS/HFS proof and at least **2 GiB sampled free headroom**, not a reservation.
No root is created or repaired automatically. Native privacy validation remains pending.

## Data Flow

1. Load/reload the four explicit metadata files and inspect stream metadata only;
   compare fresh preview digests. No stream/source/blob bodies, Git, SSH, operation
   or lifecycle namespace inspection, or recovery creation occurs by default.
2. On confirmed recovery, validate acknowledged historical Start records and retained
   baseline metadata, then current approval over the entire old/new inventory.
   Close the baseline handle before storage checks or opening stream bytes.
3. Prove storage/privacy, open the selected stream and retain a new complete verified
   inventory. Persist verified recovery readiness **before local review**.
4. Revalidate historical checkout identity using read-only Git discovery and lifecycle
   registry checks before and after affected-path observation. Read only approved
   affected local file bodies; do not run status, require whole-tree cleanliness,
   stage/reset or write the index. Unrelated dirty work and index state remain intact.
5. Return per-affected-path baseline/local/returned metadata (size/hash/mode), action,
   local state, disposition and reason, plus clean/conflict/unknown counts. Unknown
   takes precedence over conflict. `source_applied` remains false.

## Edge Cases

| Outcome | Interpretation / next step |
| --- | --- |
| `offline_preview` | Intent only; baseline lineage and stream bodies remain unverified. Review `preview.digest` and all selections. |
| `recovery_verified_review_clean` | Verified recovery plus clean affected-path review; **not apply permission or a path reservation**. Separate [Apply](handoff-apply.md) requires fresh review/approval and remains publicly blocked. |
| `recovery_verified_conflicts` | Nonzero exit; preserve verified recovery and complete conflict rows. No merge/overwrite follows. |
| `recovery_verified_local_unknown` | Nonzero exit; local evidence/lineage unavailable or unstable. Preserve verified recovery; unknown is not absence. |
| `partial` | New namespace may hold incomplete evidence. Preserve it; never replay into it. |
| `publication_unknown` | Readiness may already be visible. Do not infer absence, delete evidence or retry publication. |
| `existing_recovery`, `recovery_privacy`, `storage`, `policy`, `stale`, `unsupported` | Refusal, not permission to override, repair or adopt. Inspect retained evidence if any. |

Usage errors exit 2; failures/conflicts/unknown exit nonzero (normally 1). Clean
recovery requires complete successful JSON delivery and exit 0; failed output does
not erase evidence. Recovery has a 15-minute context budget, not universally
interruptible filesystem I/O. Stable cooperating writers/configuration/ancestors
are required; samples are not atomic snapshots or a hostile-same-user sandbox.

Each capture uses a new `collect-<CaptureID>` namespace. Existing namespaces are
never adopted, resumed, overwritten, deleted or expired, **including failed ones**.
At 128 existing root entries, new retention refuses instead of evicting evidence.

## Example usage

Illustrative commands only, **not executed or native-qualified evidence**. Inputs
must already exist under separately approved safe external storage. Replace all
uppercase operands; `OPERATION_UUID` is the original Start UUID. No command below
generates the Collection/stream or prepares storage.

```text
ygg handoff collect --profile /Users/example/HandoffInputs/historical-profile.json --machine dev-linux --operation-id OPERATION_UUID --local-ready-file /Users/example/HandoffInputs/local-ready.json --policy-file /Users/example/HandoffInputs/current-policy.json --collection-file /Users/example/HandoffInputs/collection.json --stream-file /Users/example/HandoffInputs/returned.stream --recovery-root /Users/example/HandoffRecovery/my-project --json
```

Review all preview fields and record `preview.digest` as `PREVIEW_DIGEST`. For a
separately selected local recovery attempt, acknowledge original Start success and
stable cooperating writers, then repeat the **same eight selections**:

```text
ygg handoff collect --profile /Users/example/HandoffInputs/historical-profile.json --machine dev-linux --operation-id OPERATION_UUID --local-ready-file /Users/example/HandoffInputs/local-ready.json --policy-file /Users/example/HandoffInputs/current-policy.json --collection-file /Users/example/HandoffInputs/collection.json --stream-file /Users/example/HandoffInputs/returned.stream --recovery-root /Users/example/HandoffRecovery/my-project --recover-local --confirm-preview PREVIEW_DIGEST --acknowledge-local-ready --quiescent --json
```

Native ordinary-root behavior remains unvalidated. Do not change ACLs or
permissions to bypass a refusal. Preserve any evidence after a failed/unknown
attempt; do not replay an existing capture namespace.

## Related files

- [Collect boundaries, receipt storage and failures](../architecture/handoff-collect.md)
- [Profiles and local Start](handoff-profiles.md) · [Send](handoff-send.md)
- [Remaining work and qualification blockers](../plans/remote-handoff.md)
- [Collect CLI](../../cmd/ygg/handoff_collect.go)
- [Input acquisition](../../internal/handoff/collect/inputs.go)
- [Current policy and preview](../../internal/handoff/collect/intent.go)

[Guides index](index.md) · [Documentation index](../index.md)
