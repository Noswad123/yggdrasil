# Architecture and interfaces

- [Handoff manifest foundation](handoff-manifests.md): pure internal draft-v1
  validation and affected-path review; no handoff CLI, transport or filesystem apply.
- [Explicit local source capture](handoff-capture.md): Linux selected-file metadata/
  hash capture and a gated Darwin candidate; public Mac capture awaits native review.
- [Reviewed worktree lifecycle contract](worktree-checkpoint.md): strict discovery,
  inventory, saved-plan CLI/JSON apply, explicit attempt IDs, bounds and examples.
- [Ownership and receipt kernel](worktree-ownership.md): internal durable metadata,
  cooperative writer fencing and historical receipt inspection; no effect executor.
- [Registry and reviewed creation](worktree-create.md): immutable checkout UUIDs,
  qualified reads, placement preferences and guarded Git creation.
- [Existing-checkout registration](worktree-registration.md): metadata-only hosted
  adoption, registry v2 origin typing and independent presentation after lease release.
- [Guarded attachment](worktree-attachment.md): admission-time consent, bounded
  per-effect private-store leases and partial-effect accounting; legacy APIs unchanged.
- [Observation-only reconciliation](worktree-reconciliation.md): public reviewed
  latest-slot publication without Git/attachment phase resolution.
- [Internal prepared-operation abandonment](worktree-prepared-recovery.md): explicit
  metadata-only terminal proof for pristine unstarted work under a held healthy owner;
  no resume, started/unknown-worker recovery or public action.
- [Attachment-only retry](worktree-attachment-retry.md): explicit saved-plan retry
  with original consent and clean no-effect eligibility; managed/partial cases refuse.
- [Host presentation](worktree-host-presentation.md): explicit create/reuse,
  independent create child receipts, host retry and positive settlement; no production adapters.
- [Protected-removal guards](worktree-removal-guards.md): read-only store,
  Git-loss and frozen host-authority review shared by public preview/apply.
- [Protected removal](worktree-removal.md): lease-free host bridge, operator-quiescent
  no-host boundary, typed pending evidence, exact absence permit and retirement/ACK.
- [Provenance-qualified leftover recovery](worktree-leftover-recovery.md): explicit
  remove mode, durable settled-create witness and permanent joined origin proof.

Current checkpoint: `reviewed_public_workflow`. Public apply availability is distinct
from production-host or platform qualification; see the [validation status](../index.md).

[Documentation index](../index.md)
