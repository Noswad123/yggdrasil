# Architecture and interfaces

- [Native Git UI integration](git-ui.md): pinned lazygit-derived frontend, root-owned
  Engine adapter, identity-checked switch, reviewed lifecycle and embedded host policy.
- [Standalone worktree UI](worktree-ui.md): pure interaction model, terminal driver,
  native saved-plan client, explicit create/remove and attachment/observe Recovery
  review, local Settings, independent outcome evidence and joined shutdown; no host provider.
- [Preferences and Settings](worktree-preferences.md): separate placement and UI
  documents, exact physical checkout labels/page-local order, read/review/Save
  services, publication certainty and capacity/downgrade boundaries.
- [Returned-source Apply](handoff-apply.md): trusted recovery reopening, fresh global
  preflight, private source backend/owner/journal and honest unknown outcomes;
  public execution remains qualification-blocked.
- [Read-only remote Collect producer](handoff-remote-collect.md): independent capture
  envelope, original ACK/current consent and held-workspace lifecycle; Linux developer
  candidate, not native acceptance.
- [SSH Collect orchestration](handoff-ssh-collect.md): separate client/config, full
  review bindings, stream ownership and producer-completion publication barrier;
  native validation pending, public Send still blocked; separate Apply is linked above.
- [Local-file Collect recovery/review](handoff-collect.md): historical lineage versus
  current ingress authority, private receipt storage and affected-path review;
  native ACL availability and ObserveAffected qualification remain open; not itself Apply.
- [Candidate Btrfs destination profile](handoff-btrfs.md): singleton NVMe member,
  subvolume/feature/allocation checks and reservation-aware resources; synthetic
  evidence only, not native qualification or execution enablement.
- [Pinned local helper processes](handoff-localpeer.md): Linux-only typed helper transport;
  generic Linux amd64/arm64 launcher plus internal Darwin arm64 candidate, bounded
  streams and owned-PID cleanup. Darwin runtime qualification is pending; Intel refuses.
- [Internal pinned SSH transport](handoff-sshpeer.md): typed SSH requests using generic
  inspection/launch, trusted existing configuration and shared process ownership;
  Darwin arm64 is native-unqualified; no execution gate is opened.
- [CLI-facing send orchestration](handoff-send.md): explicit inputs, local-ready
  assertion, intent/full-review bindings and separated metadata/execution gates.
- [Review-only send coordinator](handoff-coordinator.md): strict negotiation and
  privately tested one-shot accounting; public execution remains qualification-blocked.
- [Receive helper and retained sender](handoff-receive.md): explicit candidate receive
  consent, separate strict effect receipts and single-use retained-source grants;
  no SSH, installation or native-target qualification.
- [Held-root create-only staging](handoff-staging.md): separate current write consent,
  exact stream/tree/control verification and partial/publication-unknown outcomes;
  no helper receive command or SSH wiring.
- [Read-only Linux destination admission](handoff-destination.md): held-root local
  consent, narrow XFS/direct-PCIe-NVMe metadata proof and resource headroom; no receiver.
- [Framed source streams and verification helper](handoff-transfer.md): bounded
  raw framing, exact expected identities/EOF and Git-free verification only; no
  destination creation, workspace readiness or SSH.
- [Start profiles, review and local payload staging](handoff-start-preview.md):
  explicit data profiles, clean selection, lifecycle preview and separately confirmed
  local creation/retained payload; no SSH or source apply.
- [Handoff manifest foundation](handoff-manifests.md): pure internal draft-v1
  validation and affected-path review; the pure package itself has no filesystem effects.
- [Explicit local source capture](handoff-capture.md): Linux selected-file metadata/
  hash capture and the owner-enabled Darwin arm64 API after scoped native fixtures;
  explicit approved streaming feeds local Start staging. Intel remains unsupported.
- [Reviewed worktree lifecycle contract](worktree-checkpoint.md): strict discovery,
  inventory, saved-plan CLI/JSON apply, explicit attempt IDs, bounds and examples.
- [Ownership and receipt kernel](worktree-ownership.md): internal durable metadata,
  cooperative writer fencing and historical receipt inspection; no effect executor.
- [Registry and reviewed creation](worktree-create.md): immutable checkout UUIDs,
  qualified reads, placement preferences and guarded Git creation.
- [Legacy registration history](worktree-registration.md): retained metadata-only
  adoption, registry v2 origins and pre/post-publication cuts; fresh admission retired.
- [Guarded attachment](worktree-attachment.md): admission-time consent, bounded
  per-effect private-store leases and partial-effect accounting; legacy APIs unchanged.
- [Observation-only reconciliation](worktree-reconciliation.md): public reviewed
  latest-slot publication without Git/attachment phase resolution.
- [Internal prepared-operation abandonment](worktree-prepared-recovery.md): explicit
  metadata-only terminal proof for pristine unstarted work under a held healthy owner;
  no resume, started/unknown-worker recovery or public action.
- [Attachment-only retry](worktree-attachment-retry.md): explicit saved-plan retry
  with original consent and clean no-effect eligibility; managed/partial cases refuse.
- [Legacy host history](worktree-host-presentation.md): execution retired; codecs,
  exact read-only replay, joined inspection and permanent known/unresolved removal fences.
- [Protected-removal guards](worktree-removal-guards.md): read-only store,
  Git-loss and full-scope operator-proof review shared by public preview/apply.
- [Protected removal](worktree-removal.md): operator-quiescent no-host boundary,
  retained-history fences, typed pending evidence, exact absence permit and retirement/ACK.
- [Provenance-qualified leftover recovery](worktree-leftover-recovery.md): explicit
  remove mode, durable settled-create witness and permanent joined origin proof.

Current checkpoint: `reviewed_public_workflow`. Host execution is retired; native
apply availability is distinct from platform qualification. Historical pre-handoff host-cleanup
six-package full-check/race gates and Darwin arm64 CLI/core/UI/store compile-only
checks passed in the main owner's run; see the [validation status](../index.md#current-host-cleanup-validation)
for the remaining native macOS, minimum-Go, human/installed and full-ticket nonclaims.
Current UI is source work in progress, not an installed release. Kitsune supplies
only cwd/argv/TTY/exit through its existing generic launch; no custom adapter or
pane/tab/workspace API is needed. The ARC-0049 Yggdrasil dependency is cancelled.
Yggdrasil-local Settings do not imply Kit projection or new Kit
inspection/group/focus/stop work; groups remain unimplemented.

[Documentation index](../index.md)
