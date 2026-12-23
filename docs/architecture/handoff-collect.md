# Local-file Collect recovery and affected-path review

## Overview

Collect now has a fixture-driven local-file recovery/review candidate. It composes
acknowledged historical Start lineage, separate current local policy, existing
transfer verification, private recovery retention and affected-path review. It is
not itself remote capture/retrieval, source apply or an installed end-to-end handoff.
Separate [Apply](handoff-apply.md) now implements reopening/review and private effects;
public mutation remains blocked. [Interactive composition](../guides/handoff-interactive.md)
does not bypass native or [operational acceptance gates](../plans/handoff-completion.md).
The [operator guide](../guides/handoff-collect.md) owns input shapes and commands.
The separate [read-only Linux producer/helper](handoff-remote-collect.md) now captures
published source, but emits a new outer envelope. This local CLI still expects a
plain existing transfer stream, not full capture-helper stdout. Separate
[SSH Collect](handoff-ssh-collect.md) now adapts the capture envelope internally,
with producer completion required before Retain readiness; flags cannot mix modes.

**Implementation updated; native validation pending.** The Darwin arm64 FD privacy
protocol is a **source-reviewed implementation**, not native qualification or a claim
that the blocker is fully resolved. Fresh filesec presence and metadata queries
eliminate the documented no-ACL ambiguity in code; ordinary-root native API
availability/behavior still requires positive operator fixtures. No ACL removal,
repair, permission bypass or override exists. `ErrRecoveryPrivacy` becomes CLI
`recovery_privacy`; public platform/qualification gates and CLI flags are unchanged.

Linux model/parser/fault and CLI regressions, race checks, and Darwin `CGO_ENABLED=0`
vet/cross-build checks pass with the available Go 1.27 toolchain. These checks do not
execute the native Mac API. The Go 1.26-minimum ABI bridge source pattern is reviewed,
but actual native Go 1.26 execution is not run. Source review, fixture code and
cross-builds are not native execution evidence, signed-release, installation or
end-to-end acceptance. Earlier native `Capture` receipts retain their old scope;
**`ObserveAffected` is not native-qualified**.

## API / Interfaces

| Owner | Responsibility |
| --- | --- |
| `cmd/ygg/handoff_collect.go` | Eight explicit selections, unique flags, reload/fresh digest check, offline default, explicit recovery consent, bounded JSON/exit classification. |
| `collect.LoadInputs`, `InspectStream` | Safe bounded external metadata acquisition and stat-only stream reference; no stream body opens during preview. |
| `Policy`, `DecodePolicy`, `Preview` | Closed `ygg.handoff.collect-policy.v1` current authority and pure `ygg.handoff.collect-preview.v1` intent binding. |
| `start.OpenLocalReady`, `CheckoutProof` | Strict historical create/payload lineage after trusted successful-exit/output acknowledgment; owned retained baseline metadata handle. |
| `collect.Recover` | Public Darwin arm64-only recovery orchestration; no caller reader/observer/storage qualifier or runtime bypass. |
| `ReturnExport(RecoverySpec)` | Pure complete returned Export under current approval; CaptureID/baseline are separate receipt bindings. |
| `Retain` | Own and close the stream on every path; create-only private retention, verification and monotonic publication accounting. Internal caller supplies storage proof and disjointness. |
| `capture.ObserveAffected` | Approved local affected-path present/absent/unknown observations, not filesystem policy discovery or an apply grant. |
| Collect report | Full affected-path rows and aggregate classification using the existing pure `handoff.Review` logic. |

Current policy is distinct from historical profile/source-policy provenance. The
resolved historical profile must still match original Start exactly under existing
v2-selected-to-v1 semantics. The current closed policy binds profile ID, positive
revision, sorted nonempty exact file paths (at most 20,000) and explicit exclusions.
Approval must cover **every old/new inventory path**, including unchanged/deleted
paths; additions cannot self-authorize. Revocation refuses before returned bodies
or new recovery effects. Historical baseline policy remains immutable.

