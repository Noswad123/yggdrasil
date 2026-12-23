# Read-only remote Collect producer

## Overview

`internal/handoff/remotecollect` implements a real read-only source producer on
Linux amd64/arm64, with the separate developer `ygg-handoff-collect-helper` entry
point. It reads an already published workspace and emits a baseline-bound Collection
plus a full current approved inventory. It does not invoke Git, SSH or programs,
apply source, install anything, or qualify a native target. Reads can update atime.
The [developer guide](../guides/remote-collect-helper.md) owns intent review and usage;
this page owns protocol, authority and lifecycle.

**Separate input modes:** `ygg handoff collect --collection-file/--stream-file` remains
[local-file fixture recovery/review](handoff-collect.md). Its stream input expects
plain `transfer.Magic`, not the new capture envelope. Do not feed full capture
helper stdout to `--stream-file`. Explicit [SSH Collect](handoff-ssh-collect.md) now
negotiates with the helper and adapts the envelope internally through `OpenTransfer`.
Native capture-client runtime qualification remains pending.

## API / Interfaces

| Interface | Responsibility / ownership |
| --- | --- |
| `destination.ValidateWorkspaceReceipt`, `WorkspaceReceiptDigest` | Pure baseline/receipt checks and correlation digest; no ACK provenance. |
| `destination.OpenPublished(ctx, inspection, baseline, expectedReceipt)` | Consumes the inspection on every attempt; opens only the derived published workspace read-only. |
| `PublishedWorkspace.Verify`, `OpenCapture`, `Close` | Fence root/namespace/source and immutable controls; lend source to a private capture duplicate; release all owned handles. Nonconcurrent. |
| `capture.OpenHeldRoot(ctx, borrowedFD, expectedRoot)` | Duplicate with CLOEXEC; caller keeps its FD. `HeldRoot` serializes observation, streaming and Close; do not copy it. |
| `remotecollect.Request`, `Produce(ctx, request, out)` | Trusted local receipt/baseline/root/current approval, capture ID, exclusions and explicit confirmation/ACK/quiescence; bounded snapshot of inputs, caller-owned output. |
| `Intent`, `DecodeIntent`, `Digest`, `Authorize` | Closed data decoding and exact intent confirmation; decoding alone grants nothing. |
| `remotecollect.Expected`, `Open`, `Decoder.ReadFile`, `Finish` | Independently expected identities before bodies; single-use nonconcurrent verification through actual EOF. Sinks stay unpublished until verification and process success. |
| `remotecollect.OpenTransfer` | Validate outer Header/Collection and nested metadata, record only original bounded transfer magic/length/manifest prefix, then replay it via MultiReader without body read-ahead, loss or re-encoding. Consumer still verifies bodies and producer completion. |
| `handoff.ReturnedExport` | Pure Collection-to-full-Export mapping under current approval; no local Collect/lifecycle import in the Git-free producer. |
| `collect.ReturnExport(RecoverySpec)` | Existing wrapper and error behavior preserved; delegates that pure mapping. |

### Authority and published-workspace boundary

The caller supplies the known expected baseline and **exact original sender-observed
workspace receipt**, with the sender's known zero exit established separately.
`AcknowledgedWorkspace` / `--acknowledge-workspace` is an explicit trusted local
assertion of that history, not something inferred from `ready.json`, saved JSON,
receipt validation or a checksum. Receipts contain no historical inode continuity
and do not authenticate against malicious same-user reconstruction before opening.

`OpenPublished` opens only `<root>/workspace-<baseline.WorkspaceID>/source`.
It does not adopt/search for another workspace, call `Stage`, create namespaces,
recover state or write leases. Namespace members must be exactly `intent.json`,
`manifest.json`, `verified.json`, `ready.json` and `source`: partial/staging markers,
unknown controls and extra members refuse. Control records must match the expected
baseline/intent/verification/receipt completely, be private owned `0600` regular
single-link files, and retain pinned metadata and content hashes. Destination root,
namespace and source root remain private owned `0700` directories.

