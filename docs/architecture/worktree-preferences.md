# Preferences and Settings

Settings and Settings Review use fixed purple action labels instead of a branded
title. Fields, page-local order and proposed changes are primary; repository,
checkout and technical details live in a separated, scrollable metadata section
toward the bottom. Narrow headers keep the focused action wholly visible. Save
has one visible header target and still requires the exact current review.

## Overview

The standalone terminal UI offers user-selected, repository-local Settings for
future-create placement defaults and presentation-only checkout labels/order.
These are two independent documents, not private-store configuration or a
cross-file transaction. Settings creates no checkout, moves nothing, attaches no
private files and grants no lifecycle registration, adoption or deletion authority.
Kitsune remains an ordinary terminal launcher (cwd/argv/TTY/exit); no Kit resource
API, adapter or projection is involved. Groups and dragging are not implemented.

This describes current source work in progress, not an installed update. See
[validation status](../index.md) for the reported focused tests and pending gates.

## API / Interfaces

### Documents and identity

Both documents live at fixed leaves of `<state-root>/<repository-id>/`, separate
from the private data root's `config.json`:

| Document | Contract |
| --- | --- |
| `preferences.json` | Placement version 1: `version` and optional `worktree_root`. At most 32 KiB. A blank UI root saves the explicit sibling default, `{"version":1}`, rather than deleting the file. |
| `ui-preferences.json` | UI version 1: required `version`, `entries` and `order`. At most 32 KiB encoded, including the encoder's trailing newline. |

UI `entries` contains objects with `checkout_ref` and `label`; `order` contains
unique refs represented in `entries`. Both arrays are non-null and each is limited
to 256 items. Refs are exact native `CheckoutRef` values (64 lowercase hex
characters), not paths, branches or lifecycle checkout UUIDs. Labels are valid
UTF-8, at most 128 **bytes**, with no control/format characters or line separators.
An empty label is retained, including for an order-only entry. Closed decoding
refuses malformed/unknown fields, duplicate keys, nulls and unsupported versions;
only observed file absence supplies empty defaults, never an unreadable document.

Available, non-bare, non-prunable **Git-registered** inventory checkouts qualify,
including main and ordinary linked checkouts with no lifecycle UUID. This broader
presentation eligibility does not broaden removal or existing-checkout adoption.
A replacement at the same path or with the same branch never inherits an old
entry through a path/branch match: labels/order apply only to the exact current ref.

Placement defaults affect only future native creates when neither explicit path
nor explicit worktree root overrides them. Sibling placement is
`<source-parent>/<main-name>-<branch-slug>`; a configured root uses
`<root>/<main-name>/<branch-slug>`. Review canonicalizes a nonblank choice and
rejects overlap with state/data roots, common Git metadata or inventoried checkouts.
Saving a default never relocates existing checkouts or creates the target root.

### Go service boundary

The optional UI `PreferencesBackend` interface is implemented by `worktree.Engine`:

- `ReadPlacementPreferences(ctx, source)` returns an immutable `PlacementObservation`.
- `ReadPresentationPreferences(ctx, source)` returns an immutable `PreferencesObservation`.
- `ReviewPlacementPreferences(ctx, observation, rootChoice)` and
  `ReviewPresentationPreferences(ctx, observation, proposedBytes, touchedRefs)`
  return an opaque, process-local `PreferencesReview` for exactly one document.
- `SavePreferences(ctx, review)` returns `PreferencesSaveResult` plus an error.
  The result separates `Publication` from `NamespaceInitialized`.

These are explicit Go metadata APIs, not new JSON lifecycle actions or serialized
SavedPlan authority. A review binds its **original observation**, not merely equal
bytes or a fresh equivalent read. Backend presentation validation owns the bounded
object/version boundary; the UI service owns the closed labels/order schema and
touched-entry preservation. An injected fake/custom backend without this optional
service reports unavailable; the UI never substitutes a filesystem-backed Engine.

## Data Flow

1. After a successful native inventory read, the optional service reads UI
   preferences without writing. Inventory `S` reads both documents into Settings;
   `L` focuses the selected ref's label field. Inventory `J`/`K` reads Settings
   before drafting a down/up move. All use the existing single owned worker.
2. The draft binds the committed source/generation, exact selected ref, original
   unfiltered native page and search. Only a projection of that loaded page is
   sorted/searched: labels join branch/path/ref search, unranked rows retain native
   order, and selection is remapped by exact ref, not a former numeric index.
   Native page items, cursor, total and revision are never rewritten. There is no
   cross-page discovery/sort; any nonempty search disables order editing.
3. Edits affect drafts only. `p` reviews placement; uppercase `P` reviews UI
   labels/order. Untouched/off-page/stale entries and their order are preserved;
   capacity pressure never evicts them. `x` removes only the selected eligible
   presentation entry's label/order from the draft. The helper can represent
   explicit discard by ref, but this UI exposes no stale/off-page cleanup browser.
4. Review freezes the original observation, source, revision, selected ref, choices,
   touched refs and exact proposed bytes. Back is the default. Only explicit `y`
   in Settings Review (or the visible Save control) admits Save; Enter never saves.
   The review is consumed before admission. Read/review performs no metadata writes.
