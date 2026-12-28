# Native Git UI integration

The combined development app preserves Yggdrasil's engine/history and carries a
pinned lazygit source module. Bare `ygg` (or explicit `ygg git ui`) owns one terminal loop;
the old worktree TUI is never nested inside it. Ordinary Git panels use upstream
behavior; native worktree reads and reviewed lifecycle use the existing Engine contract.

## Composition

```text
cmd/ygg -> internal/gitui -> app.RunEmbedded (carried lazygit module)
                 |                     |
                 +-- Engine APIs <-- typed WorktreeBackend
```

The neutral `pkg/worktreebackend.Backend` retains `List` and `ResolveSwitch`.
An optional typed `Lifecycle` adds preparation and Apply without raw JSON or Core
requests/receipts crossing the boundary. Independent allowlisted DTOs carry selection,
review and outcome facts. The root adapter may import Ygg `internal` packages;
the nested module does not. Root require/replace keeps upstream import paths intact.

After global flags are parsed, no command routes through the same Git UI entrypoint
as explicit `git ui`. The default source remains `.` and is normalized to its actual
checkout before the embedded app can change CWD; `-C` overrides it. Explicit help,
existing subcommands/API outputs, editor-worker/process-anchor precedence and
`worktree ui` retain their routing. Non-interactive bare invocations fail the normal
TTY gate, not a help fallback. Non-repository sources fail discovery without init.
The combined module deliberately requires Go 1.27; it does not retain a Go 1.23
minimum merely because the worktree-only baseline declared one.

## Inventory and switching

The adapter calls Engine capabilities/list under one bounded context and collects
all pages with stable source, repository, total and revision. Correlation, response
size, progress, duplicate and 4,096-row limits fail closed. No partial result or
native-read refusal is replaced by raw Git inventory.

The upstream loader preserves Git-directory current/main identity, unique names,
current-first order and rebase/bisect branch enrichment. Git-directory enrichment
uses bounded workers. Failed refreshes retain prior rows as unavailable and surface
the error; occupancy-sensitive operations cannot treat uncertainty as no occupants.

Switch preparation captures the original physical reference, optional registered ID,
source and request/UI context. Read-only Engine Open revalidates the selected path
on a worker. The UI owner rejects stale, superseded, cancelled or busy completions
before changing CWD/environment/state. Failed target/configuration preparation keeps
the source binding usable; successful rebinding precedes breadcrumb publication.
Reset and shutdown cancel/join native reads and invalidate late callbacks.

Ordinary available, main, locked and detached checkouts can switch without adoption.
Bare, unavailable and prunable targets refuse. An originally absent registered ID
may become present if the original physical reference still matches. Open remains
an observation, not a filesystem reservation or an atomic exclusion of external edits.

## Selected-worktree details

The existing Worktrees main panel renders native details automatically; it adds no
history browser or additional action. An optional neutral `DetailsReader` extends
the backend without changing existing read-only implementations. The root adapter
uses the Engine's Go-only `ReadCheckoutDetails` service rather than weakening the
strict list/Open envelopes or adding a generic JSON action.

Fresh inventory/registry observations bind repository/common directory, the source
checkout's physical reference and the exact selected target reference/optional ID.
The service checks pinned lifecycle roots and requalifies the selection after the
private-status observation. Main, unmanaged, locked and detached selections need no
adoption. Missing/bare/prunable rows disclose unavailability without probing a path
that lacks a qualified physical reference. Busy/blocked identity reads refuse.

Private-path observations use bounded store guards and shallow configuration/root/
link metadata only. They do not acquire locks, initialize or repair storage, execute
private-repository Git, read mapped bodies or traverse private history/descendants.
Source/main index and HEAD ownership names are collected once per observation;
physical alias checks and existing resource limits still apply. Relative mapping
paths/status enums are allowlisted at the adapter; raw errors, configuration, consent,
symlink destinations and private evidence never cross into the carried UI.

The observation states `observed`, `unconfigured`, `busy`, `blocked`, `limit` and
`unavailable` remain distinct. Only proven store absence is unconfigured. Configured
mapping roots use `linked`, `tracked`, `store-missing`, `conflict` and `missing`; none
claims private contents are correct or that removal/attachment is authorized.
Attachment receipt history and runtime activity remain unobserved, not inferred.

