# Framed source streams and helper boundaries

## Implemented boundary

`internal/handoff/transfer/` is a filesystem-free encoder/decoder for one bounded
source stream. It reuses the [closed Export manifest](handoff-manifests.md) without
changing existing lifecycle/store formats. `internal/handoff/helper/` and the separate
`cmd/ygg-handoff-helper` executable retain capabilities/verification and now expose
separately approved [inspection/receive](handoff-receive.md). They never invoke Git,
SSH or other programs, discover original source paths, apply source changes, install
tools or initialize configuration. Only explicit receive creates a new workspace.

An [internal SSH transport candidate](handoff-sshpeer.md) now exists, but there is
**no automatic Start/send path** and public send execution remains blocked. The existing Mac storage checker
remains Darwin-specific; a separate [read-only Linux admission adapter](handoff-destination.md)
now binds a held root to narrow XFS or [singleton Btrfs](handoff-btrfs.md) NVMe profiles
and filesystem-specific resource checks, not blanket filesystem acceptance.
Separately approved [held-root staging](handoff-staging.md) can now create and verify
a new private workspace under the helper's separate explicit receive contract. Unsupported storage
still refuses without a proof bypass. Stream verification does not make the
[local Start payload](handoff-start-preview.md) a remote workspace.

These internal v1 formats are not published compatibility promises. Helper selection,
negotiation, sender admission and SSH have separate contracts and qualification gates.
Available capabilities must never be confused with an installed/qualified tool.

The [local-file Collect candidate](handoff-collect.md) reuses this exact framing:
the stream carries a complete returned Export, **not Collection or only changed
files**. Its policy digest is current local ingress approval; baseline/CaptureID
bindings are separate recovery evidence. Unchanged returned files still have bodies;
an all-deleted return has zero files but still requires terminal framing and actual
EOF. That CLI still consumes supplied plain-transfer fixtures. The independent
[read-only Linux Collect producer](handoff-remote-collect.md) now prepends a separate
capture magic/header to this **unchanged** transfer suffix. `remotecollect.Open`
verifies that outer binding before opening the nested stream; full helper stdout
is not a valid old `--stream-file` input. The separate [SSH Collect client](handoff-ssh-collect.md)
now uses `OpenTransfer` to validate both metadata layers and replay the original bounded
transfer prefix to Retain, without body re-encoding. Its input Close requires producer
completion before readiness. This is not complete-workspace capture or native
acceptance, and does not change the legacy helper capabilities.

## Exact one-shot wire layout

| Order | Encoding |
| --- | --- |
| Magic/version | Literal bytes `YGG-HANDOFF-TRANSFER\x00\x01\n`; version byte is exactly1. |
| Manifest length | Unsigned32-bit **big-endian** byte count in1..8MiB. |
| Manifest | Exactly that many UTF-8 JSON bytes; complete strict `handoff.Export`, validated before payload access. |
| Files | Raw bytes in manifest order, exactly each manifest size, including zero-byte files. No extra names or lengths. |
| Terminal frame | Literal bytes `YGG-HANDOFF-END\x00\n`. |
| End of stream | Actual EOF on the same reader; even one trailing byte or a concatenated stream refuses. |

No archive, compression, member-header, path-rewriting, extension, second request or
format fallback exists. File order/length comes only from the complete validated
manifest. The encoder emits canonical JSON; the decoder also accepts equivalent
strict JSON key ordering/whitespace. Identity uses canonical `Export.Digest()`, not
the received JSON spelling. Unknown/duplicate/missing/null fields, invalid paths,
collisions, versions, counts and declared byte overruns refuse under manifest rules.

The sender must finish/close its write half **before** waiting for final verification.
A terminal sentinel without EOF is not complete. `Encode` does not close its output;
the caller owns half-close and any transport deadlines. The encoder's trusted source
opener must provide exact bytes and EOF and close successfully before the terminal
frame is emitted. Failed encoding can already have emitted partial bytes.

## Correlation, consumption and failure

`Expected` is trusted local caller input: operation/workspace/incarnation UUIDs,
policy digest and canonical manifest digest. All must be valid and match before
`Open` returns a decoder or any raw file bytes are consumed. It is never derived
from the received manifest. A match is correlation/integrity, **not authentication,
source-policy approval, destination ownership, publication or permission to write**.

