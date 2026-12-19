# Protected-removal guards and review

## Overview

This page describes the **read-only guard/review boundary**. Store protection,
Git-loss observation and a trusted host-check interface feed an internal read-only
review. The in-memory result now feeds the separate [internal removal coordinator](worktree-removal.md),
which owns typed publication, exact expected absence and real owned-fixture Git
removal. Review alone persists nothing and grants no deletion permission.

Public remove preview/apply now use this protected review through the Engine's
lease-free generic host bridge. The earlier weaker `removePreview` helper is not
the public safety boundary. Checkpoint `reviewed_public_workflow` enables strict
saved-plan removal; production host adapters remain absent. See the
[public contract](worktree-checkpoint.md).

## API / Interfaces

### Store protection with original consent

`store.AttachmentSession` adds two synchronous read-only methods:

- `CheckProtectedRemoval(target, dataRoot, originalConsent)` checks the selected
  target against the old creation consent and returns `RemovalProtection`.
- `CheckRemovalSurvivors(survivingSource, dataRoot, originalConsent,
  expectedCanonicalDigest)` checks the still-live source and canonical store after
  removal against the final pre-Start `RemovalProtection.CanonicalDigest()`.
  All four arguments are required. Detached source copies do not establish
  canonical survival; two fresh post-Git scans alone cannot bless a new baseline.

Each call compares two bounded scans using the same session cancellation and
cumulative budget. Neither calls `Capture` or `Attach`, acquires a private-store
lease, writes, or grants new approval. A session with managed-hook authorization
is refused. Previously positive absence cannot adopt a newly initialized store.

For initialized stores, each approved target root must be missing or an exact
symlink to its approved canonical path. Detached files/directories, wrong or
dangling links, unsafe parents and canonical drift refuse regardless of `Force`.
Canonical nodes receive a whole-node metadata witness, including directory
descendants, not file-body reads or private-history execution. The existing
**16,384 aggregate work cap** is unchanged; deep/wide trees can exhaust it.

`RemovalProtection.Digest()` is an advisory descriptor hash, not permission or a
reservation. `IsApprovedLink(relativePath)` classifies only currently witnessed,
exact repository-relative private symlink spellings. Its private path map is not
an exported authorization list. Missing roots do not become approved links.

`CanonicalDigest()` excludes the selected source identity but binds original consent
and canonical mapping metadata, including directory descendants, across Git. The
executor carries its final pre-Start value into two post-Git survivor scans.
Same-bytes/new-inode replacement or a deleted canonical child becomes unknown,
not retirement/ACK. Metadata witnesses are not hostile byte-integrity guarantees.

### Git-loss observation and policy fence

`observeRemovalLoss` uses the repository discovered at the **target**, not the
surviving source. It reads NUL-delimited porcelain status with staged, unstaged,
untracked and ignored entries. Rename/copy records consume both NUL-delimited
names, with bounded path handling. Ancestor identities and leaf metadata/link
text are checked without following leaves.

This first slice refuses all collapsed ordinary directories, nested repositories,
unrelated ignored content and directory presentations, **even with `Force`**.
Only an exact `!! path` matching a currently witnessed private symlink is exempt.
There is no trailing-slash, prefix or descendant exemption, and no exemption for
tracked/untracked records. Healthy approved file and directory symlinks therefore
do not become dirty loss or artificially require force.

Before **and** after status, `removalIndexPolicy` reads bounded `ls-files --stage -z`
and `ls-files -v -z` results. Only stage-0 regular/executable files and symlinks
(`100644`, `100755`, `120000`) with uppercase `H` flags are supported. Unmerged
entries, gitlinks, sparse entries, assume-unchanged and skip-worktree refuse.

For tracked paths, `check-attr -z --stdin --all` supports only the **absence** of
`filter` and `working-tree-encoding`. Any present value rejects, including literal
driver names `set`, `unset`, `unspecified` and explicit negative attributes. Using
`--all` avoids mistaking sentinel-named clean/process drivers for absence before
status can execute them. These preflight probes do not execute conversion filters.
No configuration/index rewrite is performed; the before/after policy hashes must
match.

`Loss.Digest` is a metadata/index/status/protection observation, not a content hash
or writer exclusion. Ordinary staged/unstaged/untracked changes require explicit
force acknowledgement of loss; unsupported policy or loss classes refuse all
force. These checks are a cooperative preflight, **not atomic against foreign
config/index writers and not a universal sandbox** for a later Git invocation.

The shared `readGit` helper delegates to `readGitInput` with nil input; attribute
queries use that same bounded runner with NUL-delimited stdin. It disables optional
index locks, hooks, fsmonitor and lazy fetch, scrubs inherited Git/lifecycle context,
and bounds combined stdout/stderr. It does not make repository configuration
immutable. Loss observation has a ten-second ceiling and the existing 4,096-probe
filesystem budget; phases do not obtain fresh deadline allowances.

### Trusted host authority

`removalHostChecker.CheckRemoval(ctx, request)` is a trusted in-process read-only
interface, not a decoder of serialized operator permission. It exposes no stop or
close operation. The request binds operation UUID, repository ID, checkout UUID
and checkout reference. The version-1 witness must match all four and provide
`HostInstance`, `BindingRevision`, `State` and a binding count:

