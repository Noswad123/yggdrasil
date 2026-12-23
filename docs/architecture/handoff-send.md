# CLI-facing handoff send orchestration

## Overview

`internal/handoff/send` connects a successful local Start to explicit send review
and the **public, still qualification-blocked** coordinator execution API. It owns
selection/binding checks, not Git creation, source capture, SSH process lifetime or
transfer accounting. The [operator guide](../guides/handoff-send.md) is the canonical
home for transport JSON, prerequisites and the three-stage command sequence.

No automatic Start-send path, installed/live SSH acceptance or native end-to-end
execution is established. Native Start, Mac/SSH and destination qualification, and
live SSH Collect remain separate open work. A [local-file Collect candidate](handoff-collect.md)
now provides recovery/review, not apply, with native ACL availability and observer
qualification unresolved. The independent [read-only Linux Collect producer/helper](handoff-remote-collect.md)
does not add SSH Collect wiring or change Send. No command flag can admit execution qualification.

## API / Interfaces

| Owner | Current interface / responsibility |
| --- | --- |
| `cmd/ygg/handoff.go`, `handoff_send.go` | Dispatch before private-store defaults; reject global root overrides; unique flags, mandatory exact `--machine` including v1, one-time optional preview attempt allocation, bounded JSON and exit classification. |
| `send.LoadInputs` | Read only explicit safe profile, local-ready envelope and transport files; resolve profile selection without new profile fields. `Config.Machine` (JSON `machine`) asserts that selection exactly. No source/Git/artifact/network I/O. |
| `send.Config`, `Inputs`, `IntentPreview`, `Review` | Closed configuration and owned snapshots; intent binds profile/policy/config/readiness, IDs, roots, paths/counts; Review binds that intent to the complete coordinator plan. |
| `send.Preview(Inputs)` | Pure validation/hash computation; no I/O even on platforms lacking native support. Saved local-ready shape is evidence, never acknowledgment. |
| `send.Probe(ctx, inputs, confirmPreview, acknowledge)` | Fresh exact intent approval and trusted readiness assertion before metadata/peer I/O; initial root inspection followed by coordinator review; no export or receive. |
| `send.LoadReview`, `DecodeReview`, `ValidateReview` | Bounded external acquisition, complete closed decode and pure cross-binding/digest validation. Neither saved data nor validation grants consent. |
| `send.Execute(ctx, inputs, review, confirmReview, acknowledge, quiescent)` | Match current intent/full review, reopen readiness/source metadata, verify pinned peer identity, construct fresh bound approval and call only public `coordinator.Execute`. No runtime qualification override. |
| `start.DecodeLocalReady`, `ValidateLocalReady`, `OpenLocalReady` | Decode successful full Start CLI envelope; derive paths from current profile and original operation; inspect retained create/payload lineage only after explicit trusted local acknowledgment. Caller owns/closes `ReadyInspection.Retained`. |
| `sshpeer.New` / `Identity` | Local pinned SSH executable/work/facility inspection without controls; configured remote-helper digest is provenance, not remote attestation. SSH control/session lifetime belongs to sshpeer/localpeer. |
| `coordinator.DecodeSendPlan` / `Execute` | Complete closed nested-plan validation; fixed qualification and retained-handle ownership, then privately fixture-exercised one-shot accounting. Public admission set remains empty. |

Contracts (integer version 1):

- `ygg.handoff.ssh-config.v1`: every Config field required, including empty auth socket;
  64 KiB cap. Explicit file, not SSH option text, profile extension or auto-discovery.
- `ygg.handoff.send-preview.v1`: `offline_preview`,
  `execution_qualification: "blocked_native_qualification"`.
- `ygg.handoff.send-review.v1`: `review_only`, full intent plus
  `ygg.handoff.send-plan.v1` (nested plan capped at 64 KiB).
- `ygg.handoff.send-cli.v1`: bounded 256 KiB output with contract/version,
  disposition/warning and nullable preview/review/result/error; help is optional.
  Saved Review acquisition is also capped at 256 KiB.

Review decoding accepts either the complete plain Review or the exact successful
eight-member probe CLI envelope (`review_only`, nonempty warning, null
preview/result/error). Required zero/false/empty fields, exact spellings and nested
plan validation are retained; unknown/duplicate/alias keys, null substitutions,
partial objects and extra documents refuse. `coordinator.DecodeSendPlan` is reused,
not bypassed by a matching outer digest.