Each read runs on a bounded background worker. Completion must still match the
request, source/target selection, repository generation, side-panel owner and native
admission generation. Scrolling/focusing the main pane does not invalidate its owning
Worktrees selection. Switching rows/panels/repositories, helper reset and shutdown
invalidate late completions; reset/shutdown cancel and join the reader. Final view
writes retain the same owner/generation fence through the string task's asynchronous
boundary. Unchanged pending reads survive repeated refreshes, and ordinary foreground
refresh work does not count as native lifecycle Busy. Same-selection rereads retain
a clearly marked previous observation and viewport; new selections and errors clear
old private rows. Embedded Worktrees supports the normal main-focus controller
without classifying the metadata as actionable diff content.
Identity/path values are fully ASCII-escaped. Existing standalone lazygit rendering
is unchanged, and ordinary Git panels still use their upstream workflows.

Registry receipt enumeration/validation has cooperative context-aware variants so
details stop scheduling further bounded reads after cancellation. Existing helper
APIs retain compatibility wrappers; no registry format or lifecycle authority changes.

## Known-operation inspection

### Overview

Embedded Worktrees uppercase `I` is a repository/current-source-scoped historical
read, independent of the selected target. `keybinding.worktrees.inspect` is
configurable; lowercase `i` still initializes private sharing. This increment was
committed in `dca2a81` and is included in the merged source. That does not establish
or authorize installation; earlier acceptance does not qualify the new control.

### API / Interfaces

Optional `worktreebackend.OperationInspector.InspectOperation(ctx, Source, string)`
returns an allowlisted `Inspection` DTO. The root adapter calls `Engine.Handle`
with existing action `operation.inspect`, without mutation fields. No new public
JSON action or Core mutation is introduced. `Source` binds source path, repository,
common Git directory and physical current-source reference, not a selected target.

`Inspection.Disposition` describes the read response, **not operation success**.
Each `InspectedReceipt` carries the recorded original source plus stored operation/
action, status, revision, pending phase, Git/attachment/setup/presentation phases,
error code, target path/branch/base and optional checkout ID/reference. Joined legacy
presentation receipts remain separate evidence. Raw plans, consent, proofs and
private bytes never cross this display boundary; diagnostics are allowlisted and
external text is escaped. Malformed, future-schema or contradictory typed replies
refuse rather than being downgraded to apparently valid history.

### Data Flow

1. Capture current-source identity, repository/UI context and Session generation.
   Accept only a literal complete lowercase canonical UUID, version 1–8 and RFC
   variant. Do not trim, lowercase, unquote or accept prefixes/session review keys.
2. Within one 10-second read context, check capability and qualified source
   inventory, request existing Engine inspection, validate correlation/schema/join
   evidence, then requalify current-source inventory and admission generation.
3. A cancellable, joinable worker returns detached display facts. Publication checks
   request/draft ownership, physical current source, repository/context, Session
   generation and exact loading-dialog ownership again, including queued menu
   creation. Stale completions never paint over another dialog or repository.
4. Display a scrollable historical popup with only Back: Ctrl+d/u and `gg`/`G`
   scroll; Enter/Esc/Back closes. Reset/shutdown cancel and join readers. Inspection
   does not enter Session admission, consume its 32 outcomes, change admission
   generation or alter mutation-derived exit status. Full mutation capacity alone
   does not block a read when no Apply is active; active Apply/busy UI refuses.

### Edge Cases

Response `succeeded` can contain prepared, failed or uncertain recorded work. History
is not current filesystem/runtime health, live worker proof or evidence of no
external effects when a receipt is absent. The recorded original source may differ
from the lookup source; the original source or target may have been removed.

