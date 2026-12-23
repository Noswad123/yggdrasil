# Receive helper and retained-snapshot sender

## Available code, not qualified rollout

The Git-free helper now has explicit `inspect-root` and `receive` commands on Linux
amd64/arm64. They connect [held-root staging](handoff-staging.md) to the framed
protocol. The existing `capabilities` and `verify-stream` commands remain separate.
No SSH client, process launcher, installation, automatic Start/send invocation,
Collect or source apply is introduced.

Capabilities declare **candidate command availability**, with
`receive_qualification: synthetic_only_native_pending`, not native/installed/tool
qualification. Receive still requires narrow XFS or [singleton Btrfs](handoff-btrfs.md)
NVMe admission; ext4/noncandidate layouts and unsupported storage refuse. The v2
destination policy digest requires fresh confirmation, not migrated old consent.
No actual operator filesystem or target
was probed by this development slice. Source-side production Start remains Mac
arm64-only; reading retained snapshots is a separate POSIX, Git-free operation.

## Metadata inspection and explicit receive authority

```text
ygg-handoff-helper inspect-root --root ABSOLUTE_ROOT
ygg-handoff-helper receive --root ABSOLUTE_ROOT --confirm-root ID --expect-operation UUID --expect-workspace UUID --expect-incarnation UUID --expect-policy DIGEST --expect-manifest DIGEST --confirm-destination-policy DIGEST --confirm-staging-policy DIGEST --confirm-create --quiescent
```

These describe interfaces, not instructions to execute against an existing target.
Every security value is explicit local input. Duplicate/conflicting flag spellings,
unknown overrides, relative/noncanonical roots, malformed identities or missing
confirmation/quiescence/policies refuse before stdin or root I/O. No root, command,
profile, environment or alternate proof backend is discovered from stream data.

Inspection opens only selected root metadata, returns its identity and current
destination/staging policy digests, and requires successful close before success.
The response contains no absolute root and explicitly sets `backing_qualified:false`.
Inspection does not qualify backing/resources, reserve a workspace or grant writes.
Its device/inode/mount tuple is a current correlation sample, not a permanent token;
administration and writers must remain stable through subsequent explicit review.

`destination.Receive` validates the current local grant, opens **one** complete
expected stream header, obtains that matched manifest, inspects the locally selected
root and requires exact RootRef equality, then invokes native admission. The same
current inspection descriptor survives through admission/staging. An exclusively
owned untouched decoder enters the private common Stage implementation; there is
no public decoded-stream/proof override or header replay path.

Creation still requires separate staging consent and all fresh identity/backing/
resource checks. Existing namespaces are never adopted/replayed. The fixed process
watchdog covers blocked input/output; timeout can leave partial work and missing
or truncated acknowledgement, not permission to retry.

## Effect envelope and receipt acceptance

Read-only verification retains its existing six-field `ygg.handoff.helper.v1`
envelope. Effect commands use separate `ygg.handoff.receive-helper.v1`, version1,
with required `contract`, `version`, `disposition`, `inspection`, `staging`, `error`.
Inactive objects are explicit null. The receive-wire staging DTO requires explicit
nullable `receipt` without changing existing `destination.StageResult` serialization.
Partial/unknown/error observations are retained, not erased on failure.

Output is one sanitized JSON document, at most64KiB; no native error, original
source content, hostname, local Receipt.Directory or absolute root is sent. Short/
failed output never attempts a second response. Cancellation before success output
revokes the acknowledgement; cancellation during a successful full write returns a
nonzero exit even if complete-looking ready JSON escaped.

`DecodeReceiveResponse` requires one document through actual EOF within the byte
cap, including whitespace. It rejects duplicate/alias/unknown/missing fields,
invalid scalar/null representations and omitted zero counters. Only the specified
inactive nullable boundaries are handled specially; global strict JSON is unchanged.
Failure observations are untrusted diagnostics, not an ACK or safe-replay decision.

