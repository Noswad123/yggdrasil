# Handoff completion and finite acceptance gates

## Overview

**Code completion is not feature/operational completion.** Source Apply review,
private guarded effects/journal, normal CLI interactive composition and explicit
helper build targets are implemented. The remaining release acceptance is blocked.
The request to “complete” the feature does not supply hosts, source policies,
hardware selection, operator authority or native evidence.

**Always preserve both public blocks:** `coordinator.fixedQualification` for Send
and `collect.Apply` for source mutation. Opening either requires a **separate reviewed
code/admitted-qualification decision after evidence**. A runtime flag, bootstrap file,
receipt, helper digest or human ACK alone is not that decision. Public Apply can
review/read; valid execution admission still returns source `not_attempted` before
backend I/O, owner or journal. Native release is not enabled by this documentation.

## API / Interfaces

Current authoritative homes: [Apply guide](../guides/handoff-apply.md),
[Apply architecture](../architecture/handoff-apply.md),
[interactive guide](../guides/handoff-interactive.md), and
[helper build operations](../operations/handoff-build.md). The broader
[remote handoff proposal](remote-handoff.md) retains original requirements/history;
this page owns the bounded completion criteria, not a running test ledger.

## Data Flow

Acceptance proceeds from code/fixture evidence to native qualification, installed
acceptance, the real owned roundtrip and explicit user acceptance—in that order.
Retain durable evidence per gate: source revision, toolchain, platform/architecture,
selected owned roots/policy, helper version/digests, exact checks, exit/output status,
executed/skipped cases and reasons, independent phase outcomes and cleanup status.
Do not relabel an old Capture receipt as Start, privacy, observer, Apply or new
minimum-toolchain evidence; do not aggregate historical counts into current passes.

## Finite acceptance checklist

| Gate | Status / required exit evidence |
| --- | --- |
| 1. Code delivery | **IMPLEMENTED:** recovery reopen, Apply review/private effects/journal, standalone Apply CLI, one-command interactive Start/remote Collect composition, helper targets. Not public mutation enablement. |
| 2. Focused synthetic regression | **PASSED on Linux:** normal and targeted race checks, including real mutations of owned fixture trees only, not native Mac proof. See the [dated evidence](../changelog/2026-12-23-handoff-implementation.md). |
| 3. Full repository normal tests, targeted race/vet, helper builds and platform cross-builds | **PASSED within that scope:** corrected uncached full suite exited zero; targeted race/vet and compile-only/build checks passed. This is not a full-repository race run or native execution. See [commands and limits](../changelog/2026-12-23-handoff-implementation.md). |
| 4. Native qualification | **UNRUN for these new operational paths; RELEASE BLOCKER.** Actual Go 1.26-minimum runtime/ABI checks also unrun (reported active toolchain Go 1.27). Earlier scoped Capture evidence remains scoped and unchanged. |
| 5. Installed acceptance | **UNRUN.** Separately reviewed main/helper versions, digests, installation paths and invocation of installed artifacts; building/copying alone cannot satisfy this. |
| 6. Real end-to-end acceptance | **UNRUN.** Real Mac → selected Linux → Mac, in two unrelated explicitly owned repositories, with reviewed exact-file policies and full evidence below. |
| 7. User acceptance | **UNRUN.** Explicit acceptance of the recorded behavior and limits after the controlled installed roundtrip checks above. |

Gate 4 must resolve each named release blocker, not merely produce a green build:

- **SourceNativeMacStart / native local Start:** actual clean-source lifecycle
  creation, payload/streaming provenance, stale/dirty/private/helper/storage refusals
  and honest local-ready output/exit behavior on the selected Mac arm64 runtime.
  This label names the qualification obligation, not a new runtime toggle.
- **Privacy / ObserveAffected:** ordinary native roots, positive no-ACL evidence,
  allow/deny/inherited ACL and flags refusals, errors/close/cancellation, recovery
  usability and separate affected-observer qualification. Source-reviewed libSystem
  fixes do not establish native Go ABI or filesec availability/semantics.
