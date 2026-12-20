# Standalone worktree UI

## Overview

`ygg worktree ui` is the initial standalone ARC-0048 terminal client of the
[reviewed lifecycle](worktree-checkpoint.md), not another Git executor. It browses
one source repository at a time, validates a selected directory for Open, and
offers native create/remove and narrowly scoped Recovery preview and explicit apply,
plus local placement and presentation Settings with separate explicit review/Save.
Recovery exposes only attachment retry and observation-only reconciliation through
the Engine, not another repair executor. This describes current source work in
progress, not an installed update. The standalone binary
selects no host provider: Open neither changes the caller's shell directory nor
launches a terminal, tab or application.

The redesigned presentation is compact and human-first: dense, aligned branch/path
rows appear above a full-width selected-checkout metadata block. At least two blank
rows separate the list from metadata; short inventories place it near the
bottom, while long or narrow views retain bounded scrolling. Key hints appear once
in a contextual footer; the secondary footer contains scroll/status information.
The inventory's purple action labels occupy the fixed top bar instead of a title
banner, with no duplicate toolbar in the list. On narrow screens the strip reveals
the focused action without clipping its label or mouse target. These remain actions,
not separate tab pages; their behavior and native checks are unchanged.
Settings and its review use the same purple top-bar pattern without a branded
banner. Editable fields and human changes come first; repository/checkout details
sit in a separated lower metadata section. Actions are not duplicated in the body.
Raw JSON is not the default. `v` toggles complete native evidence within bounded,
scrollable display budgets; summaries do not replace the retained backend data.

The appearance and primary controls follow the user's explicit Vim/Catppuccin
request. Catppuccin Mocha uses explicit foreground/background colors, independent
of the terminal's ANSI palette: Text on Base, Lavender selection on Surface0,
Crust text on Teal for the active editor, Yellow warnings, Red danger, Green
success and Peach evidence. Focus uses semantic backgrounds, never reverse video.
The redesign adds no dependencies.

This slice does **not** implement host adapters, popup dismissal, groups, dragging
or mobile UI. [Preferences and Settings](worktree-preferences.md) supports persistent
labels and loaded-page ordering alongside engine-owned future-create placement
defaults. These are separate documents, not a Save-all transaction. The approved
Kitsune boundary is terminal-only: cwd, argv, TTY and exit status, with no
pane/tab/workspace API. The user confirmed the existing generic Prefix+`y`
zoomed-pane launch works; no custom host adapter is needed, and the ARC-0049
Yggdrasil dependency is cancelled. This is not installed acceptance of the current
Recovery or Settings source. The UI also runs in an ordinary terminal.

[Legacy host codecs/readers](worktree-host-presentation.md) preserve history only;
catalogs, adapter interfaces, executors and registration admission are removed.
Known successful/unresolved host history blocks removal forever with this binary;
force, acknowledgement and provider absence do not establish closure. Validated
settled failed/no-effect history clears only the host component, not native guards.
An inert `host: unknown` display can remain an uncertainty label, not a live
classifier, binding lookup or runtime authority. Settings are Yggdrasil-local,
not Kit projection; no new Kit inspection/group/focus/stop plan
is introduced. No Kit edits, live-host actions, global shortcuts or Kit configuration
changes are part of this slice.

## API / Interfaces

```text
ygg [-C SOURCE] [--data-root ROOT] [--state-root ROOT] worktree ui
```