5. Save revalidates source/physical refs, roots/ancestors, namespace, both observed
   preference files and capacity before and under cooperative ownership. Only
   explicit Save can initialize the lifecycle namespace and common-dir root pin.
   It does not initialize a private store, ensure a checkout registry, prepare a
   lifecycle receipt or run Git mutation. A valid placement-only seed is preserved
   during initialization; an unpinned UI-only root is not adoptable.
6. Each Save targets **one file**. Both observations are retired afterward; reopen
   Settings for fresh reads before another review/Save, including saving the other
   document. No Save-all, cross-file atomicity or automatic retry is promised.

## Edge Cases

### Physical publication and uncertainty

Save compares physical file identity **and bytes**, or explicit absence. It does
not overwrite an unexpected file, normalize unknown-version data or accept a new
baseline during Save. Fixed root leaves use SecureIO staging in `operations/`,
exclusive no-replace creation or physically checked replacement, file sync,
publication verification and sync of both the staging and target directories.
Unsafe files/permissions, ancestor replacements and cooperative writer conflicts
fail closed. These are cooperative fences, not protection from hostile ancestor
races. Uncertain failures poison ownership and can retain the writer lock; never
remove that fence or retry automatically.

`NotPublished`, `PublishedUnconfirmed` and `PublishedSynced` describe publication,
not all-or-nothing success. The UI reports success only for `PublishedSynced`
**and no error**, including no owner-close error. Even a synced publication with
an error remains a failed/unconfirmed overall Save; namespace initialization may
be evidenced independently on failure. Unknown placement state is shown as
unknown, not as sibling defaults; it requires a fresh successful read.

Admitted Save outcomes survive close, cancellation, terminal failure and navigation
with their own source/document/call attribution. `PreferenceOutcome` is separate
from native operation/recovery receipts; `LatestWasPreferences` selects the latest
write's status without rewriting those native outcomes. A later matched native
Apply switches that indicator back. Reads do not erase a failed Save. The CLI
prints escaped publication/error/initialization evidence after joining work and
restoring the terminal. Cancellation exits 130; other controller errors exit 1;
otherwise a latest preferences outcome exits 0 only when synced with no error.
Closing is not rollback. See [UI shutdown and native outcomes](worktree-ui.md#edge-cases).

### Capacity and older binaries

The current backend root allowlist physically admits `ui-preferences.json` up to
32 KiB. Older binaries may reject that leaf as unknown and fail closed: this is
**not transparent downgrade compatibility**. Unknown UI versions are preserved,
not replaced by defaults.

New admissions reserve the full 32 KiB for **each** preference document even when
absent, within the unchanged 64 MiB lifecycle metadata budget, alongside registry,
receipt and control reservations. This is logical metadata accounting, not an
ENOSPC guarantee. Existing pre-UI reservations with no UI file retain conservative
old accounting so reads and finalization are not stranded. The characterized old
959-receipt-slot boundary remains readable/finalizable with UI absent; it is not a
new-admission guarantee. The first UI-file Save refuses if the extra reserve cannot
fit, without evicting receipts, tombstones or preferences. No archive or larger
store is introduced.

## Example usage

In an interactive terminal, load an existing source with
`ygg -C /path/to/source worktree ui` (use the same global data/state roots as other
lifecycle commands when customized):

- Select a checkout, press `L`, then `i`/`a` to edit its label. Insert Ctrl+U clears
  the field; Esc returns to Normal. Press uppercase `P`, inspect the UI-document
  review, then `n`/Esc for Back or explicit `y` to save labels/order only.
- With Inventory search empty, `J`/`K` opens Settings and drafts a down/up move;
  further Normal `J`/`K` changes only the draft. Use `P` then `y` to persist it.
  Settings `x` discards only that selected presentation entry in the draft and
  still requires `P` then `y` to persist.
- For future-create placement, press `S`, edit the root with `i`/`a` (Ctrl+U for
  blank sibling defaults), then Esc, `p` and review. Only `y` saves placement.
  Existing checkout paths are unchanged. Reopen Settings before another Save.

Typing/pasting in Insert is data, never a Save command. Leaving a form or review
without Save does not persist drafts. Use disposable repositories for an intended
Save: it writes real metadata and can initialize namespace/pin state.

## Related files

- [Backend observations/review/Save](../../internal/worktree/preferences_state.go),
  [placement editing](../../internal/worktree/placement_settings.go) and
  [future-create resolution](../../internal/worktree/placement_preferences.go).
- [Ownership](../../internal/worktree/ownership.go),
  [SecureIO](../../internal/worktree/secureio.go),
  [reservation compatibility](../../internal/worktree/reconciliation_observe.go),
  [ledger admission](../../internal/worktree/receipts.go) and
  [registry reservations](../../internal/worktree/registry.go).
- [UI schema/projection](../../internal/worktreeui/preferences.go),
  [service validation](../../internal/worktreeui/preferences_service.go),
  [Settings reducer](../../internal/worktreeui/settings.go),
  [types](../../internal/worktreeui/settings_types.go) and
  [optional backend interface](../../internal/worktreeui/driver_contract.go).
- [Terminal controls](../../internal/worktreeui/tcell.go),
  [pure renderer](../../internal/worktreeui/render.go) and
  [CLI summary/exit status](../../cmd/ygg/worktree_ui.go).
- [Backend regression tests](../../internal/worktree/preferences_state_test.go) and
  [UI integration tests](../../internal/worktreeui/settings_integration_test.go).

[Architecture index](index.md) · [Documentation index](../index.md)
