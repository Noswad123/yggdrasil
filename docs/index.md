# Yggdrasil documentation

- [Guides](guides/index.md): task-oriented usage, including explicit
  [handoff profiles and machine selection](guides/handoff-profiles.md).
- [Handoff send](guides/handoff-send.md): offline intent, explicitly approved SSH
  metadata review and a qualification-blocked attempt after successful local Start;
  not an actual source transfer or native-qualified end-to-end workflow.
- [Architecture and interfaces](architecture/index.md): current contracts and boundaries.
- [Handoff Apply](guides/handoff-apply.md): acknowledged recovery reopening and fresh
  read-only review; confirmed public execution remains qualification-blocked.
  [Apply architecture](architecture/handoff-apply.md) owns native guards and accounting.
- [Interactive handoff](guides/handoff-interactive.md): controlling-TTY composition of
  production SDK phases, independent outcomes and explicit continuation envelopes.
- [Operations](operations/index.md): [main/helper builds](operations/handoff-build.md),
  digest provenance and explicit local-only helper installation boundaries.
- [Change and validation records](changelog/index.md): dated implementation evidence,
  kept separate from native qualification and release acceptance.
- [Handoff Collect](guides/handoff-collect.md): local-file fixture preview and explicit
  recovery/review, not live SSH Collect or apply; privacy implementation updated,
  native validation pending.
  See [Collect architecture](architecture/handoff-collect.md) for receipt/failure boundaries.
- [Developer remote Collect helper](guides/remote-collect-helper.md): read-only Linux
  intent review/capture, separate from the existing local-fixture CLI. The
  [producer architecture](architecture/handoff-remote-collect.md) owns capture protocol,
  authority and lifecycle; native acceptance remains open.
- [SSH Collect](guides/ssh-collect.md): three-phase offline preview, SSH metadata
  review and confirmed capture/private recovery, with separate Collect transport JSON.
  [Contract and publication barrier](architecture/handoff-ssh-collect.md): native
  validation pending; Collect itself does not apply source or qualify a public roundtrip.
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
- [Plans and proposals](plans/index.md): remaining requirements, including the
  [finite handoff completion checklist](plans/handoff-completion.md). Normal CLI
  interactive/Apply and helper-build code is implemented, not native/operational
  feature acceptance; public Send and Apply remain blocked.
- [Third-party notices](../THIRD_PARTY_NOTICES.md): attribution for the pinned Go modules.

The root [README](../README.md) documents private-file sharing and installation.
The existing hook guide retains its current path; this change does not reorganize it.

ARC-0047 is still in progress. Current Linux full-regression and five-package race
checks pass, including registration and provenance-qualified leftover recovery.
That scoped ARC-0047 evidence is not a current full-repository pass for the new
handoff Apply/interactive increment; its check status is in the completion checklist.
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