`Manifest()` returns an independent copy. `ReadFile(sink)` consumes one file, checks
the actual size/hash, and advances only on success. The sink is trusted and may
already contain partial/unverified bytes on failure; a future receiver must use
private unpublished staging. Any failure poisons the single-use decoder. Skipped,
extra, failed or completed file/finish calls cannot replay or produce success.

`Finish()` requires all files, the exact terminal frame and EOF. It returns only
path-free `ygg.handoff.stream-verification.v1`, disposition `stream_verified`, with
matched operation/workspace/incarnation/policy/manifest identities and observed
file/byte counts. No partial verification is returned on failure. `Verify` uses a
discard sink and therefore retains no source payload.

Payload buffering reuses64KiB per stream; manifest acquisition/decoding has separate
bounded8MiB metadata allocations. Existing caps remain20,000 files,64MiB per file
and1GiB aggregate. Consecutive zero-progress reads stop after100 attempts. Short/error
writes, truncated/extra source data, close errors, hash mismatch and cancellation
refuse. Context checks cannot interrupt an arbitrary blocking reader or writer;
library callers own that I/O lifecycle and must keep inputs stable.

## Read-only verification helper interface

```text
ygg-handoff-helper capabilities
ygg-handoff-helper verify-stream --expect-operation UUID --expect-workspace UUID --expect-incarnation UUID --expect-policy DIGEST --expect-manifest DIGEST
```

Every expectation is explicit; missing/malformed arguments refuse before stdin is
consumed, and mismatches refuse before body consumption. No root/path, command,
environment, SSH, platform override or apply option is accepted by verification.
Capabilities retain contract/transfer versions, EOF requirement, limits and platform
metadata; Linux candidates additionally advertise explicit inspection/receive with
synthetic-only/native-pending qualification. Source apply is always false. The separate
effect envelope, write flags and receipt acceptance are documented in the receive contract.
Portable stream verification does not change Mac arm64 Start admission or qualify
Intel source capture.

Each invocation attempts one bounded64KiB JSON response, contract
`ygg.handoff.helper.v1`, version1. The fixed required envelope fields are `contract`,
`version`, `disposition`, `capabilities`, `verification` and `error`; inactive objects
are explicit null. Error code/messages are fixed and sanitized, with no raw source,
native error, hostname, input path or absolute destination. Output failure never
attempts a second JSON response. A future transport caller must require a complete
matching response **and** successful process exit, not merely a printable checksum.

The executable's fixed15-minute process watchdog covers blocked stdin (including
EOF wait) and stdout. Timeout exits124 and can leave missing/truncated JSON; that is
not a successful acknowledgement. The library checks context and caps its budget,
but arbitrary library I/O still requires caller interruption. No acknowledgement-of-
acknowledgement exchange or false claim of remote peer receipt is introduced.

## Verification and remaining destination work

Owned synthetic/in-memory TS/Python fixtures test independent golden framing,
zero files/bytes, chunk boundaries, every truncated prefix, strict JSON/identity
admission, canonical digests, no header read-ahead into unapproved bodies, tampering,
trailing/concatenated streams, short/error/no-progress I/O, source close failures,
cancellation and no partial/replayed verification. Owned test-executable subprocesses
exercise real watchdog exit124 on blocked stdin/stdout with a private100ms budget;
they do not run production `main` end-to-end or wait the production15 minutes.
Linux focused/race/vet checks pass. Darwin binaries cross-compile only; native Mac,
installed-helper and actual SSH qualification are not inferred.

The Linux admission and separately approved held-root staging layers are now
implemented within their narrow documented profile, not natively topology-qualified.
Helper receive binds current local approvals and complete matching receipts under
its separate contract. Before actual transport: qualify the target/tool/filesystem,
bind sender completion and observed process exit, and retain the staging layer's
explicit partial/publication-unknown outcomes.
Existing
workspaces must never be adopted, overwritten, resumed or removed automatically.
Receiver publication and sender-observed acknowledgement are distinct states; owner
access to staging cannot be prevented by a readiness convention. No real transfer,
source-policy selection, live SSH Collect or final acceptance follows from this slice.
Local-file recovery/review is separately implemented, with native privacy availability
and affected-observer qualification still open. Separate [Apply](handoff-apply.md),
[interactive composition](../guides/handoff-interactive.md) and
[helper builds](../operations/handoff-build.md) are implemented, not native/installed
acceptance or public Send/Apply enablement; see [completion gates](../plans/handoff-completion.md).

[Architecture index](index.md) · [Remote handoff plan](../plans/remote-handoff.md)