Existing [Core inspection qualification](worktree-ownership.md#capacity-and-inspection)
and execution-root guards remain authoritative. The UI's additional registry-qualified
source inventory can block otherwise readable history. Some legacy cross-source and
missing-original-source cases are supported; guarded cases still refuse, without
bypass. Busy locks are never removed. Native create/remove and supported legacy
durable IDs are inputs; Initialize/Track/Attach/Settings keys are session-local and
not UUID-inspectable.

There is no Save/Apply, retry, reconcile, repair, lock removal, auto-resume or history
browser. Inspection itself is nonmutating, not a global promise of no UI writes:
[startup namespaces](#configuration-and-embedded-policy) can create UI config/state.

### Example usage

See [Inspect a known operation](../guides/git-ui.md#inspect-a-known-operation): open
Worktrees `I`, enter an existing durable UUID literally, read the stored evidence,
then close with Back. No review approval or mutation follows.

### Related files

- [Root inspection adapter](../../internal/gitui/inspection.go) and
  [current-source qualification](../../internal/gitui/settings.go).
- [Core request dispatch](../../internal/worktree/preview.go) and
  [receipt observation](../../internal/worktree/receipts.go).

## Mutation boundary

Non-nil immutable embedding services select host policy. Raw worktree New,
Delete and Detach refuse at bindings/helpers/commands, including branch/ref menus,
force retries, nested worktree directories and recursive ancestor removal. Missing
backend services fail closed. No mutation continuation may delete a branch after a
refused worktree action.

Ordinary unoccupied branch deletion remains supported, with fresh source/common-
metadata and occupancy checks before effects. Explicit current-branch forwarding
remains supported; forwarding to other checkouts and changed/rebasing/bisecting
targets refuses. Deletion has a stricter occupancy policy than forwarding.

Dedicated Worktrees `n`/`d` use the optional native create/remove lifecycle interface;
`i`/`a`/`t` use optional Initialize/Attach/Track preparers; `S` uses optional Settings.
All use the same session Apply owner. They do
not call raw helpers or accept branch-deletion continuations. Missing capabilities
leave actions unavailable, with no raw-Git/store fallback.

This is not a sandbox: explicitly configured shell commands, editors and Git hooks
can run user commands. Native Settings covers placement/labels only; private-file
configuration editing, richer creation modes and
recovery controls remain later work; existing CLI and worktree UI remain available.

## Reviewed native lifecycle

For create/remove, the root-owned review is an unexported capability containing the deep-owned complete
public plan. Its detached summary carries no private consent or raw evidence.
Apply rejects foreign, typed-nil, consumed, concurrent and over-capacity requests
before Engine effects. It constructs only `SavedPlanRequest` from the frozen plan,
preserving original omitted defaults, operation UUID and native expected guards.

Preparation binds captured source and target physical references as well as source/
repository/common-directory identity. New/existing local branches are supported;
blank path keeps native placement, and a new resolved checkout cannot overlap GUI
roots. Removal uses registered ID/ref selection only, requires operator-quiescence
acknowledgement and excludes main/current/locked/unavailable/prunable/bare targets.
Force requires separate loss acknowledgement and a fresh preview; it never bypasses
native private-data, root, identity or retained-history protection.

Frozen review reuses the menu shell with opt-in explicit activation. Back is row zero;
Enter/Esc return Back, Space cannot approve, physical unmodified `y` and Apply-row
double-click are the only approvals. Bracketed paste and configurable-binding
collisions cannot approve. Every Back/edit/cancel invalidates retained callbacks.
Externally derived identities/choices/warnings render as complete ASCII escapes,
without changing their literal capability values or truncating target identity.

A session coordinator atomically consumes/registers admission before starting its
Apply worker. It survives helper replacement. Background refresh pauses before
admission; its waiting-status observer joins actual completion independently of UI
notification. Late reads spanning an admission cannot publish intermediate inventory.
The bounded collection retains every admitted result (32), including earlier failures.

Valid native evidence is retained even after context cancellation. A malformed or
uncorrelated admitted result becomes an unconfirmed unknown, not a safe refusal.
Success requires completed, non-pending/error-free native receipt evidence and
action-appropriate successful phases. Conservative native unknowns remain unknown,
even if some phases succeeded. `Native`/`Unconfirmed` describe evidence validation;
they do not replace the native disposition or establish absence of effects.

## Reviewed attachment

`AttachmentPreparer` is an optional neutral preparation capability beside durable
create/remove. The root adapter uses Engine `PrepareCheckoutAttach` and
`ApplyCheckoutAttach` Go-only methods, not a new JSON action, create/retry receipt,
legacy CLI subprocess or unguarded `Manager.Attach`. An unexported one-shot backend
review owns an opaque native plan; copies of display summaries cannot edit authority.

Preparation freezes normalized roots, source and target physical references, optional
original target ID, inventory revision, ancestor identities and qualified lifecycle
evidence. Store authority freezes original consent/configuration, mapping kinds and
exact linked/missing states, target leaf/ancestor identities, original/proposed
exclude bytes and exact parent effects. Validation recomputes only to compare; it
never renews the original approval. Existing equivalent relative links accepted by
read-only status can still be refused by attachment's stricter exact-link semantics.

Absent or supported preferences-seed namespaces may be initialized only when the
frozen review authorizes that effect. Guarded common-owner preflight validates the
original scope and store plan before namespace/pin publication. Existing namespaces
and retained records must remain qualified and root-compatible; partial metadata is
blocked rather than adopted. No registry `Ensure`, registration, private-store init,
import, snapshot, mapping picker or Wyrm dependency is introduced. Managed hooks are
initially refused at capture and execution; their authorization contract is not bypassed.

The synchronous execution order is common owner, hook-management fence, owner mutex,
store session and short private-store leases. Git runs outside private leases. Every
effect checks original evidence plus this attempt's explicitly recorded own progress;
foreign equivalent links/parents/excludes do not become approved effects. Canonical
mapping trees and both target/private-filesystem mapping aliases remain checked.
The private history is not executed or read as content; bounded initial structural
validation is not redundantly repeated at every reviewed effect fence.

Preparation/validation and existing attachment callers keep the 16,384-operation
metadata budget. A fresh consumed reviewed-Apply guard gets one fixed 65,536-operation
budget for the additional frozen-proof/lease checks; its counter never resets across
fences or leases. Configuration, mapping, entry, output and path limits remain, and
the entire Apply inherits a maximum 120-second deadline. This finite headroom is not
a guarantee every maximum-sized plan completes. Exhaustion/interruption after effects
and unhealthy release remain unknown, not a successful or zero-effect result.

Session-local `attach-...` review keys use a separate admission namespace from durable
operation UUIDs and share the same 32-result capacity and admission generation. Attach
outcomes have no durable receipt/operation ID; retained reporting discloses source,
target, metadata initialization/uncertainty, attachment attempt/change/link counts and
store/coordinator release health. Overall unknown never excuses contradictory
attachment sub-phase evidence. A validated completed attachment phase can remain
known even when coordinator closure leaves the overall outcome unknown.

The existing explicit two-item review keeps Back first and physical approval only.
Reserved Ctrl+d/u half-page scrolling and `gg`/`G` top/bottom navigation expose all
frozen text without moving authority or approving. The `g` prefix belongs only to
the current prompt/focus and is cleared by other keys, prompt replacement or focus
changes. Hardware Page/Home/End keys remain compatibility aliases.
A configurable `worktrees.attach` binding defaults to `a` only in the
embedded controller. Back invalidates Attach review rather than opening a remove
draft. Ordinary standalone bindings, CLI contracts and existing hook behavior remain.
Native outcome popups separately opt into prompt scrolling, start at the top after
layout and retain/clamp their reading position. They do not acquire explicit-review
approval behavior. Scroll bounds use actual rendered lines and usable inner height;
the opt-in policy is reset when a new ordinary menu is created.

## Reviewed single-file Track

Optional `TrackPreparer` feeds the same one-shot session owner with a distinct
`track-...` key and Track summary. Engine `PrepareCheckoutTrack`/`ApplyCheckoutTrack`
are Go-only services: no JSON action, CLI subprocess, attachment impersonation,
registration, private initialization or durable operation receipt is introduced.
The path is literal and selected-checkout-relative. Existing lifecycle root/selection/
registry qualification and explicitly reviewed namespace initialization follow Attach.

An opaque store plan freezes source metadata including ctime, original/next v2 config,
candidate-only exclude proposal, private history capability, absent central/backup
destinations and ancestor identities. Preview is content-free. Apply acquires at most
8 MiB from the approved regular file after consuming authority, using no-follow
descriptor/path checks before and after reads. Backup readback is separately bounded;
matching metadata is a cooperative version model, not exact preview-content identity.

Volatile Git-ownedness is proved over the complete union of main/selected index and
HEAD names. Only exact duplicate names share alias-comparison work. An original
metadata proof binds ordinary index bytes/format, shared common packed refs, genuine
unborn state, HEAD/config/ignore inputs and physical alias witnesses. Outside and
inside leases, inode/mode/size/mtime/ctime checks reject drift without rerunning full
inventories at every effect. Store/history approval is never refreshed. Fixed ignore
probes disable default external user excludes; repository ignore inputs and the
reviewed `info/exclude` bytes remain guarded. Unsupported source layouts refuse.

Private Git is qualified by a bounded closed config/control/loose-object metadata
capability, not by executing setup in the live private repository. Git runs only in
owned isolated bare staging with an approved read-only object alternate and sanitized
fixed plumbing. Preview inspects commit/tree metadata, never blob values or commit
messages. The import inserts one blob and rebuilds only its ancestor trees, preserving
every unaffected committed mode/OID/subtree even when live mappings have changed.

Live publication uses the existing private-store lease: no-clobber object publication
and an expected-old loose `main` ref write/rename under Git's lock-file convention.
No Git subprocess spans a lease. This serializes with legacy store commands, not
arbitrary external Git writers or hostile ancestor races. No packed backend or reflog
writer is added. Unsupported private config/history fails closed without migration.

After central/history/exclude publication, the original moves without replacement
to a unique retained backup, is verified and made 0600, then the exact shared link
and v2 configuration are published. EXDEV has no copy/delete fallback. Every effect
accepts only original evidence plus verified own progress. Owned staging cleanup
cannot prune published objects or retained originals and remains bounded after
deadline exhaustion. The default 16,384-node preview/validation and one 65,536-node,
120-second Apply envelope remain; counters never replenish across phases/leases.

Track outcomes separately report staging, central copy, objects, checkpoint, excludes,
backup, source movement, source link and configuration, plus acquisition, cleanup,
store/coordinator release and lifecycle initialization. Phase ordering, metadata-before-
import, exact-size confirmed staging and old/new checkpoint invariants remain required
even under overall unknown. Backup-parent uncertainty does not falsely imply source
movement. Known partials retain precise facts; uncertain effects are never success or
zero effects. No automatic rewind, source restoration, cleanup or retry is authorized.

The existing CLI Track retains its whole-live-store snapshot semantics. The native
review explicitly discloses import-only history, live shared-edit behavior, retained
backup and first-slice compatibility limits. Its input prompt preserves whitespace;
review/result navigation and physical approval remain the established Vim controls.

## Explicit private-store initialization

Optional `PrivateStoreInitializer` extends only the Go/UI boundary. Bare startup,
inventory/details, Attach and Track never invoke it implicitly. Engine
`PreparePrivateStoreInitialize`/`ApplyPrivateStoreInitialize` use the same frozen
source/selected reference, optional ID, root/lifecycle evidence, common owner,
hook fence, shared session capacity and explicit-review contract. Results are
session-local `initialize-...` keys, not new JSON actions or operation receipts.

The store plan requires the entire derived hash root to be absent and freezes the
ordered missing DataRoot parents, existing ancestor identities, managed-marker
absence and exact metadata bytes. Existing healthy, empty, malformed or partial
roots all refuse: the action is not legacy `Manager.Init`, adoption or repair.
Parents are created one at a time from original authority plus recorded own
identities, never unrestricted `MkdirAll` followed by a fresh baseline. Existing
directories are not chmodded. A shared missing ancestor that lifecycle setup
would create is rejected at preparation before lifecycle/private effects.

Apply builds ten fixed directories and three metadata files in owned sibling
staging. It writes empty v2 mappings, ordinary SHA-1 private config and symbolic
unborn `main` without executing private Git or importing data. An identity/token
lock moves with atomic no-replace directory publication, excluding legacy store
writers through verification. No plain rename/copy-delete fallback is allowed.
The staged inode, finite layout and parent sync establish publication and
durability separately. Post-rename lock retarget/release bookkeeping is fixed-size
and independent of cancellation/exhaustion; it never resets the execution meter.

Only owned unpublished staging can be cleaned. Published roots, foreign winners,
replacement locks and parent directories are never rollback targets. Independent
effects cover parent creation/count, staging, publication (including definitive
`not_published`), durability and store/coordinator release/cleanup. Known published
facts remain valid under overall unknown. Unconfirmed staging requires an overall
unknown envelope even when healthy cleanup makes the store's scratch-only failure
known. Malformed typed evidence becomes a non-native unknown without effects.

Lifecycle namespace/StateRoot binding may be initialized only when explicitly
reviewed. That can remain after private initialization fails; no permanent DataRoot
pin, checkout registration, file/link/exclude/index edit, checkpoint or durable
setup history is manufactured. Legacy CLI initialization semantics remain unchanged.
The same 16,384-node preview/validation, single 65,536-node reviewed Apply and total
120-second deadline/owned-cleanup rules apply.

## Native Settings

### Overview

Embedded Worktrees `S` opens a menu for future-create placement and the selected
exact checkout's presentation label (`keybinding.worktrees.settings` is configurable).
The canonical
[preferences contract](worktree-preferences.md#documents-and-identity) owns the
two-document schema and physical publication rules; its standalone UI controls and
order editing are not embedded Settings controls.

### API / Interfaces

Optional `worktreebackend.Settings` provides `ReadSettings`, `PreparePlacement` and
`PrepareLabel`. Its opaque snapshot owns original placement/label observations and
inventory; detached summaries are display data, not authority. The root adapter
uses the existing optional `worktreeui.PreferencesBackend` read/review/Save methods.
Unsupported backends remain unavailable: no new JSON actions, fallback Engine,
raw-Git helper or separate Apply worker/session is introduced.

### Data Flow

1. Read captures source/repository/common-directory and physical source reference,
   both original preference observations, inventory and admission generation.
   Each document has independent readiness/error reporting.
2. Edit drafts one document. Placement affects future defaulted creates only;
   blank saves explicit v1 sibling defaults, never file deletion, relocation or
   directory creation. Label editing binds the exact eligible selected reference;
   blank clears its label while preserving its entry, other entries and order.
3. Preparation freezes the original observation and exact proposal in a one-shot
   review. Back retains the original snapshot, never rebases to a fresh read.
   Back is first; only physical unmodified `y` or Apply-row double-click approves.
   Enter/Esc/Space, bracketed paste and configurable-key collisions cannot approve.
4. Save enters the **existing single Session**, sharing its 32-outcome capacity
   with Initialize, Track, Attach, create and remove. Any admission invalidates
   Settings snapshots/reviews. Save revalidates original source/ref scope, physical
   identities and both-document identity/byte-or-absence CAS evidence under native
   cooperative ownership; equivalent fresh observations cannot renew approval.
5. Exactly one document is published. Explicitly reviewed effects may initialize
   lifecycle coordination under StateRoot and the common-Git owner pin only: no
   private-store initialization, Git mutation, adoption or durable receipt.
   Reopen Settings for fresh observations before another save.

Labels render alongside path-derived names and join search; path-derived IDs,
names, selection and current-first inventory order remain unchanged. Persisted
order data is preserved, not applied or editable here. There are no groups,
Save-all, cross-document transaction or new browser.

### Edge Cases

Only proven absence supplies defaults. Malformed, unreadable or future-version
documents remain explicit errors and are neither defaulted nor repaired. Independent
field readiness does not bypass both-document Save validation. Labels use strict
UTF-8 validation, a 128-byte maximum, and no control/format characters or line
separators; invalid proposals refuse rather than normalize.

`settings-...` references are session-local, not durable receipts or
`operation.inspect` inputs. Outcomes independently report publication
(`not_published`, `unconfirmed`, `synced`) and confirmed namespace initialization.
Success requires synced publication **and no error**, including owner closure;
publication alone is not overall success. Panic or unreturned effect evidence
remains unknown, never proof of no effects. Publication/coordination may remain
after failure; no automatic rollback, repair or retry is authorized.

### Example usage

See the [Settings workflow](../guides/git-ui.md#native-settings): select a checkout,
open `S`, edit one field, request its Save review, then physically approve. A second
document needs a newly opened Settings snapshot and separate review/admission.

### Related files

- [Root Settings adapter](../../internal/gitui/settings.go).
- [Shared preference schema/label editing](../../internal/worktreeui/preferences.go)
  and [service validation](../../internal/worktreeui/preferences_service.go).
- [Native observation/review/publication](../../internal/worktree/preferences_state.go).

## Lifecycle shutdown

Ordinary quit/terminal failure closes admission, stops replaceable reads, joins Apply
and its status/pause observer, joins signal watching, then closes the terminal and
restores process state. Ordinary quit does not cancel Apply or claim rollback.
Explicit OS interruption or physical Ctrl-C requests cooperative cancellation and
still joins. The reader's captured-session hook remains active after the UI loop
stops, so raw-mode Ctrl-C can cancel an operation being joined; reader-owned paste,
release and modifier checks exclude pasted/control notifications. Input queued after
loop exit is discarded, not executed. Unmarked paste is inherently indistinguishable
from typing; internal `EventInterrupt` is not an operator cancellation signal.

The root CLI reports copied outcomes only after restoration, with native phase/error
facts, source/operation IDs and separate GUI/interruption error. Earlier uncertainty
cannot be overwritten by a later success. No retry, branch deletion, repository switch
or recovery Apply follows automatically. Existing inspection/recovery commands require
the same original data/state roots and explicit operator action.
Session-local Settings/Initialize/Attach/Track reports do not offer durable operation-inspection authority.

## Configuration and embedded policy

Paths are resolved/frozen before upstream changes process CWD. Defaults are:

| Purpose | Namespace |
| --- | --- |
| Git-UI config | `$XDG_CONFIG_HOME/yggdrasil/git-ui` |
| Git-UI state, lock and PR cache | `$XDG_STATE_HOME/yggdrasil/git-ui` |
| Owned temporary UI data | `$XDG_CACHE_HOME/yggdrasil/git-ui/tmp` |

HOME fallbacks use `.config`, `.local/state` and `.cache`. Native data/lifecycle roots
remain separate. Unsafe overlaps, checkout/Git-metadata locations and UI namespace
symlink redirects refuse. UI config/state files can be created in the new namespace;
that does not initialize a private store or lifecycle namespace. Explicitly approved
native create or reviewed Settings/Attach/Track may initialize lifecycle metadata
through the Engine without initializing a private store. Explicit Initialize reviews
private-store creation separately.

Embedded configuration ignores legacy `CONFIG_DIR`, `LG_*` path overrides and existing
lazygit global/repository/ancestor configuration. Importing packages cannot open
`LAZYGIT_LOG_PATH`. Host policy remains effective across reloads and repository changes:
no upstream updater, automatic fetch/forward/conflict staging or direnv load/approval.
Ordinary explicit Git configuration, credentials, signing and hooks are not disabled.

The UI owns process CWD/Git location environment during its run and restores it on
return. The root runner scrubs only inherited lifecycle attachment context for this
UI and its children, not ordinary Git credentials or user settings.

## Self-executing editor workers

Embedded Git editor commands invoke a private argv marker:

```text
ygg --ygg-git-editor-worker <editor-file>
```

Process anchors retain precedence. Only that marker selects early editor dispatch;
inherited `LAZYGIT_DAEMON_*` variables alone cannot swallow ordinary CLI/hook commands.
Known kind/instruction/argument validation precedes effects. Returning worker APIs
accept explicit file arguments without rewriting process argv or starting a TUI.
Standalone upstream editor command strings remain unchanged.

[Preview guide](../guides/git-ui.md) · [Source maintenance](../operations/lazygit-source.md) · [Architecture index](index.md)