Intent/Review hashes use sorted-key JSON excluding only their own top-level digest;
evidence hashes use typed JSON, not input text. The CLI's `--confirm-plan` confirms
the **outer Review digest**, not its nested coordinator plan digest. Internal fresh
coordinator approval separately binds the nested plan digest and retained handle.
Hashes bind observations, not authentication, original output success or qualification.

## Data Flow

1. Offline acquisition reads only the three explicit inputs. Pure preview checks
   path shape/disjointness and successful-envelope bindings. CLI reload/rechecks
   intent; it neither reads retained/artifact bytes nor probes work/journal existence.
   Omitted attempt UUID is allocated once, returned and must be explicit thereafter.
2. Probe requires fresh exact preview confirmation plus trusted local-ready assertion.
   `OpenLocalReady` verifies retained intent, successful nonhistorical lifecycle create
   result/checkout provenance and payload records/manifest; payload readiness alone
   cannot qualify. It reads metadata, not blob data, and does not invoke Git/Start.
   Peer construction/identity inspect local artifacts/facility/work lease. Initial
   selected-root inspection supplies RootRef; coordinator Preview then checks
   capabilities and reinspects that root. Three controls, 30 seconds each, 90 seconds
   overall (inner coordinator review 60 seconds), without retry. Approved SSH controls
   may execute trusted configuration hooks. No receiver, export or journal follows.
3. Execute reloads current profile/config/readiness and saved Review, checks full
   cross-bindings, exact confirmation, acknowledgment and quiescence. It reopens source
   metadata, compares source RootRef/manifest/workspace/incarnation and peer identity,
   then builds a fresh approval for the unchanged exact-file policy. Only public
   coordinator Execute is called: fixed qualification refuses before further controls,
   journal reservation, receive or retained blob reads. A valid request returns nonzero
   `qualification_blocked`; earlier stale/unsafe/unsupported requests may refuse first.

## Edge Cases

- Trusted acknowledgment means the original complete local-ready envelope was
  observed with successful command exit/output. The decoder cannot prove that fact;
  markers, receipts or metadata never infer it. No checkout recreation, recapture,
  Git, Start replay or adoption of uncertainty occurs on Send.
- External input files remain safe bounded owner regular single-link physical files
  outside all protected roots, including worktree placement and transport work/journal.
  Work/journal are mutually disjoint and disjoint from all five profile roots. No
  automatic mkdir/chmod/install/trust repair is provided. Stable cooperating ancestors
  are required, not hostile-same-user containment. Stage-specific existence/admission
  requirements are in the guide, not implied by offline preview success.
- SSH HOME is not a configuration-discovery root; empty configured auth socket means
  no inherited fallback. Identity binds selections/fixed policy, not existing SSH
  configuration contents or remote attestation. Native process behavior is unqualified.
- Changed selections, unsafe files and partial reviews fail closed. Saved reviews do
  not refresh consent; new attempt IDs never grant resume authority. Original opaque
  operation/workspace/incarnation remain unchanged. Successful checkout/payload and
  uncertain evidence are preserved; no automatic recovery, Collect or source apply.
- Private per-call test seams are not runtime backend/qualification selectors.
  Focused fixture results do not establish native acceptance or full-suite green.

## Example usage

Optional [interactive Start composition](../guides/handoff-interactive.md) now calls
these same production SDK stages; [helper builds](../operations/handoff-build.md)
are explicit. Neither changes the [remaining acceptance gates](../plans/handoff-completion.md)
or enables Send/source Apply.

See the [three-stage operator workflow](../guides/handoff-send.md) for complete
commands and transport JSON. The boundaries are `Preview` (offline), `Probe` (approved
SSH metadata only), and `Execute` (fresh reviewed attempt, publicly blocked), not
implicit effects of classic Start or a native-qualified transfer.

## Related files

- [CLI flags/output/effect dispatch](../../cmd/ygg/handoff_send.go)
- [Config and root validation](../../internal/handoff/send/config.go)
- [External input acquisition](../../internal/handoff/send/load.go)
- [Intent and review types/bindings](../../internal/handoff/send/preview.go)
- [Saved review decoder](../../internal/handoff/send/saved.go)
- [Probe and execution orchestration](../../internal/handoff/send/send.go)
- [Local-ready decoder and assertion boundary](../../internal/handoff/start/local_ready.go)
- [Nested saved-plan decoder](../../internal/handoff/coordinator/saved.go)
- [Coordinator qualification/effect ownership](handoff-coordinator.md)
- [SSH transport](handoff-sshpeer.md) · [Start/local producer](handoff-start-preview.md)
- [Remaining handoff plan](../plans/remote-handoff.md)

[Architecture index](index.md) · [Documentation index](../index.md)
