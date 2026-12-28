# Yggdrasil documentation

Task-oriented guides, interface contracts and maintenance procedures for the combined
development source; source availability is not installation or native acceptance.

- [Guides](guides/index.md): task-oriented usage, including explicit
  [handoff profiles and machine selection](guides/handoff-profiles.md).
- [Handoff send](guides/handoff-send.md): offline intent, explicitly approved SSH
  metadata review and a qualification-blocked attempt after successful local Start;
  not an actual source transfer or native-qualified end-to-end workflow.
- [Git UI preview](guides/git-ui.md): launch the development lazygit-derived UI;
  native listing/switching, selected details/private-path status and reviewed
  create/remove/Initialize/Attach/single-file Track, placement/label Settings,
  and read-only known-operation UUID inspection, without existing config import.
- [Native Git UI architecture](architecture/git-ui.md): typed backend, source/selection
  guards, bounded metadata-only details, one-shot review/Apply ownership, isolated
  configuration, historical inspection fences and raw mutation denial.
- [Upstream maintenance and validation](operations/lazygit-source.md): pinned module
  provenance, patch replay and explicit root/nested-module checks.
- [Architecture and interfaces](architecture/index.md): current contracts and boundaries.
- [Standalone worktree UI](architecture/worktree-ui.md): compact human-first browser,
  Catppuccin Mocha, Vim-like Normal/Insert controls, explicit create/remove and
  [Recovery review](architecture/worktree-ui.md#recovery-state-and-authority),
  full native details, directory-only Open, local Settings and joined shutdown behavior.
- [Preferences and Settings](architecture/worktree-preferences.md): separate placement
  and exact-checkout labels/page-local order, explicit one-document review/Save,
  physical publication guards and conservative capacity compatibility.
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
  CLI/JSON native create/remove, directory-only Open, attachment/observe attempts,
  limits and safe inspection.
- [Legacy host history](architecture/worktree-host-presentation.md): host execution
  retired; strict read-only replay, joined composition and permanent removal fences.
- [Protected removal](architecture/worktree-removal.md): full-scope operator-quiescence
  proof, original consent, Git loss checks and unverified runtime visibility.
- [Legacy registration history](architecture/worktree-registration.md): retained
  metadata-only adoption origins and interruption cuts, with no new admission or
  native-created removal authority.
- [Leftover recovery](architecture/worktree-leftover-recovery.md): reviewed remove
  mode for settled-create provenance, joined recovery proof and retained uncertainty.
- [Attachment hooks](hooks.md): existing opt-in attachment, original-hook preservation and recovery.
- [Plans and proposals](plans/index.md): remaining requirements, including the
  [finite handoff completion checklist](plans/handoff-completion.md). Normal CLI
  interactive/Apply and helper-build code is implemented, not native/operational
  feature acceptance; public Send and Apply remain blocked.
- [Third-party notices](../THIRD_PARTY_NOTICES.md): attribution for the pinned Go modules.

The combined main binary requires Go 1.27+. Handoff helpers build using the selected
local toolchain; their availability does not establish independent Go 1.26 compatibility.
The checkpoint evidence and
minimum-Go-1.23 statements below describe the earlier worktree-only source, not
this branch's minimum or qualification. Exact slice validation lives in ARC-0087
and its ARC-0083/0084/0085 implementation tickets; ARC-0085 owns native create/remove
evidence, and ARC-0086 records the bounded combined Linux qualification.

The root [README](../README.md) documents private-file sharing and installation.
The existing hook guide retains its current path; this change does not reorganize it.

ARC-0047 is still in progress. Earlier ARC-0047 checkpoint evidence reported Linux
full-regression and five-package race checks passing, including registration and
provenance-qualified leftover recovery. Darwin arm64 CLI/worktree/store test
binaries cross-compiled; this is compile-only, not qualification of the new UI slice.
That scoped evidence is not validation of the merged handoff implementation; see
its [completion checklist](plans/handoff-completion.md) and
[implementation record](changelog/2026-12-23-handoff-implementation.md).
The canonical ARC-0047 ticket owns exact commands, corrected failures, reruns and
cleanup evidence; this documentation is not another ledger or a full-ticket
completion claim.
Native macOS, minimum Go 1.23 and installed acceptance remain unqualified.
The Go 1.23 reference records the earlier ARC-0047 target, not the repository's
current build requirement: the handoff portability baseline was Go 1.26+ before
native Git UI integration raised the combined main binary requirement to Go 1.27+.
No older qualification evidence is promoted to that new baseline.
Initialized-store adoption, witness-less/uncertain or de-registered orphan cleanup,
and stale-owner recovery remain conservative unsupported classes. Host execution is
retired, not an integration awaiting a producer. Earlier checkpoint evidence on
architecture pages is explicitly historical.

ARC-0048 remains standalone UI work in progress in source, not an installed update
or full-ticket completion. The approved Kitsune boundary is cwd/argv/TTY/exit only;
no pane/tab/workspace API integration is required. The user confirmed the existing
generic Prefix+`y` zoomed-pane launch works. No custom host adapter is needed, and
the ARC-0049 Yggdrasil dependency is cancelled. Host catalogs, adapter interfaces,
executors and registration admission have been removed; legacy codecs/readers
retain exact historical replay and joined inspection. Known successful or unresolved
host history blocks removal forever with this binary, not until a provider returns.
Validated settled failed/no-effect history clears only the host component; all
native removal guards remain. Force, acknowledgement and provider absence cannot
establish closure. Settings are Yggdrasil-local, not Kit
projection; groups remain unimplemented. No new Kit inspection/group/focus/stop plan
is introduced here.

**Historical first-slice evidence:** full Linux regression, focused
UI/CLI race checks and owned Linux PTY browser checks passed (Ctrl+Q exit 0, Ctrl+C
and SIGTERM exit 130, terminal attributes restored, no storage writes). CLI/UI/domain/
store test binaries cross-compiled for Darwin arm64. That earlier broader
all-package race attempt exceeded its outer command envelope and remains an
incomplete historical run, distinct from the later passing six-package race
gate below. Native
macOS, minimum Go 1.23 and full ARC-0048 completion are not
claimed by that evidence.

**Historical Vim/Catppuccin redesign evidence:** scoped UI/CLI tests and race checks
passed, and CLI/UI test binaries cross-compiled for Darwin arm64. An owned Linux PTY exercised
Vim modes, search, native preview, pasted-command refusal, details, resizing,
Mocha truecolor and normal quit with terminal restoration. Viewport regression
tests cover active editors, resize anchors and clamped navigation. The full native
Backend/SavedPlan contract and exact acknowledgement matching remain unchanged;
this was presentation/input work, not a domain change.

**Recovery source:** Inventory/Result `R` opens a no-call form for an
original operation UUID. Only Engine `operation.retry` stage `attachment` and
`operation.reconcile` mode `observe` are exposed through native preview, frozen
review and explicit apply. Inspection is read-only; Observe writes metadata, not
resolved execution; retry eligibility/consent and all dirty/private/root guards
remain native. No operation-list API, receipt-directory scan, new UI history
persistence or automatic eligibility inference is added. There is no host provider
or group UI. The separate local preference editor is documented in
[Preferences and Settings](architecture/worktree-preferences.md).

**Historical Recovery evidence:** focused UI/CLI tests and race checks passed,
and Darwin CLI/UI compilation passed (compile-only). An owned Linux PTY exercised
manual Recovery entry, inspection,
refused preview, non-applying paste/form keys and joined terminal restoration with
no storage writes. Observe recording success remains separate from unknown execution
phases. Review findings on retained-attempt loss, latest-request attribution and
inspection summaries were fixed and re-reviewed. No additional dependency, full-suite,
native macOS, minimum Go 1.23, installed acceptance or full ARC-0048 claim follows.
The canonical ticket owns exact evidence; repository docs do not duplicate its
timings or execution ledger.

**Preferences source (validation evidence predates host cleanup):** user-selected
Settings supports future-create
placement defaults and presentation-only labels/order through explicit Go metadata
services, not new JSON lifecycle actions or Kit resource APIs. Full Linux regression,
focused preference/ownership race checks and full UI/CLI race checks passed. CLI/UI/
domain test binaries cross-compile for Darwin arm64. Owned Linux PTYs verified
label Save/reload, independent placement Save, page-order Save and terminal
restoration without Git/private-store effects. The canonical ticket records exact
commands, an initial terminal-marker harness failure, reruns and cleanup. No additional dependency,
installation, native macOS, minimum Go 1.23 or full-ticket qualification is claimed.
User playground state is outside this documentation work and was untouched.

## Current host-cleanup validation

This section records the main owner's historical pre-handoff host-cleanup checkpoint. Those
gates **passed** after the independent-review fixes; the original documentation
pass did not rerun them. They are not full-repository totals for the merged handoff
tree or this native Git UI merge; see the earlier handoff
[integration validation](changelog/2026-12-23-handoff-implementation.md#merged-main-integration-validation).

- Full `make check`: all six packages passed, with readonly module mode,
  parallelism 2, verbose tests, a 20-minute test timeout and the actual
  `YGG_TEST_BINARY` enabled.
- Full instrumented race checks: all six packages passed with
  `GORACE=atexit_sleep_ms=0`. This was the completed checkpoint gate, not the earlier
  incomplete race attempt described above.
- Darwin arm64 CLI/core/UI/store `test -c` cross-compilation passed in the same
  owned run; this is compile-only, not native macOS execution.

Passing characterization includes strict direct-host `operation.inspect`, exact
full-receipt/proof-version matching, reuse root-digest joins, prepared registration
before/after registry publication, static-byte goldens and settled failed/no-effect
history followed by actual native removal. Native plain leftover replay retains
unknown disposition and the last confirmed child when its recovery join is broken.
CLI host flags fail parsing with usage exit 2 and no effects; help exposes only
attachment retry/observe reconciliation. Exact known retired machine replay stays
read-only and unadvertised; new host requests refuse before effects. Native public,
UI, Recovery and preferences coverage remains, with no new UI features.

All run-owned scratch was cleaned; no new dependencies, installation or user-state
changes were reported. Native macOS, minimum Go 1.23, human/installed acceptance
and full ARC-0047/0048 completion remain **unqualified**. Exact commands, timings,
failures, fixes, reruns and cleanup evidence belong only to the canonical ticket.

Registry v1/v2 origins, tombstones and budgets remain readable without migration,
rewrites or capacity shrink. No cleanup/data erasure or stale-lock breaking is
authorized by these docs: host cleanup is source-only, not on-disk cleanup or
forgetting bindings. Known successful/unresolved host history still blocks removal
forever with this binary, including with force, operator acknowledgement or provider
absence. No source, module, configuration, Kit API/network or playground changes
are part of this documentation update.