`AcceptReceive` returns a path-free workspace receipt only for a complete matched
`receiver_ready` envelope with no error/inspection, exact Stage contract, `created` /
`verified` / `acknowledged` states and `workspace-<expected workspace UUID>` namespace.
Receipt identities, source/manifest/destination/staging policies and file/byte counts
must match the **trusted local complete manifest**, and observed process completion
must be known with exit0. Missing/truncated/trailing/oversized output, mismatches,
partial/error outcomes or unknown/nonzero exit return only `ErrReceiveUnknown` and
zero receipt—never retry permission.

Receipt acceptance does not establish peer authenticity, successful local sender
execution, approved tool identity or native target qualification. A future transport
owner must combine all those checks, successful sender finalization, half-close,
complete reply and observed process exit. Arbitrary blocked readers still require
caller interruption. No SSH/authentication fallback or host/account change exists.

## Retained sender authority and inspection

`payload.InspectRetained(ctx, operationRoot, acknowledgedReceipt, expected)` opens only
the selected private retained root/operation/payload/files chain and bounded controls
and blob metadata—not original source paths or blob bytes during inspection.
It requires matching expected IDs/policy/canonical manifest, the caller-supplied local
payload receipt, successful matching `payload-result.json`, canonical `ready.json`,
strict Export and exact ordinal file members. A leftover readiness stage or unknown
payload member refuses. Other operations and ordinary operation evidence outside
the payload are not adopted, scanned recursively or removed.

The supplied receipt must originate from a caller that observed local Start return
`local_ready` **with nil error**. On-disk successful payload records alone cannot
prove that: Start's final operation close can still turn its outcome unknown.
`AcknowledgedLocalStart` explicitly asserts trusted local provenance; neither a
boolean nor a digest independently authenticates that provenance.

`FreshExportApproval` requires explicit confirmation/quiescence, acknowledged Start,
the inspected local reference, complete expectations and independently current
approved source paths/policy. It clones caller paths and binds the grant privately
to that inspection. Unbound/serialized or cross-handle grants cannot export. Ref
identity covers all four held directories, not merely the shared operation root.
Historical markers or the manifest's own path list never manufacture source consent.

## Source finalization before terminal framing

`Retained.Export` consumes its handle on every attempt. It streams only retained
ordinal `0600` single-link regular blobs, including blobs whose manifest describes
executable destination intent. Metadata includes device/inode, ownership/group,
mode/link/size and nanosecond mtime/ctime; directory bindings and exact membership
are rechecked. Four directories remain held; short-lived metadata/data handles
bound sender-owned descriptors to six, independent of file count.

Linux inspects with `O_PATH` before reopening its validated held pin through trusted
own procfs. Darwin uses Fstatat/no-follow Openat plus exact opened comparison before
bytes. Its cooperative substitution window is **not** Linux-equivalent open-handler
exclusion. Stable private ancestors and quiescent writers are required; no hostile
same-user/mount sandbox or atomic snapshot is claimed. Native Mac sender execution
has not been qualified by Linux fixtures or cross-compilation.

`transfer.EncodeChecked` runs final controls/member/blob-metadata/directory/context
validation and closes all source-owned descriptors after member closes but **before
End**. Observed source validation/close failure withholds the footer. Header/member
bytes may already escape; output is not atomic and mutation after final samples is
not excluded. Output errors/cancellation during the footer can still leave bytes
visible and must not become successful overall handoff. The sender never creates a
destination ACK or closes the caller-owned transport; its owner must half-close.

## Evidence and remaining work

Owned synthetic TS/Python fixtures cover retained snapshots with original source
renamed away, actual framed sending and guarded filesystem staging with private fake
backing. Independent helper/receipt fixtures cover serialization, explicit consent,
unknown/partial outcomes, process-exit matching and output loss. No single real
helper/SSH/native-target roundtrip is claimed. Native/installed qualification, full
Start/send orchestration and operator-required filesystem compatibility remain open.

The [coordinator](handoff-coordinator.md) now supplies strict negotiation and privately
tested one-shot attempt accounting. Public execution is qualification-blocked with
an empty admitted set; no peer claim can promote a candidate. Next is qualification/
adapter evidence before separately approved real source/target/SSH use. Never repeat
uncertain operations automatically or relabel old Mac capture evidence as receive
qualification. Collect and final human acceptance remain separate.

[Architecture index](index.md) · [Staging](handoff-staging.md) ·
[Remote handoff plan](../plans/remote-handoff.md)