Contracts are `ygg.handoff.collect-cli.v1`, `ygg.handoff.collect-preview.v1`,
`ygg.handoff.collect-result.v1`, `ygg.handoff.collect-review.v1` (integer version 1),
and `ygg.handoff.recovery.v1` (receipt without a version field).
Policy input/canonical JSON cap is 64 KiB; Collection/manifest and report/output
caps are 8 MiB; readiness input remains 1 MiB. Existing path/file/aggregate limits
remain 4 KiB paths, 20,000 files, 64 MiB per file and 1 GiB payload.

## Data Flow

1. **Offline intent:** read only explicit profile, readiness, current policy and
   Collection files, inspect stream stat identity/size, and validate protected-root
   spelling/disjointness. The CLI loads twice and compares intent digests. No stream,
   source or blob body reads, Git, operation/lifecycle namespace inspection or writes.
   Preview binds selections, resolved profile/current-policy/Collection/readiness
   digests, stream metadata, derived recovery directory, counts and declared changes;
   lineage and bytes remain explicitly unverified.
2. **Historical authority fence:** confirmation, acknowledgment and quiescence precede
   recovery. `OpenLocalReady` validates original intent, full successful nonhistorical
   lifecycle create response/receipt and payload-start/result/manifest records. The
   baseline describes actual exported checkout bytes, not merely Git blobs. Strict
   records produce `CheckoutProof` (repository, namespace, checkout UUID/ref, path,
   branch and base commit), not current checkout truth or a write grant. Validate
   Collection against baseline and current approval, then close baseline metadata
   before storage checks, stream open or recovery creation; no baseline blob reads.
3. **Storage and returned inventory:** repeatedly fence protected roots using
   absent-safe `worktree.CanonicalPath`, refusing resolved replacement aliases.
   Require a pre-existing owned private `0700` physical recovery root, safe anchored
   ancestors, private FD ACL authority, APFS/HFS physical backing and sampled >=2 GiB
   headroom. These are observations, not capacity reservation or atomic isolation.
4. **Existing stream protocol:** derive `ReturnExport` with baseline operation/
   workspace/incarnation, **current** `Approval.Digest` as `PolicyDigest`, and the
   entire `Collection.Files` inventory. Transfer still carries Export, not Collection.
   Expect exact IDs/current policy plus derived Export manifest digest; compare the
   complete decoded manifest before bodies. Require every returned body, even
   unchanged files, its hash/size, terminal frame and **actual EOF**, plus input close.
   All-deleted Collections have zero returned files and still complete this protocol.
5. **Retention before review:** persist and verify complete returned evidence and
   readiness, including successful final owned-handle closes, before local review.
   Recovery success is independent of later local conflicts/unknown state.
6. **Matching checkout only:** current `Discover` and `ObserveRegistry` must match
   historical repo/namespace/UUID/ref/path/branch/HEAD, original operation and active
   creation registration, before and after observation. Reject retired, mismatched,
   main/bare/detached/prunable/unavailable checkouts. Root identity is rechecked too.
   No status, whole-tree-clean requirement or index writes; unrelated dirty files
   and staged/index state are preserved.

### Darwin FD privacy protocol

