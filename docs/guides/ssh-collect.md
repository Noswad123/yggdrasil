# Preview, review and capture over SSH

## Overview

`ygg handoff collect --remote` has three separate phases: offline preview, explicit
SSH helper metadata review, then confirmed read-only remote capture and private local
recovery/affected-path review. It never applies source or writes the source index.
The [contract](../architecture/handoff-ssh-collect.md) owns identity, stream ownership
and the producer-completion publication barrier.
Optional [interactive composition](handoff-interactive.md) now connects these phases
to separate [Apply review/attempt](handoff-apply.md), not publicly enabled mutation.
Native/installed/end-to-end acceptance remains [blocked](../plans/handoff-completion.md).

**Candidate; native validation pending.** Public recovery admits Mac arm64 only,
with the same storage/privacy and observer requirements as [local-file Collect](handoff-collect.md).
Native Mac ACL, observer, transport and platform fixtures have not run on an actual
Mac for this increment. Source-reviewed fixes are not acceptance or fully usable,
qualified native recovery. Public Send remains qualification-blocked: this is not
a currently usable public Start → Send → Collect roundtrip. ACK flags cannot bypass
that gate, manufacture history or turn helper `native_accepted: false` into qualification.
No commands in this guide were executed.

## API / Interfaces

```text
ygg handoff collect --remote --profile FILE --machine ALIAS --operation-id UUID --local-ready-file READY --policy-file CURRENT --workspace-receipt-file RECEIPT --send-review-file SENDREVIEW --transport-config COLLECTSSH --recovery-root ROOT [--capture-id UUID]
```

Output is always JSON (`--json` is optional); help is `ygg handoff collect --remote help`.
Unknown, duplicate and mixed-mode flags refuse. `--collection-file`, `--stream-file`
and `--recover-local` belong only to local-file mode. That mode still accepts plain
transfer framing; full helper capture stdout is **not** a valid local `--stream-file`.
Remote mode now ingests and adapts that envelope internally.