- **SSH owned-process behavior:** native Mac artifact inspection, process identity,
  child/zombie visibility, cancellation, half-close, sole Wait/join/cleanup and
  transport completion. Local fake-SSH/process tests are not real topology proof.
- **Apply mutation:** FD metadata/no-follow checks and actual link/rename/unlink,
  synchronization and failure behavior; syscall flags, ACL/xattrs/inheritance,
  canonical existing `0600/0700/0644/0755` mode classes and GID preservation. Include
  unproved/unsupported metadata refusal, residual cooperative race limits and late
  close/journal unknown accounting, not just success-path bytes.
- **Selected destination/helper qualification:** explicit actual Linux XFS or admitted
  Btrfs hardware/mount/member/topology/resource profile, matching architecture and
  helper version/digests. Synthetic metadata, capacity or a filesystem name is not
  hardware qualification. No host is selected by this document.

After Gate 4 evidence is reviewed, a separate admitted-qualification code decision
may permit the selected implementations for controlled Gates 5–6. That decision
must bind the exact reviewed source/tool/helper scope; record the resulting build
identities and repeat affected checks. It is not automatic from the evidence or a
runtime flag, and it is not final release/user acceptance. This ordering lets the
controlled roundtrip establish acceptance without requiring that same roundtrip
as a prerequisite to its first authorized execution. Both public gates remain
unchanged and blocked in the current implementation.

Gate 6 is complete only when **each** requirement has recorded evidence in both
unrelated owned repositories, without operating on private/unapproved sources:

- [ ] Original Start source is clean and committed; dirty/untracked baseline refuses
  without stash/reset. Original operation/workspace/incarnation are preserved.
- [ ] All source paths, additions and exclusions are explicitly approved. Current
  ingress/Apply approval covers every old/new path, including unchanged/deleted ones;
  policy revision/revocation is separate from historical receipt identity.
- [ ] Remote workspace is source-only and Git-free: no private mappings, credentials,
  operator catalogs/config/session data, dependencies or build outputs implicitly
  exported. Explicit excludes/private-file refusal remain effective.
- [ ] No automatic setup/test commands, dependency/tool install, services, account
  changes, trust repair, Git stage/commit/push/reset or source execution occurs.
- [ ] Verified complete recovery precedes source review/effects; add/modify/delete/
  executable intent is correct in the historical LocalReady checkout, not original
  SourceDir. All unrelated files and the source index remain unchanged.
- [ ] Any affected conflict/unknown globally refuses source effects; no automatic
  merge, overwrite or path reservation is inferred from an earlier clean report.
- [ ] Interrupted/lost ACK/bad producer exit/partial/publication-unknown/staging/
  journal/sync/close/output failure outcomes are truthful. Earlier successes and
  retained evidence remain; no blind replay, rollback, adoption or evidence expiry.
- [ ] Interactive separate TTY assertions/digest replies, EOF/decline and complete
  nested continuation envelopes behave as documented with production SDK gates.

## Edge Cases

No “complete feature” claim, count update, installed/native success or enabled gate
follows from implemented code, test fixtures, cross-compilation or this checklist.
The available Go 1.27 environment cannot substitute for actual Go 1.26-minimum checks.
Full-repository/race/cross outcomes require their own completed evidence; this page
records no uncompleted run as a pass.

## Example usage

Use this checklist to review supplied durable evidence; it is not an execution or
installation recipe. Operator hosts/roots/policy must be separately selected before
any native work. No examples, commands, tests, network or operator-file changes were
performed for this documentation update.

## Related files

- [Public Apply gate](../../internal/handoff/collect/apply.go) · [Public Send gate](../../internal/handoff/coordinator/execute.go)
- [Original requirements](remote-handoff.md) · [Historical Capture qualification](handoff-native-qualification.md)
- [Destination qualification procedure](destination-native-qualification.md)

[Plans index](index.md) · [Documentation index](../index.md)