- `unbound`: exactly zero bindings;
- `closed`: 1–128 bindings, covering the entire target topology with no extra bindings.

This legacy checker rejects nil/default authority, errors, unavailable/unknown/open
state and stale/wrong-target evidence. Repeated checks must have the same digest.
The Engine's [generic removal bridge](worktree-removal.md#lease-free-generic-host-bridge)
collects actual catalog capability/binding/closed-or-unbound topology attestations
outside all leases and supplies a frozen correlated digest to the held-owner core.
Known bindings require complete exact coverage; unknown retained history refuses.
No host or force can bypass those facts. With no catalog **and no known binding**,
operator-quiescent removal is allowed with runtime visibility explicitly unverified,
not proof of no writers. Inventory `Host: "unknown"` and operator acknowledgement
are never synthetic host closure. Current adapters remain synthetic fixtures only.

## Data Flow

`Ledger.reviewProtectedRemoval` requires an **already-held healthy owner** and
executes under its mutex/validation fence. Acquiring that owner is itself a writer
operation outside this read-only API. Review performs no metadata writes and
creates no operation record.

1. Require a new operation UUID, a current registered linked target and matching
   current checkout reference, plus `operator_quiescent` and a confirmed acknowledgement
   of that reference. Main, bare, locked, prunable or unavailable targets refuse.
2. Qualify registry UUID/provenance and the original completed create receipt:
   known successful Git, recorded original consent, unmanaged creation, matching
   execution roots and healthy attachment evidence. Missing/unsupported provenance,
   unresolved global Git, target-overlapping incomplete/retry work and branch
   conflicts refuse. Nested checkouts, protected-root/source overlaps also refuse;
   the selected source must survive outside the target.
3. Read and pin the receipt/registry reconciliation scope. Check hook availability,
   trusted host authority, target repository and root identity. Use the original
   private consent/data root, never a fresh capture.
4. Observe protection and loss, then repeat protection, loss and host checks. Recheck
   scope/file identity, inventory/repository revision and target root identity;
   drift refuses rather than returning partial authority.
5. Return a new `protectedRemovalReview`: intent/plan, registry/checkout/create IDs,
   parent revision and receipt/identity digests, scope/protection/host digests,
   target-root identity and loss observation. Nothing is persisted or executed.

The plan pins **current branch/HEAD**, not the creation base. Legitimate branch/HEAD
changes within the same registered physical incarnation are allowed; the current
reference acknowledgement and review-time freshness checks remain mandatory.

## Edge Cases

### Separate destructive boundary

The [internal coordinator](worktree-removal.md#data-flow) now installs a process-local
exact-root absence permit after synchronized typed pending evidence and final guards,
immediately before one-shot Start. It qualifies owned Git completion, registration,
root/admin absence and pre-Git canonical survival before one-key ancestor retirement,
registry tombstone CAS and receipt ACK. All other owner checks remain strict.
Unknown outcomes and interrupted publications never authorize automatic resume;
broader resolution and owner recovery remain outside this checkpoint.

There is no `rm` fallback, branch deletion, runtime stopping or generic orphan
cleanup. The separate [`recover_leftover` remove mode](worktree-leftover-recovery.md)
reuses these guards only for a still-Git-registered linked target with durable
settled-create provenance and original consent. Neither force nor a read-only
descriptor supplies missing provenance or grants deletion authority to adopted
checkouts. A successful read-only review alone never authorizes effects.

### Validation limits

See the [removal validation boundary](worktree-removal.md#validation-boundary) for
the scope of the completed Linux checks and compile-only cross-builds.
Final evidence belongs in the canonical ticket. This does not claim native macOS,
minimum-Go, installed acceptance or full ticket completion. The documentation agent
performed no tests or builds.

## Example usage

Public preview is described in [protected removal](worktree-removal.md#example-usage).
Internally, a healthy held ledger can review a fresh operation
UUID and current `RemoveParams` using a trusted synthetic host checker. Clean
approved private links yield no ordinary loss; an ordinary changed file requires
`Force`, while an unrelated ignored directory still refuses with force. Success
returns only an in-memory review and leaves the checkout, private store, receipt
and registry unchanged. Only separate explicit saved-plan apply can delete.

## Related files

- [`internal/store/removal_guard.go`](../../internal/store/removal_guard.go): protection and survivor scans.
- [`internal/store/attachment_guard.go`](../../internal/store/attachment_guard.go): original consent, session and cumulative budget.
- [`internal/worktree/removal_review.go`](../../internal/worktree/removal_review.go): Git loss/index policy and host witness contract.
- [`internal/worktree/removal_admission.go`](../../internal/worktree/removal_admission.go): already-owned read-only review.
- [`internal/worktree/inventory.go`](../../internal/worktree/inventory.go): discovery and `readGitInput` delegation.
- [`internal/worktree/removal_bridge.go`](../../internal/worktree/removal_bridge.go): lease-free attestations, frozen authority and Engine review/apply.
- [`internal/worktree/contract.go`](../../internal/worktree/contract.go) and [`public_workflow.go`](../../internal/worktree/public_workflow.go): closed request/plan types and public protected preview/apply.
- [Ownership/receipt kernel](worktree-ownership.md), [registry/internal creation](worktree-create.md) and [guarded attachment](worktree-attachment.md): retained ownership, provenance and consent boundaries.

[Architecture index](index.md)
