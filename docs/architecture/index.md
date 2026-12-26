# Architecture and interfaces

- [Native Git UI integration](git-ui.md): pinned lazygit-derived frontend, root-owned
  Engine adapter, identity-checked switch, reviewed lifecycle and embedded host policy.
- [Standalone worktree UI](worktree-ui.md): pure interaction model, terminal driver,
  native saved-plan client, explicit create/remove and attachment/observe Recovery
  review, local Settings, independent outcome evidence and joined shutdown; no host provider.
- [Preferences and Settings](worktree-preferences.md): separate placement and UI
  documents, exact physical checkout labels/page-local order, read/review/Save
  services, publication certainty and capacity/downgrade boundaries.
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
apply availability is distinct from platform qualification. Current host-cleanup
six-package full-check/race gates and Darwin arm64 CLI/core/UI/store compile-only
checks passed in the main owner's run; see the [validation status](../index.md#current-host-cleanup-validation)
for the remaining native macOS, minimum-Go, human/installed and full-ticket nonclaims.
Current UI is source work in progress, not an installed release. Kitsune supplies
only cwd/argv/TTY/exit through its existing generic launch; no custom adapter or
pane/tab/workspace API is needed. The ARC-0049 Yggdrasil dependency is cancelled.
Yggdrasil-local Settings do not imply Kit projection or new Kit
inspection/group/focus/stop work; groups remain unimplemented.

[Documentation index](../index.md)
