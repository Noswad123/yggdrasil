# Yggdrasil documentation

- [Architecture and interfaces](architecture/index.md): current contracts and boundaries.
- [Reviewed lifecycle workflow](architecture/worktree-checkpoint.md): saved-plan
  CLI/JSON create/remove/open, explicit stage attempts, limits and safe inspection.
- [Host presentation](architecture/worktree-host-presentation.md): composed create
  outcomes, reuse/retry/settlement and explicit adapter boundaries.
- [Protected removal](architecture/worktree-removal.md): lock-free host attestations,
  original consent, Git loss checks and the unverified no-host runtime boundary.
- [Existing-checkout registration](architecture/worktree-registration.md): explicit
  hosted open can register main/linked/detached checkouts with positive private-store
  absence; metadata-only adoption gives no removal authority.
- [Leftover recovery](architecture/worktree-leftover-recovery.md): reviewed remove
  mode for settled-create provenance, joined recovery proof and retained uncertainty.
- [Attachment hooks](hooks.md): existing opt-in attachment, original-hook preservation and recovery.
- [Plans and proposals](plans/index.md): unimplemented directions, including the
  proposed reusable remote development handoff contract.
- [Third-party notices](../THIRD_PARTY_NOTICES.md): attribution for the pinned Go modules.

The root [README](../README.md) documents private-file sharing and installation.
The existing hook guide retains its current path; this change does not reorganize it.

ARC-0047 is still in progress. Current Linux full-regression and five-package race
checks pass, including registration and provenance-qualified leftover recovery.
Darwin arm64 CLI/worktree/store test binaries cross-compile; this is compile-only.
The canonical ARC-0047 ticket owns exact commands, corrected failures, reruns and
cleanup evidence; this documentation is not another ledger or a full-ticket
completion claim.
Native macOS, minimum Go 1.23 and installed acceptance remain unqualified.
The Go 1.23 reference records the earlier ARC-0047 target, not this feature branch's
current build requirement: the approved handoff portability work now requires Go
1.26+. No older qualification evidence is promoted to that new baseline.
Initialized-store adoption, witness-less/uncertain or de-registered orphan cleanup,
stale-owner recovery and production host integration remain conservative unsupported
classes. Earlier checkpoint evidence on architecture pages is explicitly historical.