The held destination root, complete named ancestor chain, namespace and source have
mount-aware binding checks. `Verify` checks controls and bindings, not source-file
inventory. Ordinary edits, additions and deletions below source are allowed before
capture; directory content timestamps/link counts are not persistent identities.
The caller must quiesce writers during capture. This is not a frozen workspace.

`HeldRoot` retains its own duplicate of the borrowed source descriptor, never exposes
it, and never closes the caller's FD. Relative source walks and data opens stay
anchored to the duplicate. Absolute source-path walks are validation only, not a
fallback data source. Capture's `RootRef` is dev:ino; destination separately maintains
mount fences. Neither references nor handles grant qualification or approval.
Close is serialized/idempotent and preserves its first close result without retrying
an FD. Existing pathname `Capture`/`ObserveAffected` APIs are preserved. The new
held API is unsupported on Darwin and other non-Linux-amd64/arm64 targets; historical
Darwin Capture evidence does not qualify this API or native Mac recovery/privacy.

### Independent capture wire

| Order | Encoding |
| --- | --- |
| Capture magic | `YGG-HANDOFF-COLLECT\x00\x01\n` (`remotecollect.Magic`) |
| Header length | Unsigned 32-bit big-endian byte count, 1 through 8 MiB + 64 KiB |
| Header | Exactly that many bytes of closed JSON, contract `ygg.handoff.collect-stream.v1`, integer version 1 |
| Original transfer suffix | Unchanged `transfer.Magic`, bounded full Export manifest, raw full-inventory bodies in manifest order, `transfer.End`, then **actual EOF** |

All Header JSON fields are mandatory: `contract`, `version`, `baseline_digest`,
`workspace_receipt_digest`, `current_policy_digest`, `capture_id`,
`collection_digest`, `return_manifest_digest`, `collection`. Unknown, duplicate,
aliased, omitted or null fields refuse; nested Collection uses existing strict
manifest bounds. Header `CaptureID` must match both Collection and locally trusted
`Expected.CaptureID`; operation/workspace/incarnation, baseline, receipt and current
policy bindings also come from independent local expectations, never the header.
Canonical typed-JSON SHA-256 digests are checksums/correlation, not authentication
or read/write grants. The returned Export uses baseline IDs, **current approval's**
policy digest and all current approved files; CaptureID stays in the outer envelope.

`Finish` yields `ygg.handoff.collect-stream-verification.v1`, disposition
`capture_stream_verified`, only after nested transfer completion and actual EOF.
This is full declared consistency, **not** a full-workspace/effect snapshot, process
ACK, workspace acceptance or native qualification. A client must additionally know
that the producer exited zero; even complete-looking bytes alone are insufficient.

## Data Flow

1. Validate explicit confirmation, original workspace ACK assertion, quiescence and
   current approval **before root inspection**. Every baseline path must remain
   approved, including unchanged/deleted files. Explicit new paths, including absent
   candidates, must be listed. Paths/exclusions use portable NFC/case-fold component
   rules; an excluded prefix cannot be approved. No globs, recursive discovery,
   unselected cache capture or policy discovery occurs.
2. Inspect the selected root, compare its exact reference, consume the inspection in
   `OpenPublished`, verify controls/bindings, then duplicate the held source anchor.
3. Observe **every approved exact path** with two-pass present/absent proofs. Positive
   anchored absence can become deletion; Unknown refuses the whole capture rather
   than becoming absence. Build the full present inventory and exact baseline delta:
   add, modify (including mode-only), delete. No changes still streams unchanged files;
   all-deleted inventories still require full terminal framing/EOF.
4. Map with pure `ReturnedExport`, write the capture header, then use existing
   `transfer.EncodeChecked`. Verify published bindings before each file and stream
   its exact expected bytes/hash/size/mode through the held API. Pipe EOF becomes
   visible only after `StreamFile` late state/hash/close checks succeed.
5. Before old `transfer.End`, reobserve **all approved paths**, including approved
   absent candidates, and compare to initial observations to reject late appearance
   or other drift. Recheck request/grant, `PublishedWorkspace.Verify`, and close
   **all** owned capture/published handles successfully before terminal output.