Protocol provenance is Apple Libc commit `71bbe350ab79eef58113991d817ccc6165061a64`:
[`gen/filesec.c`](https://github.com/apple-oss-distributions/Libc/blob/71bbe350ab79eef58113991d817ccc6165061a64/gen/filesec.c)
defines fresh validity, property queries and void cleanup;
[`sys/statx_np.c`](https://github.com/apple-oss-distributions/Libc/blob/71bbe350ab79eef58113991d817ccc6165061a64/sys/statx_np.c)
defines acquisition/population and NOACL handling. The implementation uses this
protocol, not blanket NULL-pointer absence from `acl_get_fd_np` or Linux
`acl_get_entry` semantics.

1. Allocate a **fresh** opaque object with `filesec_init`; NULL refuses. Each
   allocated object is freed exactly once on every exit. `filesec_free` returns
   **void**: bridge return registers/errno are ignored for cleanup.
2. Require successful `fstatx_np` and equality of its native FD state with the held
   descriptor's prior sample: device/inode/link count, size, mode, owner/group and
   mtime/ctime (not atime), with safe private type/mode and nonzero inode/link count.
   The caller brackets privacy checks with another full held-state comparison.
3. Require successful `filesec_query_property(FILESEC_MODE)` with **positive**
   validity, not necessarily 1. This witnesses completed filesec population: Libc's
   `statx1` realloc-failure path can return zero after writing stat metadata without
   populating filesec. Metadata equality alone therefore does not prove acquisition.
4. Only then can a successful `FILESEC_ACL` query with validity **zero** positively
   prove absence (NOACL/no security data). Failed queries, negative/untouched
   sentinel outputs or a missing MODE witness refuse, never infer absence.
5. Positive ACL validity reuses the strict FD `fgetattrlist` parser. It requires
   exact returned attribute masks and a valid bounded reference to an exactly
   **44-byte** filesec with expected magic, empty/NOACL count and **zero full-width
   header flags**. Nonempty ACLs, unknown flags/attributes and missing returned bits
   still refuse in this strict parser; its missing-bit rule has not been weakened.

The arm64-only dynamic libSystem/assembly bridge follows the existing x/sys C-call
pattern, uses native `unix.Stat_t` and keeps Go arguments alive across calls. It
requires no CGo, new dependencies/tools or production commands. This source-level
ABI review does not establish native symbol availability or behavior.

Model/parser/fault fixtures cover protocol sequencing, false-success/unpopulated
filesec refusal, cleanup and refusal before recovery I/O; parser fixtures cover all
32 header flag bits for empty and NOACL forms. **A native empty-header-flag test is
not established.** Native fixture code now includes ordinary directories,
O_RDONLY/O_WRONLY files, nonempty allow/deny and inherited/inherit-only flags with
no-repair assertions, closed/invalid FD `EBADF`, invalid-property `EINVAL`, complete
`Retain` readiness and concurrent/GC queries. These operator fixtures are **not run**.
Their runner must supply disk-backed `TMPDIR` and report executed cases plus visible
skip counts/reasons (the root helper skips without it); skips are not acceptance.

### Recovery namespace and receipt storage

```text
<existing-recovery-root>/collect-<CaptureID>/
  baseline.json
  collection.json
  returned-manifest.json
  files/000000.bin ...
  ready.json
```

Directories are owned `0700`, files `0600`, with held-FD owner/mode/identity/private
ACL proof and repeated named-location checks. Blobs use ordinals in manifest order:
**received source paths are never extracted into a directory tree**. Every body and
record is synchronized, closed, reopened and hash-verified; expected members and
all input/output close/sync results participate in success. No chmod/ACL repair.

Receipt binds operation/workspace/incarnation/CaptureID, directory, baseline,
Collection, current-policy and derived returned-manifest digests, file/byte counts
and disposition. Export has no CaptureID field; that binding is separate rather
than a wire-format extension. These prove fixture integrity/consistency, not remote
completeness, peer authentication or current capture proof.

Readiness stages a verified receipt in `.ready-staging.json`, verifies it, then uses
a **create-only hard link** to publish `ready.json`, removes only its own staging
link and synchronizes directories. Post-link failures, including close/readback/
sync failures, are monotonically `publication_unknown`: a visible marker cannot
prove the original invocation completed. Only nil retention error establishes a
verified returned receipt. There is no marker adoption or automatic replay.

The separate `collect-<CaptureID>` namespace is create-only. At 128 existing root
entries admission refuses. Existing, partial and failed namespaces are never
overwritten, adopted, resumed, expired or deleted automatically. Retention is bounded
by refusal, not eviction of unresolved evidence.

### Affected-path observations and report

`ObserveAffected` observes only `Collection.Changes` paths under fresh exact local
selection/approval. Present files require two bounded full reads and metadata/hash
stability, plus complete proof resampling after later reads and both passes. Absence
requires exact positive ENOENT under anchored owned parents; proof includes the root,
existing ancestors and their full states/timestamps. Unsafe, denied, symlink,
ENOTDIR, lookup/open disagreement or drift becomes **Unknown**, never inferred
absence after failed capture. Uncertainty is sticky; failed cleanup can make the
whole observation set unknown. No atomic snapshot/hostile-writer sandbox is claimed.

Report rows include every declared affected path's action, baseline/local/returned
File metadata and hashes (null where absent/unavailable), local state, disposition
and reason. Per-row review continues through all paths, with clean/conflict/unknown
counts. Unknown takes precedence over conflicts, including failed lineage with no
affected paths. A no-change Collection skips leaf observation but still requires
both lineage fences and full returned-inventory retention. `SourceApplied` is false
in every result/report: clean review neither reserves paths nor grants apply consent.

## Edge Cases

- Pre-effect refusal is distinct from retained `partial` or `publication_unknown`
  evidence. Existing namespace (`ErrRecoveryExists`) must be inspected without replay.
- Verified recovery survives `recovery_verified_conflicts` and
  `recovery_verified_local_unknown`. A clean review returns
  `recovery_verified_review_clean`; only that complete result with verified recovery,
  review and successful output/exit is CLI success. Conflicts/unknown return nonzero.
- Stale intent, privacy/storage/policy refusal, cancellation, 15-minute context timeout
  or output bounds/failure cannot erase evidence or manufacture clean success. Output
  failure after verified recovery remains unknown, not a clean pre-effect refusal.
- This local-file mode has no capture generator or SSH invocation. Separate
  [remote mode](handoff-ssh-collect.md) supplies the reviewed SSH capture path. The independent
  [developer capture helper](../guides/remote-collect-helper.md) is not a replacement
  stream-file input. Supplied local fixtures must already conform to `ReturnExport`
   and plain transfer framing. This mode has no source apply, automatic install, cleanup/expiration,
  arbitrary tar/rsync ingestion or new runtime test flags exist.
- Public recovery remains Mac arm64-only despite Linux fixture seams. Native privacy
  ABI/availability and ObserveAffected qualification remain explicit gates; see the
  [remaining plan](../plans/remote-handoff.md). Earlier Capture evidence is historical
  to that engine, not evidence for these additions.

## Example usage

See the [operator input, policy and preview/recover-local examples](../guides/handoff-collect.md).
They select existing local fixtures explicitly; they do not generate them or promise
native availability. Separate [Apply](handoff-apply.md) is implemented but publicly
qualification-blocked; these recovery examples do not authorize it.

## Related files

- [CLI dispatch and output](../../cmd/ygg/handoff_collect.go)
- [Policy/intent](../../internal/handoff/collect/intent.go) · [Inputs](../../internal/handoff/collect/inputs.go)
- [Recovery/review orchestration](../../internal/handoff/collect/collect.go) · [Report](../../internal/handoff/collect/report.go)
- [Returned Export/receipt](../../internal/handoff/collect/recovery.go) · [Retention I/O](../../internal/handoff/collect/recovery_posix.go)
- [ACL wire validation](../../internal/handoff/collect/privacy.go) · [Darwin libSystem bridge](../../internal/handoff/collect/privacy_darwin_arm64.go)
- [arm64 trampolines](../../internal/handoff/collect/privacy_darwin_arm64.s) · [Protocol/parser fixtures](../../internal/handoff/collect/privacy_test.go) · [Linux fault fixtures](../../internal/handoff/collect/privacy_linux_test.go) · [Unrun native fixtures](../../internal/handoff/collect/privacy_darwin_arm64_test.go)
- [Historical CheckoutProof](../../internal/handoff/start/local_ready.go)
- [Affected observation API](../../internal/handoff/capture/observe.go) · [POSIX proofs](../../internal/handoff/capture/observe_posix.go)
- [Manifest foundation](handoff-manifests.md) · [Transfer framing](handoff-transfer.md) · [Capture scope](handoff-capture.md)

[Architecture index](index.md) · [Documentation index](../index.md)
