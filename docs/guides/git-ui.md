# Git UI preview

Running **`ygg` with no command** opens a lazygit-derived TUI for the current
directory's Git checkout. `ygg -C /path/to/repo` selects another checkout, and
`ygg git ui` remains an explicit equivalent. `ygg help`, `ygg --help` and existing
subcommands remain available. This
preview connects native worktree listing/switching, selected-worktree details with
read-only private-path status, reviewed create/remove, and reviewed attachment of
already-configured private paths, reviewed single-file Track, and explicit private-
store initialization, plus native Settings for future-create placement and exact-checkout
labels and read-only inspection of a known durable operation UUID. Directory import,
content editing and recovery controls remain separate.
Existing commands remain available.

The inspection increment was committed in `dca2a81` and is included in the merged
source. This does not establish installation or authorize it; earlier acceptance
evidence is not acceptance of the new `I` control.

## Build without installing

Use Go 1.27+ and Git 2.32+ in the main checkout:

```sh
cd "$HOME/Projects/yggdrasil"
make build
./bin/ygg -C /absolute/path/to/a/disposable/repository
```

`make build` does not install. **Plain `make` and `make install` do install**; do not
use them merely to try the preview. The command requires interactive input/output.
Starting from a checkout subdirectory resolves to that checkout, not its main sibling.

The normal Arcana development entrypoint is supported too. Only with separate
installation approval, publish the main checkout to the dev payload (this
**replaces the current dev binary**):

```sh
make -C "$HOME/Projects/yggdrasil" install
arcana source use dev yggdrasil
```

Then run `ygg` from the repository you want, or use `ygg -C /path/to/repo`, instead
of the main checkout's `./bin/ygg` path below.
Arcana selects the stable dev payload; it does not build the source. Selection
affects new launches, not already running processes. Source validation/builds do
not perform this installation or change the active Arcana selection automatically.

Global `--data-root` and `--state-root` (with or without `git ui`) select existing native private
data and lifecycle metadata. They do not select UI configuration. Listing/switching
does not initialize those native stores or adopt ordinary Git worktrees.

**Use the original roots for a repository with pinned lifecycle state.** For the
retained local playground, launch the preview with its deliberately isolated roots:

```sh
./bin/ygg -C "$HOME/Projects/ygg-playground/repo" \
  --data-root "$HOME/Projects/ygg-playground/private" \
  --state-root "$HOME/Projects/ygg-playground/state"
```

If a native read reports `state_blocked`, verify those original roots or inspect
blocked lifecycle metadata. The same flags with `worktree list --json` provide a
read-only diagnostic. Do not initialize, delete or rewrite state to bypass refusal.

The default UI still requires interactive input and output terminals. In a pipe or
script it exits with an interactive-terminal error rather than silently printing
help. Outside a Git checkout it reports discovery failure; it does not create a
repository or search/select an unrelated checkout. From a linked checkout's
subdirectory it uses that linked checkout, not the main sibling.

## Current controls and limits

With default keys, `2`, then `]` opens Worktrees from the Files tab. Use `j`/`k` to
select and Enter to switch the application's active checkout. The current checkout
is shown first, so row order can change after switching. `[` returns to Files.
Normal lazygit panels and ordinary actions, such as Space to stage/unstage, remain
available. **This is not a globally read-only Git app.**

## Inspect a known operation

In Worktrees, press uppercase **`I`** (configurable as `keybinding.worktrees.inspect`).
Lowercase **`i`** remains Initialize. Inspection uses the **current source checkout
and repository**, not the highlighted target. Enter the original durable operation
UUID literally, then press Enter to read it: a complete lowercase canonical UUID,
version 1–8 with RFC variant (`8`, `9`, `a` or `b`). There is no trimming,
lowercasing, quote removal or prefix matching.

Native create/remove UUIDs and supported legacy durable IDs are inspectable;
`initialize-...`, `track-...`, `attach-...` and `settings-...` session-local review
keys are not. This is a known-ID lookup, not a history browser.