6. A consumer uses `remotecollect.Open` with trusted Expected/baseline/current approval,
   consumes every body, calls `Finish`, and separately requires producer zero exit.
   The separate SSH client instead uses `OpenTransfer` with the same independent
   bindings, replays the original bounded metadata prefix and streams the unchanged
   suffix to Retain. Its [input Close barrier](handoff-ssh-collect.md#producer-completion-is-a-publication-barrier)
   requires raw EOF, upload/half-close, known zero exit and complete cleanup before
   readiness. Received names never grant authority.

## Edge Cases

- The producer writes no paths and retains no payload. Its caller-owned writer must
  be private and **outside workspace/source, metadata, stores and inputs**. An unsafe
  user-chosen writer can overwrite files; shell stdout redirection can do so before
  the helper even starts. The program does not enforce arbitrary-writer disjointness.
- Failed streaming may leave a binary prefix. Output failure/cancellation closes the
  pipe, cancels and joins its worker; workers are not detached. Arbitrary blocking
  kernel I/O or writers still require cooperation/interruption by their owner.
- Limits remain 20,000 files, 64 MiB/file, 1 GiB payload, 8 MiB manifests and reusable
  64 KiB streaming buffers. Header/intent caps are 8 MiB + 64 KiB; combined current
  paths/exclusions JSON is capped at 64 KiB. Stable caller inputs are required during
  calls; immutable snapshots cannot monitor external policy freshness/revocation.
- Library I/O is borrowed and context-cooperative. The standalone executable owns
  stdio interruption, a fixed 15-minute watchdog (exit 124), and a fixed two-second
  cancellation grace armed **before** closing stdin/stdout/stderr. Signal cancellation
  falls back to hard exit 1 even if inherited-pipe close blocks. There are no runtime
  budget flags. Forced termination is incomplete/unknown, not ACK or rollback; it
  cannot force a kernel task out of uninterruptible sleep.
- The legacy helper's four commands and 64 KiB response contract are unchanged.
  The separate collect helper advertises `capabilities`, `review`, `capture` under
  `ygg.handoff.collect-helper.v1`, a 128 KiB JSON response cap, source-read-only and
  Linux support; `native_accepted`, SSH and source apply remain false.

## Example usage

See the [intent review and private-output example](../guides/remote-collect-helper.md#example-usage).
It is developer-only, not installation or an SSH workflow. Integration fixtures in
`destination/collect_integration_linux_test.go` exercise real Stage → public Produce
→ equivalent public `collecthelper.Run` output → Decode → existing `Retain` on the
**original unchanged transfer suffix**. They prove format composition, not client
delivery, native acceptance or public Mac recovery usability. Linux regression,
targeted race/vet, Linux arm64 and Darwin compile-only checks pass. Owned subprocess
fixtures also exercise SIGTERM with inherited blocking stdin/stdout/stderr; no live
SSH session or operator workspace is exercised by those results.

## Related files

- [Request and bounds](../../internal/handoff/remotecollect/request.go) · [Intent](../../internal/handoff/remotecollect/intent.go)
- [Producer lifecycle](../../internal/handoff/remotecollect/producer.go) · [Wire/decoder](../../internal/handoff/remotecollect/wire.go)
- [Published receipt API](../../internal/handoff/destination/published.go) · [Linux held proof](../../internal/handoff/destination/published_linux.go)
- [Held capture](../../internal/handoff/capture/held_linux.go) · [Pure returned mapping](../../internal/handoff/returned.go)
- [Collect wrapper](../../internal/handoff/collect/recovery.go) · [Integration fixtures](../../internal/handoff/destination/collect_integration_linux_test.go)
- [Helper library](../../internal/handoff/collecthelper/run.go) · [Executable watchdog](../../cmd/ygg-handoff-collect-helper/main.go)
- [Unchanged transfer framing](handoff-transfer.md) · [Local recovery/privacy](handoff-collect.md) · [Remaining plan](../plans/remote-handoff.md)

[Architecture index](index.md) · [Documentation index](../index.md)