Global flags precede the command. Interactive **stdin and stdout terminals** are
required on Linux/macOS. There are no positional operands or UI `--json` flag;
for redirected I/O use `worktree list --json` or `worktree api` instead. Storage
roots retain the [native lifecycle scope and safety rules](worktree-checkpoint.md#placement-preferences-and-roots).

| Control | Behavior |
| --- | --- |
| Normal `j` / `k` | Move inventory selection or form focus; scroll review/result content. |
| Normal `h` / `l` | Move control focus, not a text cursor. |
| Normal `gg` / `G` | First/last matching loaded row, form control, or review/result evidence. |
| Normal Ctrl+D / Ctrl+U | Move half a local viewport through rows/controls/content; **never fetch native pages**. |
| Normal `[` / `]` | Previous/next native inventory page. |
| Normal `/` / `s` | Enter Insert in search/source. Search filters label/path/branch/reference case-insensitively on **this loaded page only**. |
| Normal `n` / `o` / `d` / `r` (inventory) | Create form / directory-only Open / Remove form only / Refresh. Enter normally opens the selected directory; a focused action control activates its non-Apply action instead. |
| Normal `i` / `a` / Enter on a form field | Enter Insert; append editing, not arbitrary cursor movement. |
| Normal `R` (inventory/result) | Open Recovery without a backend call; result entry binds its retained source and original operation UUID. |
| Normal `S` / `L` (inventory) | Read local Settings / read Settings focused on the selected eligible checkout's label field. Neither writes. |
| Normal `J` / `K` (inventory or Settings) | Draft selected-checkout order down/up on this loaded page; Inventory first reads Settings. Disabled for any nonempty search. Never saves. |
| Settings `i` / `a`, Insert Ctrl+U, Esc | Edit focused root/label, clear it, return to Normal. Enter finishes editing, never saves. |
| Settings Normal `p` / uppercase `P` | Review placement only / UI labels and order only. Neither writes. |
| Settings Normal `x` | Discard the selected presentation entry's label/order in the **draft only**, not a checkout deletion or immediate file write. |
| Settings Review Normal `y` / `n` or Esc | Save exactly the reviewed document / Back. Back is the default; Enter **never** saves. |
| Recovery `i` / `a` / Enter | Edit the original operation UUID; Insert Enter finishes in Normal without inspection or preview. |
| Recovery uppercase `I` | Read-only inspection of the entered original UUID using the bound recovery source. Lowercase `i` edits here. |
| Recovery Space / `p` | Choose Observe (default) or Retry attachment / request native Preview; neither applies. |
| Normal Space | Toggle the focused branch mode or acknowledgement checkbox. |
| Normal `p` / `f` (forms) | Preview / separate force preview on Remove; neither applies. |
| Normal `y` / `n` or Esc (review) | Explicit Apply / Back. Enter **never** applies; Ctrl+Y is removed. A visible Apply click also explicitly confirms. |
| Normal `i` (result) | Inspect the retained operation, when an operation identity exists. |
| Normal `v` | Toggle full native details without replacing human summaries or retained receipts. |
| Insert Enter | Source: commit through read-only Use Source. Search/form: finish in Normal, with no backend call. |
| Insert Esc | Return to Normal first, without going Back; Normal Esc goes Back. |
| Insert Ctrl+U / Backspace | Clear the field / delete its last rune. |
| Normal `q` | Close after owned work returns; does not cancel admitted apply. |
| Ctrl+C / SIGTERM | Request cooperative cancellation, join owned work, then restore the terminal. |

Tab/Shift+Tab, arrows and mouse are optional fallbacks, not the primary workflow.
Field clicks enter Insert; row clicks return to Normal and select only, never
open. Legacy function-key shortcuts remain compatibility fallbacks, not primary
guidance. Ctrl+Q remains an alternative wait-and-close key.

In Insert, ordinary characters including `j`, `y` and `q` are literal field data.
Text/paste is accepted only in Insert as single-line UTF-8 data: controls and line
separators are refused, and paste never activates commands. Ctrl+U clears only
in Insert; in Normal it is local half-viewport navigation. Search is bounded to 256 bytes;
labels to 128 UTF-8 bytes, other editable text to 4,096 bytes. Inventory defaults to 128 rows per native page,
with at most 64 previous-page cursors; refresh restarts browsing at the first page.

Internal interfaces separate the client from the engine:

- `Backend.Handle(context.Context, worktree.Request) worktree.Response` is implemented
  by native `worktree.Engine.Handle`; the CLI injects only data/state roots.
  Optional `PreferencesBackend` supplies explicit Go Read/Review/Save metadata
  methods, not additional JSON lifecycle actions. An injected backend without this
  service reports preferences unavailable; there is no filesystem Engine fallback.
- `Driver` owns `Init`, `Draw`, `Poll`, nonblocking `Wake` and `Fini`.
- `Model`, semantic `Input`, `Effect`, `Completion` and `FrozenReview` carry data.
  `Update`, `Complete` and `Render` do not execute Git or terminal I/O.
- `PrepareEffect` builds typed requests outside the reducer. Apply uses
  `DecodeSavedPlan` and the complete `SavedPlanRequest` helper, preserving the
  original operation ID, params, evidence and expected guards.
- Recovery is allowlisted at preview validation and apply preparation to
  `operation.retry` with `RetryParams{Stage: "attachment"}` and
  `operation.reconcile` with `ReconcileParams{Mode: "observe"}`. Host stages/modes,
  Git retry, abandonment and broader repair actions are not UI choices.

tcell **v2.8.1** supplies terminal events, mouse/paste handling and screen lifecycle;
`golang.org/x/term` checks interactive streams, and `go-runewidth` supplies cell
widths. These terminal/cell-width modules support the UI rather than a new host
runtime. The module retains `go 1.23.0`; that declaration is not minimum-version
qualification. No application or toolchain installation is implied.

## Data Flow

1. The CLI checks arguments and interactive I/O before terminal initialization.
   The controller loads capabilities and then a native inventory page.
2. One persistent backend worker executes one admitted request at a time, with
   one job slot and one completion slot. Busy state freezes editing, focus, source
   and selection; there is no abandoned worker or goroutine-per-timeout wrapper.
3. Source/form/reference changes invalidate frozen review. Completions correlate
   call ID, kind, source generation and form revision; stale preview results cannot
   authorize Apply. Returned plans must recover the exact originally submitted
   parameters and acknowledgements, not substitute resolved branch/base defaults.
4. Create selects new/existing branch mode and branch/base plus alternative path
   or root. Native validation owns canonical paths, shared-target guards and Git
   branch protection. Remove requires an available registered non-main checkout
   with an exact reference and native protected-removal admission.
5. Preview freezes the complete native plan and warnings. Review starts on **Back**;
   Normal `y` explicitly confirms (or click visible Apply); `n`/Esc returns to the
   form. Enter never applies, regardless of focus.
   The frozen plan is consumed before admission to prevent double application.
   Previews reserve nothing, and native apply revalidates; the UI forks no Git logic.
6. Human review/results show native warnings, exact removal references, force and
   branch-preservation notices, errors, phases, historical flags and operation IDs.
   `v` exposes full native plan/result JSON within display budgets. Inspection is
   separate from the original operation response and uses that operation's source;
   it does not overwrite the original receipt, even after navigation or read errors.
7. Open validates the selected path through the native read and checks returned
   checkout reference, path and any selected checkout UUID. A changed row requires
   refresh, not an inferred target or launch.

Settings follows a separate [metadata read/review/Save flow](worktree-preferences.md#data-flow).
Labels/order project only the current native page, preserving its cursor/revision
and exact-ref selection. Drafts do not change lifecycle eligibility; labelling main
or an ordinary linked checkout grants no deletion/adoption authority.

### Recovery state and authority

`R` opens the form from Inventory or Result with **no calls on entry**. Inventory
uses the browser source; Result uses the retained original operation's source/UUID
(or the recovery attempt's original parent). After restart, select the correct
source and manually enter the original UUID. There is no operation-list API,
receipt-directory scan, new UI history persistence or automatic eligibility guess.
The recovery source and operation ID are bound independently of browser state.

Each new `p` Preview allocates a fresh attempt UUID distinct from the original
parent. Completion validation binds source, parent, attempt, request correlation
and typed choices to the complete native saved plan. Review defaults to Back;
explicit `y` applies the exact frozen plan via `SavedPlanRequest`, including
`Expected` repository, inventory revision and plan digest guards. Apply and exact
saved-plan replay keep that attempt stable; a new Preview is not replay. There is
no reconstruction from current defaults or inspected receipts.

Evidence has separate ownership, never merged phases:

| Retained value | Meaning |
| --- | --- |
| `Operation` / `OperationSourceDir` | Original create/remove response and its source, retained independently of recovery and reads. |
| `RecoveryBaseline` | Parent evidence for the editable draft; manual inspection is labelled historical read, not apply authority. |
| `LastStage` | Last admitted recovery outcome, with its own source, original parent, attempt, action, native response and preparation/transport error. |
| `LatestMutation` | Latest admitted Apply outcome across create/remove/recovery; determines normal quit status unless preferences is the latest write, not an older retained stage. |
| `Inspection` | Separate read-only evidence with the requested source/UUID. A successful read is not successful execution. |

Changing the draft UUID/source clears draft baseline/inspection and invalidates
review, not admitted outcomes. Navigation does not relabel or discard those
outcomes; it invalidates frozen review where applicable. Admitted completion is
accounted for even if view generations have changed or preparation fails without
a native receipt. Parent IDs, attempt IDs and each receipt's **own ID** are shown
separately; an attachment retry receipt belongs to its attempt, not its parent.
Result `v` exposes all retained evidence within display budgets, including original,
baseline, inspection, recovery and any distinct latest mutation.

## Edge Cases

- **Observe is metadata-only:** it records observations on eligible native history;
  it does not resolve/resume Git, attachment or removal. Unknown actual execution
  stays unknown. Native preview/apply may refuse; choosing Observe is no promise
  of success and does not bypass dirty/native private-store/root checks.
- **Retry attachment is not retry creation:** only a known clean failed attachment
  with original consent and safe history can qualify. Native validation rechecks
  eligibility; partial/unknown/managed or otherwise unsafe cases refuse. It never
  reruns Git effects/hooks, creates/deletes a checkout or refreshes consent. See
  [attachment retry](worktree-attachment-retry.md) and
  [observation-only reconciliation](worktree-reconciliation.md).
- Removal's quiescence checkbox is an **unverified operator acknowledgement**,
  not evidence of stopped writers. Force-loss acknowledgement is separate;
  **Force Review** requests a fresh force preview only, never applies or escalates
  automatically. Removal preserves the branch. Native main/shared-target and
  known/unknown host-binding protections cannot be bypassed by force or no host;
  see [protected removal](worktree-removal.md).
- Full native evidence is retained, but rendering is bounded: JSON exceeding the
  1 MiB display limit is labelled unavailable rather than silently reduced to a
  success claim. Terminal control/format characters are sanitized. Below 24x8,
  there are no actionable regions and keyboard input is limited to exit/back;
  the canvas caps at 512x256. Below that minimum, action shortcuts are blocked as
  well as mouse actions. Resize invalidates old mouse hit coordinates.
   Active editors keep their field/cursor visible; normal inventory resize and
   row navigation keep the selection visible, including clamped movement at the
   first/last row. Explicit control focus retains its own viewport anchor.
- Normal `q` (or Ctrl+Q) during apply waits without cancelling. Ctrl+C/SIGTERM
  requests cooperative
  cancellation, not immediate termination or rollback; even an uncooperative
  backend must return before the worker joins and terminal finalization runs.
  Terminal draw/input failure also waits for admitted work rather than abandoning it.
- Only after joining owned worker/relay and `Fini` restores the terminal does the
  CLI print escaped original, baseline and recovery summaries plus any distinct
  latest admitted request. Receipt phases remain visible even when an inspection
  read reports `succeeded`; unknown phases are not upgraded to success. Native
  errors remain retained/displayed, separate from preparation/transport failures.
  Cancellation exits 130; other controller failures exit 1. Otherwise
   a latest preferences Save takes precedence via `LatestWasPreferences`: only
   `PublishedSynced` with no error exits 0, including no close error. Otherwise
   `LatestMutation` controls exit status (request error: 1; native result: native
  exit code), with last-stage/original fallback if absent, or 0 with neither.
  An older recovery failure cannot override a later create/remove result, and a
   successful inspection cannot erase a mutation failure. **Closing is not rollback**:
   inspect uncertain/partial effects before any follow-up.
- Settings Save outcomes retain their own source/document/publication/error and
  namespace-initialization evidence independently of native outcomes, including
  across close/cancellation. Unconfirmed publication is never success or an automatic
  retry. Unknown placement state is shown as unknown until a fresh read succeeds.
  See [publication, capacity and downgrade limits](worktree-preferences.md#edge-cases).
- Validation is scoped, not final qualification: see the
  [reported validation and remaining nonclaims](../index.md). Exact commands,
  timings and cleanup evidence belong to the canonical ticket, not this page.
  Current host-cleanup six-package full-check/race gates and Darwin arm64 CLI/core/UI/
  store compile-only checks passed in the main owner's run; see
  [current validation](../index.md#current-host-cleanup-validation). Native macOS,
  minimum Go 1.23, human/installed acceptance and full ARC-0047/0048 completion
  remain unqualified. Generic Prefix+`y` launch and
  the existing native UI/Recovery/Settings controls are unchanged.

## Example usage

In an ordinary interactive terminal, using an existing source checkout:

```sh
ygg -C /path/to/source worktree ui
# Or consistently select the same external roots used by native lifecycle commands:
ygg -C /path/to/source --data-root /external/private --state-root /external/state worktree ui
```

Press `s`, Ctrl+U, type a source, then Enter to load it through read-only Use Source.
Use `j`/`k` to select a row and `o` for a validated directory result (not a shell
change). `/` enters search; Enter finishes editing without a backend call.
For intentional creation, `n` opens the form: use `j`/`k` or `h`/`l` to focus a
field, `i`/`a`/Enter to edit, then Esc to return to Normal without leaving the form.
Press `p` to preview, read the frozen human review (and `v` for native details),
then `n`/Esc to go Back or `y` to explicitly Apply.
This final step can create a real checkout and attach approved private mappings;
use disposable test repositories before operating on real state.

After closing, inspect a reported operation with the same roots and source:

```sh
ygg -C /path/to/source worktree operation inspect OPERATION_UUID --json
```

If custom roots were used, supply them as global flags here too. Inspection is
historical observation, not permission to retry, delete or roll back.

For Recovery in the UI, press `R` from Inventory or Result. After restart, first
load the original source with `s`, then `R`, `i`, enter the original UUID, and
Enter to finish in Normal. Uppercase `I` requests inspection only. Leave Observe
selected to review a metadata observation, or use Space to select Retry attachment
only when that is your intended request; the UI does not infer eligibility.
Press `p`, read the native plan/warnings and `v` details, then `n`/Esc for Back
or explicit `y` to Apply. A refusal is a native outcome to inspect, not permission
to bypass safeguards. Retry apply can write approved private attachment links;
Observe apply can write lifecycle metadata. Neither resumes unknown Git execution.

For local Settings, use `S` from Inventory; `L` focuses the selected label field.
Edit in Insert, Esc to Normal, then `p` for placement review or `P` for labels/order
review. Only Settings Review `y` saves that one file, never Enter. Reopen Settings
before another Save. See [Settings examples](worktree-preferences.md#example-usage)
for draft order, draft-only discard and blank sibling defaults.

## Related files

- [CLI entry and usage](../../cmd/ygg/worktree_ui.go), [dispatch](../../cmd/ygg/worktree.go)
  and [signal context](../../cmd/ygg/worktree_ui_unix.go).
- [Driver/backend contract](../../internal/worktreeui/driver_contract.go),
  [types](../../internal/worktreeui/types.go) and [model](../../internal/worktreeui/model.go).
- [Reducer and completion validation](../../internal/worktreeui/update.go),
  [request builder/worker](../../internal/worktreeui/worker.go) and
  [controller ownership](../../internal/worktreeui/controller.go).
- [Recovery choices and attribution](../../internal/worktreeui/recovery.go) and
  [native recovery fixture callers](../../internal/worktreeui/recovery_integration_test.go).
- [Preferences and Settings contract](worktree-preferences.md),
  [Settings reducer](../../internal/worktreeui/settings.go) and
  [metadata service client](../../internal/worktreeui/preferences_service.go).
- [Pure renderer](../../internal/worktreeui/render.go) and
  [tcell driver](../../internal/worktreeui/tcell.go), with
  [semantic Catppuccin Mocha theme](../../internal/worktreeui/theme.go).
- [Native engine](../../internal/worktree/preview.go),
  [saved-plan workflow](../../internal/worktree/public_workflow.go) and
  [protocol types](../../internal/worktree/contract.go).

[Architecture index](index.md) · [Documentation index](../index.md)