The historical popup has **Back only**. Scroll with Ctrl+d/u and `gg`/`G`;
Enter/Esc/Back closes it. It shows the inspection response separately from stored
status, revision, pending phase, recorded phases and errors, target path/branch/base,
and optional checkout ID/reference. The recorded original source may differ from
the lookup source or no longer exist. Joined legacy presentation evidence, when
available, is shown separately. **Response `succeeded` means the read succeeded,
not that the recorded operation succeeded.** This is history, not current filesystem
or runtime health; a missing receipt does not prove no external effects.

Use the original data/state roots, subject to the existing
[Core inspection qualification](../architecture/worktree-ownership.md#capacity-and-inspection).
The UI additionally requires registry-qualified current-source inventory, which can
block otherwise readable history. Some legacy cross-source/missing-original-source
lookups work; other guarded cases refuse. Busy locks remain untouched. Do not bypass
refusal by initializing, repairing or removing metadata/locks.

Reads have a 10-second context and cancellable, joined workers; obsolete source,
repository or dialog results are discarded. Inspection admits no mutation, retains
no Session outcome and changes no mutation-derived exit status. A full 32-result
mutation capacity does not itself prevent reading when no Apply is active. There
is no Save/Apply, retry, reconcile, repair, lock removal or automatic resume here.
Inspection itself is nonmutating; UI startup can still create UI configuration/state.
See the [inspection boundary](../architecture/git-ui.md#known-operation-inspection).

## Native Settings

In embedded Worktrees, press **`S`** (configurable as `keybinding.worktrees.settings`)
to open Settings. Choose future-create placement or the selected exact checkout's
label, edit the field, then choose Save for that document to preview. This saves
**exactly one document**, not both. Settings reads and reviews do not write metadata.

The menu marks active values **[Current]**, explicitly showing **Sibling default**
or the custom placement root, and **No label** or the current label. Changed drafts
are marked **[Unsaved]**; the original current values remain visible above the menu
until Save completes and Settings is reopened. Unavailable values are never shown
as defaults.

- **Placement:** a nonblank root affects future native creates that use defaults;
  it never moves a checkout or creates the chosen directory. Blank saves the explicit
  version-1 sibling default (`{"version":1}`), not deletion of the preferences file.
- **Label:** applies only to the selected available, non-bare, non-prunable checkout's
  exact physical reference, not a path/branch replacement. Labels are valid UTF-8,
  at most **128 bytes**, without control/format characters or line separators.
  Blank clears the label but preserves its entry and existing order data. Labels
  appear alongside path-derived names and are searchable; IDs, names and selection
  remain path-derived and unchanged. There are no ordering/group controls, Save-all
  or new browser in this increment.

Review the document path, previous/proposed value, selected reference and any
lifecycle initialization. Back is selected first; **Enter/Esc/Back do not save**.
Approve only with unmodified physical `y` or an Apply-row double-click; Space and
bracketed-pasted approval cannot apply. Use Ctrl+d/u and `gg`/`G` to read the review.
Back returns to the draft with the **original snapshot**, not a refreshed baseline.
Any native admission invalidates that snapshot/review; reopen Settings after a save
or other admitted action before reviewing again.

Each document has independent readiness/error reporting. Only observed absence
permits defaults; malformed, unreadable or future-version documents are preserved,
never defaulted or repaired. A ready field does not override Save's checks of both
documents and the original source/reference scope. Drift requires fresh reads/review.
Explicitly reviewed Save may initialize lifecycle coordination under StateRoot and
the common-Git owner pin, but never private storage or Git state.

For example, select a disposable checkout, press `S`, edit its label to `review`,
choose Save for labels, inspect the review and physically press `y`. Reopen `S` for
a separate placement save. Outcomes report publication and confirmed namespace
initialization independently. Success requires synced publication **and no error**;
panic/unreturned effects remain unknown. No rollback or retry is automatic.
See the canonical [preferences schema and publication contract](../architecture/worktree-preferences.md#documents-and-identity)
and [native Settings architecture](../architecture/git-ui.md#native-settings).

## Initialize private sharing

For first-use setup, select an available checkout in Worktrees and press **`i`**
(configurable as `keybinding.worktrees.initialize`). This prepares an explicit
**repository-wide** empty-store review; linked checkouts share the same store.
Simply opening `ygg`, viewing details, refreshing, or trying Track/Attach never
initializes it automatically.

Review the absolute DataRoot, final hashed store location, common Git directory,
selected checkout context and every missing storage parent. New directories use
0700 and metadata files 0600. The finite layout contains empty v2 mappings and an
ordinary private Git repository with unborn `main`: no imported file, symlink,
exclude/index change, object, checkpoint, hook, template, or registration is created.
Temporary owned staging/locks and atomic no-replace publication are disclosed.

If lifecycle coordination is also absent, its namespace and StateRoot-binding
common-Git owner pin are a **separate reviewed effect**. This does not add a
permanent DataRoot pin or a durable setup receipt. Metadata or parent directories
may remain if later work fails; no repair, rollback, retry or cleanup of published
storage is automatic.

Use Ctrl+d/u and `gg`/`G` to read the review. Enter/Esc/Back cancels, Space/paste
cannot approve, and physical `y` or an Apply-row double-click approves once. An
already existing root—even valid, empty, partial, a file or a symlink—refuses
unchanged. No winner is adopted and no partial state is repaired. Managed hooks
also refuse in this first version. If DataRoot and an uninitialized StateRoot
share a missing ancestor, preparation refuses before effects; use an already
existing shared parent rather than letting lifecycle setup invalidate the review.

After success, details show **Configured / No configured private paths**. Continue
with `t` to import a regular file, then `a` to attach configured paths elsewhere.
Results use an `initialize-...` session-local reference and separately report parent
creation, staging, publication, durability and release/cleanup health. A published
root with uncertain durability/closure is not a zero-effect failure or success.

## Selected-worktree details

Selecting a Worktrees row displays **Yggdrasil worktree details** in the existing
right-hand panel. No extra browser, history menu or `u` shortcut is needed. The
panel shows path, branch/HEAD, lifecycle registration (if any), physical reference,
common Git directory, main protection and detached/locked/prunable/bare/missing flags.

Private-file status is read for that exact selected checkout, including ordinary
unregistered Git worktrees. Configured relative mapping paths are shown with the
native root/link classifications:

- `linked`: the mapping root points to its canonical private root.
- `missing`: the checkout has no mapping root.
- `conflict`: the checkout has a conflicting root/link.
- `tracked`: source Git owns an overlapping path; this is not a healthy attachment.
- `store-missing`: the configured canonical root is absent.

Not configured means store absence was observed; it never initializes a store.
Busy, blocked, unavailable and resource-limit states remain explicit, with no
inferred private-file health. New-selection loading/refused reads show only the
inventory identity. Rereading the same selection keeps a clearly marked previous
observation while refreshing, preserving scrolling; errors clear those private rows.
Main and linked selections can be
inspected without switching into them or adopting them.

These are read-only **root/link metadata** observations, not private-content or
directory-descendant verification, attachment consent, live process observation or
proof a checkout is safe to remove. Private bodies/history and symlink destinations
are not displayed. The worker revalidates source/target identity and discards stale
selection/repository completions. Normal panel refresh/selection rereads details;
use `0` or click the main panel to focus and scroll/search long details, or use the
existing global main-panel scrolling keys.

The dedicated Attach action below links configured paths; Track imports one new
regular file. Explicit `i` creates an empty store; `S` edits placement/labels.
Directory import and historical-operation recovery remain in the existing supported
CLI/worktree UI.

## Native creation and removal

These actions have real effects **only after explicit final approval**. Try them in
a disposable repository; they do not initialize private stores, adopt raw worktrees,
delete branches or stop activity in another checkout.

- **Create:** `n` in Worktrees opens the branch prompt, then a draft menu. Choose
  new/existing local mode, edit the branch, optional new-branch base and optional
  absolute path, then `p` to preview. Blank base/path keep native defaults and
  placement preferences. Existing-branch mode has no base field. Creation does not
  automatically switch into the result. Configured private attachment runs natively;
  unconfigured repositories remain unconfigured.
- **Remove:** select an eligible registered linked checkout other than main/current,
  then `d`. Explicitly acknowledge that activity in that target has stopped before
  previewing. This is operator acknowledgement, not runtime/process proof. An ordinary
  Git worktree can be listed/switched without becoming eligible for protected removal.
- **Force:** a normal dirty-target refusal does not retry. Start a fresh draft,
  toggle Force, then acknowledge both target quiescence and ordinary dirty loss.
  Toggling Force resets those acknowledgements; a fresh preview/review is required.
  Force cannot bypass private-data, identity, retained-history or root protection.

Every final review starts at Back and shows action/source/target, resolved choices,
warnings and operation ID. **Enter/Esc return to the draft; Space never applies.**
Approve with unmodified physical `y`, or double-click the Apply row. Single clicks
only select. Bracketed pasted approval input is ignored; terminal input without paste
markers cannot reliably be distinguished from typing. Back/edit cancels that review.
Use **Ctrl+d / Ctrl+u** for half-page down/up, **`gg`** for the top, and **`G`**
for the bottom of a frozen review. These scroll without approving or changing the
selected Back/Apply row. Both `g` presses are consumed as navigation; any other key,
new prompt or focus change cancels an incomplete `gg`. Configurable menu bindings
cannot turn these reserved review keys into approval. Home/End/PgUp/PgDn remain
compatibility aliases, not required controls.

Only Worktrees `n`/`d` enter these create/remove actions. Ref-menu create variants, raw
worktree mutators, detachment and remove-plus-branch-deletion chains stay disabled.
There is no raw-Git fallback or nested launch of the old worktree TUI.

Native inventory errors are reported, not converted to a successful empty list.
Missing, prunable and bare targets cannot be switched to. Unsupported repository
layouts fail explicitly. A stale/replaced selection or busy application refuses a
switch instead of guessing another target.

## Attach configured private paths

Select an available checkout in Worktrees and press **`a`** (configurable as
`keybinding.worktrees.attach`). This previews **all existing configured mappings**
for that exact checkout; it does not choose/import files or depend on Wyrm. Main,
current, locked and ordinary unregistered linked checkouts can be targets. A missing,
bare or prunable checkout cannot. No checkout is registered/adopted by attachment.

The frozen review lists each relative path and kind, whether its exact existing
link is left alone or a missing link is created, target parent directories, and
any Git exclude-file edits. Exclude metadata may be shared in the common Git
directory; temporary staging and metadata-parent creation are disclosed too.
Directory links share their entire live subtree, including future changes.
Conflicts, tracked ownership, unsafe nodes and changed review evidence refuse
rather than overwrite or silently expand the original plan.

**Lifecycle initialization is a separate reviewed effect.** If coordination
metadata is absent, Apply also creates the selected lifecycle namespace and a
common-Git-directory owner pin. This binds the state-root location and may remain
even if attachment does not complete. It does not initialize private storage,
import data or give the target a lifecycle registration ID. Partial/malformed or
wrong-root state is not treated as absence and is never repaired automatically.

This first version refuses managed auto-attach hook installations. Existing hooks
and CLI workflows are unchanged; do not disable/remove hooks merely to enable this
button. An unconfigured store or empty mapping set must be configured separately.

The final review starts at Back. Scroll with Ctrl+d/u and `gg`/`G`, then approve
with physical `y` or an Apply-row double-click. Enter/Esc/Back cancel to Worktrees;
Space/pasted approval never applies. Any source/target/config/exclude/parent drift
requires a fresh preview, not an automatic replan.

Attach uses the same joined Apply owner and result capacity as create/remove.
Its result explicitly separates confirmed/uncertain lifecycle metadata from link
effects and release health. Outcome popups begin at the top; use physical
Ctrl+d/u and `gg`/`G` to read all fields, warnings and Back without a mouse. These
read-only navigation keys do not enable review approval.
Attach has a **session-local review reference**, not a
durable operation receipt: do not pass that reference to `operation.inspect`.
After partial/unknown results, inspect the target links and lifecycle metadata
with the original roots before deciding what to do. There is no automatic retry,
rollback, cleanup or new attachment-history browser.

## Track one private file

Select the checkout containing the file, then press **`t`** (configurable as
`keybinding.worktrees.track`). Enter one **literal path relative to that selected
checkout**, not the caller's current directory. Spaces and quotes are preserved;
there is no trimming, tilde/environment expansion, globbing, completion or Wyrm
dependency. Blank input/Esc cancels. Normal prompt editing, including Ctrl+u,
stays available; Vim review scrolling starts only after the prompt is confirmed.

This first version requires an **already initialized v2 private store** and one
owned, single-link, non-executable regular file of at most **8 MiB**. It refuses
directories, symlinks, hardlinks, Git-owned/overlapping paths, central leftovers,
managed hooks, and cross-filesystem original backup. No private store is initialized,
worktree adopted, directory imported, or v1 configuration migrated automatically.

Preview reads source-version and control/history-tree metadata, **not the file's
contents**. Approval permits a bounded body acquisition under inode, mode, link-count,
size, mtime and ctime checks. Observed drift requires a fresh review. This is a
cooperative version check, not an immutable preview-time byte snapshot; contents
and their digests are never displayed.

Review includes the selected checkout, exact path/size, central parent creation,
retained original backup reference and 0600 privacy, checkpoint policy, candidate-only
exclude changes, source symlink, configuration publication and any lifecycle
namespace/pin initialization. Use Ctrl+d/u and `gg`/`G`; Enter/Esc/Back cancels,
Space/paste cannot apply, and physical `y` or Apply-row double-click approves once.

**The native checkpoint imports only the new file.** Other mappings retain their
previous committed blob/subtree versions; their unsnapshotted live contents are not
read or captured. This intentionally differs from CLI `ygg track`, which checkpoints
all configured live mappings. Private checkpoint IDs are not operation receipt IDs.
Native publication does not add a reflog entry; the old checkpoint remains a parent.

Initial history support is deliberately narrow: ordinary SHA-1 private history with
loose objects, symbolic `main`, ordinary owned config and no packed refs/objects,
includes, redirects or custom backends. Source proof supports ordinary SHA-1 v2/v3
indexes and shared packed branch refs, but refuses split/shared/sparse/v4 indexes,
ref chains, config includes and explicit external excludes. Track's ignore probes
use only repository rules and reviewed excludes, not the default user ignore file.
Pre-existing negations that conflict with the candidate refuse before acquisition.
Unsupported cases stay on the existing explicit CLI workflow; there is no fallback
or silent repair. Large repository/history shapes may also refuse at resource limits.

Apply stages isolated Git objects, verifies a central copy, publishes the new
checkpoint and excludes, retains the original under the printed store-relative
`imports/track-.../original` reference, then installs the link and publishes the mapping.
Its session-local result separates all nine effect phases, acquired-byte count,
backup/checkpoint references, lifecycle metadata and release/cleanup health.
Partial/unknown imports can retain data or history even without a final link/config.
Preserve originals, central copies and checkpoints; do not retry, rewind or clean
them automatically. There is no new durable operation catalog or recovery browser.

## Quit, interruption and results

`q` closes admission and waits for any admitted native Apply; it does not cancel or
claim rollback. Physical Ctrl-C or an OS interruption requests cooperative cancellation,
then still joins the operation. The input reader keeps physical cancellation active
while quit is joining; bracketed-pasted Ctrl-C is not cancellation. The terminal closes only
after joining, and operation/action/phase/error summaries print after restoration.

Settings, Initialize, Track, Attach, create and remove use the same single Session
and retain all admitted results, up to 32 total per session. Earlier partial/unknown or
failed results remain reported even after a later success. At capacity, new admission
refuses; retain the printed results before starting another session. Preview refusals
are not admitted mutations. `unknown` is not success or no-effects. Durable
create/remove operations can use Worktrees `I` or the existing operation-inspection
CLI with the qualified source and original data/state roots;
Settings/Initialize/Attach/Track references are session-local, not inspectable
operation IDs. Never retry automatically. Native recovery controls remain separate.

## Configuration and effects

The preview has its own [Ygg Git-UI namespaces and policy](../architecture/git-ui.md#configuration-and-embedded-policy).
It does not automatically import existing lazygit global, repository or ancestor
configuration. Upstream self-update, automatic fetch/forward/conflict staging and
direnv loading are disabled in embedded mode; explicit Git actions/hooks still work.

No learning mode, tutorials, automatic agent execution, or Kitsune resource access
is part of this interface. Switching changes this process's repository context,
not a parent shell's directory, and does not create or focus a Kitsune pane.

[Architecture](../architecture/git-ui.md) · [Maintenance](../operations/lazygit-source.md) · [Guides](index.md)