| Selection | Required evidence / meaning |
| --- | --- |
| Profile and machine | Unchanged historical Start profile and exact declared SSH alias, mandatory even with v1. Valid unselected v2 edits retain the existing resolved-selection semantics. |
| Operation ID and local ready | Original Start UUID and complete successful `local_ready` CLI envelope; original successful output/exit must have been observed. |
| Current policy | Separate closed `ygg.handoff.collect-policy.v1`; see [policy shape](handoff-collect.md#separate-current-policy). Explicit current read/ingress approval covers **all** baseline paths, including unchanged/deleted ones, and each new candidate. |
| Workspace receipt | Bare, closed, complete `destination.WorkspaceReceipt` (`ygg.handoff.workspace-receipt.v1`), with **every field mandatory**, including zero counts. Not a CLI envelope or `ready.json`. |
| Send review | Complete historical Send review accepted by `send.DecodeReview`/`ValidateReview`, carrying `Plan.Root` exactly at `Profile.Remote.Root`. It is review, **not completion**. Expected root identity comes from it, never the capture header. |
| Recovery root | Explicit separate external root; no default creation, repair or adoption. Capture needs existing private physical storage. |
| Capture ID | Generated **once** if omitted in preview, returned as `preview.capture_id`. Preserve and explicitly repeat it for review/capture; distinct from operation, workspace and incarnation UUIDs. |

Independently establish that the original sender observed **this exact workspace
receipt and known zero exit**. `--acknowledge-workspace` asserts that history; parsing
a receipt, a checksum, a Send review, or adopting a marker does not establish it.
The actual retained baseline is checked against receipt/operation/workspace/incarnation,
digest and counts in the approved phases. Paths select source; received names never
approve themselves. There is no semantic secret scanner.

### Separate Collect SSH JSON

Use a **separate filename and schema** from Send transport configuration. This closed
`collect.RemoteConfig` has all fields required, including `auth_socket: ""` when no
agent socket is selected. The example is schematic: replace both digest placeholders
with independently established lowercase 64-hex SHA-256 values before use.

```json
{
  "contract": "ygg.handoff.collect-ssh-config.v1",
  "version": 1,
  "machine": "dev-linux",
  "ssh_path": "/usr/bin/ssh",
  "ssh_digest": "SSH_BINARY_SHA256",
  "remote_collect_helper_path": "/opt/qualified-tools/ygg-handoff-collect-helper",
  "remote_collect_helper_digest": "EXPECTED_COLLECT_HELPER_SHA256",
  "work_dir": "/Users/example/CollectSSHWork",
  "home_dir": "/Users/example",
  "auth_socket": ""
}
```

There is no Send journal, legacy `remote_helper_path`, root, port, arbitrary command
or SSH-options field. `machine` asserts the profile-selected alias exactly; it cannot
override selection. Paths/digests are explicit prerequisites for a known qualified
helper/tool selection, not auto-installation. The expected helper digest is configured
provenance, **not remote attestation**; configuration does not itself qualify the helper.

Keep the six input files (profile, local ready, policy, receipt, Send review, Collect
SSH config), and saved remote review, in safe external owned single-link regular files,
outside profile protected roots, recovery and WorkDir. Physical spelling and bounded
reads are checked. WorkDir must be existing private owned `0700`, disjoint in both
directions from protected roots and recovery. HomeDir may be an ancestor of those
roots; it sets child HOME, **not OpenSSH's configuration root**. Empty auth socket
means no inherited `SSH_AUTH_SOCK` fallback. Existing trusted SSH configuration,
credentials and known-host trust must already work; hooks such as `Match exec`,
ProxyCommand and ProxyJump may execute programs even during metadata review.

## Data Flow

1. **Offline preview (default):** read/reload only explicit local evidence and validate
   current scope, correlations and physical path spelling. No retained baseline or
   artifact inspection, peer construction, SSH, source/root availability proof or
   recovery creation. Returned inventory/counts remain unknown, not zero claims.
2. **Remote review:** repeat selections with the saved CaptureID, add
   `--review-remote --confirm-preview PREVIEW_DIGEST --acknowledge-local-ready
   --acknowledge-workspace`. Open acknowledged baseline **metadata only** and close
   its handle first; then construct a fresh collect peer and run capabilities and
   intent review: two SSH controls, 30 seconds each within a 90-second review budget.
   Review echoes validated intent correlations; it opens no remote source/root and
   proves no current workspace availability. No source bytes or recovery are captured.
3. **Capture/recovery:** repeat selections and CaptureID, add
   `--capture-remote --review-file FILE --confirm-review OUTER_REMOTE_REVIEW_DIGEST
   --acknowledge-local-ready --acknowledge-workspace --quiescent`. Supply the complete
   saved `RemoteReview` or direct successful review CLI envelope. Confirm **`review.digest`**,
   not helper intent digest or a Send/coordinator digest. Fresh inputs/baseline/current
   policy/receipt/root and peer bindings must match. Native Mac arm64 recovery gate,
   physical APFS/HFS and >=2 GiB sampled headroom, root/ancestor privacy, physical
   spelling/disjointness, absent capture namespaces and fewer than 128 root entries
   are checked **before peer controls or capture start**. Fresh capabilities/review
   run again, then `StartCapture`. The entire attempt, including baseline, preflight,
   controls, capture and recovery, shares 15 minutes; controls do not reset that budget.

Capture sends the complete intent while draining output concurrently, half-closes
stdin, validates the envelope and retains the unchanged transfer suffix. Readiness
requires complete bytes, actual raw EOF and successful producer/transport completion
and cleanup. Only then is the matching local checkout reviewed. No Send journal or
native qualification token is created by a remote review.

## Edge Cases

- Preserve verified recovery on `recovery_verified_conflicts` or
  `recovery_verified_local_unknown` (nonzero exit). Unrelated dirty files and index
  state remain intact. A clean review is not source apply or path reservation.
- Valid complete bytes followed by exit 7, SSH 255, watchdog 124, unknown exit,
  diagnostic overflow, late close failure or cancellation cannot publish readiness.
- Existing/partial/unknown namespaces are never retried, adopted, resumed, overwritten,
  deleted or expired automatically. Root-entry admission refuses at 128, without eviction.
  Preserve partial/publication-unknown evidence; do not infer rollback or replay safely.
- Capture is remote read-only, but local recovery writes evidence. Abort proves owned
  **local SSH cleanup**, not remote death or rollback. Trusted cooperating writers
  must remain quiescent; checks are not atomic snapshots or a hostile-user sandbox.
- Native helper cancellation retains its fixed two-second grace; no timeout, platform,
  ACL/permission repair or qualification override is added.

## Example usage

Illustrative only; uppercase operands are placeholders. Inputs, known helper and
private output/storage must already exist with independently reviewed provenance.
Save JSON without overwriting inputs or prior/uncertain evidence; shell redirection
can truncate files before `ygg` starts. No storage preparation or public Send workaround
is implied.

```text
ygg handoff collect --remote --profile FILE --machine ALIAS --operation-id OPERATION_UUID --local-ready-file READY --policy-file CURRENT --workspace-receipt-file RECEIPT --send-review-file SENDREVIEW --transport-config COLLECTSSH --recovery-root ROOT
```

Inspect the full preview. Record `preview.capture_id` as `CAPTURE_UUID` and
`preview.digest` as `PREVIEW_DIGEST`; do not regenerate the CaptureID on continuation.

```text
ygg handoff collect --remote --profile FILE --machine ALIAS --operation-id OPERATION_UUID --local-ready-file READY --policy-file CURRENT --workspace-receipt-file RECEIPT --send-review-file SENDREVIEW --transport-config COLLECTSSH --recovery-root ROOT --capture-id CAPTURE_UUID --review-remote --confirm-preview PREVIEW_DIGEST --acknowledge-local-ready --acknowledge-workspace
```

After successful output **and exit**, save the whole review response as
`REMOTE_REVIEW_FILE`. Review every binding and record its outer `review.digest`.
For a separately approved capture attempt, with all native/storage prerequisites met:

```text
ygg handoff collect --remote --profile FILE --machine ALIAS --operation-id OPERATION_UUID --local-ready-file READY --policy-file CURRENT --workspace-receipt-file RECEIPT --send-review-file SENDREVIEW --transport-config COLLECTSSH --recovery-root ROOT --capture-id CAPTURE_UUID --capture-remote --review-file REMOTE_REVIEW_FILE --confirm-review OUTER_REMOTE_REVIEW_DIGEST --acknowledge-local-ready --acknowledge-workspace --quiescent
```

## Related files

- [SSH Collect ownership and publication](../architecture/handoff-ssh-collect.md)
- [Local recovery, policy and result meanings](handoff-collect.md) · [Standalone helper](remote-collect-helper.md)
- [CLI](../../cmd/ygg/handoff_collect_remote.go) · [Remote inputs/config](../../internal/handoff/collect/remote_inputs.go)
- [Remaining qualification and apply work](../plans/remote-handoff.md)

[Guides index](index.md) · [Documentation index](../index.md)
