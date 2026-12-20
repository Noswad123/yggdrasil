# Reviewed worktree lifecycle contract

## Overview

The current `ygg.worktree.v1` checkpoint is `reviewed_public_workflow`, not the
earlier read-only/internal-create gate. Strict saved-plan CLI/JSON routes support
native create, protected remove, attachment retry and observation-only
reconciliation, plus directory-only Open and historical inspection.
Git performs checkout effects; Yggdrasil records bounded identity,
consent and phase evidence. This is not a complete general worktree manager.
Existing private-file commands and ordinary-Git attachment retain their semantics.

**Host execution is retired:** catalogs, adapter interfaces, executors and fresh
registration admission are removed. No presentation adapters are advertised.
New well-formed JSON host requests return `action_unavailable` before effects,
without fallback. Retained shapes support exact read-only historical replay only.
Linux and Darwin are source targets, Windows unsupported. Native macOS, minimum
Go 1.23, installed acceptance and full ARC-0047 completion remain unqualified.
See [main-owned validation status](../index.md).

## API / Interfaces

### Available boundary

```text
ygg capabilities --json
ygg -C SOURCE worktree list --limit 128 --json
ygg -C SOURCE worktree open --branch existing-branch --json
ygg -C SOURCE worktree create --branch-mode new --branch feature/example --operation-id UUID --json
ygg -C SOURCE worktree remove --path PATH --checkout-ref REF --quiescent --operation-id UUID --json
ygg worktree create|remove --plan-file FILE|- --operation-id UUID --apply --json
ygg -C SOURCE worktree operation retry UUID --stage attachment --attempt-id ATTEMPT_UUID --json
ygg -C SOURCE worktree operation reconcile UUID --mode observe --attempt-id ATTEMPT_UUID --json
ygg worktree operation retry|reconcile UUID --plan-file FILE|- --attempt-id ATTEMPT_UUID --apply --json
ygg -C SOURCE worktree operation inspect UUID --json
ygg --data-root DATA_ROOT --state-root STATE_ROOT worktree api
```

Global flags precede commands; command flags precede positional operands except
the documented operation UUID after `retry`/`reconcile`. CLI paths resolve against
the caller's working directory; JSON paths must be absolute. Reviewed previews
require `source_dir` to be the canonical checkout root. Standalone open selects
exactly one path, unique branch or checkout UUID and returns a directory: it does
not change the shell, attach, infer runtime association or launch a host. Text
output refuses terminal-control paths; JSON represents them safely.

CLI host-selection, presentation-mode and reuse/readiness-lineage flags are removed:
they produce unknown-flag usage errors. Standalone Open accepts no operation ID,
attempt ID, apply or saved-plan flags. `CreateParams.Presentation` and
`OpenParams.Presentation` remain in shared JSON types to decode canonical old intent,
not to admit new hosted work or [registration](worktree-registration.md). JSON host
retry/reconcile choices likewise remain historical only.

Removal also accepts `--mode recover_leftover --origin-operation-id CREATE_UUID
--checkout-ref REF --quiescent [--path PATH | --checkout-id UUID] [--force]`, with
the same operation UUID and saved-plan apply workflow. This is a remove mode, not
a new action or destructive reconcile; see [leftover recovery](worktree-leftover-recovery.md).

### One-request JSON protocol

`worktree api` reads one bounded JSON value through EOF and writes one
newline-terminated response. There is no daemon/socket transport. `source_dir` is
authoritative; a non-default `-C` must agree. For example, a read request is:

```json
{"version":1,"request_id":"inventory-1","action":"list","source_dir":"/path/to/source","params":{"limit":128}}
```

The envelope has `version`, `request_id`, `action`, `source_dir`, `params`, and
reviewed operation correlation `operation_id` and, for retry/reconcile, `attempt_id`.
Fresh apply requires `apply: true`, the **complete Plan including evidence**, and
`expected: {repo_id, inventory_revision, plan_digest}` matching that plan. Original
params and execution roots must agree. Retry/reconcile require a distinct canonical
explicit AttemptID in both preview and apply, not an automatically generated key.
Pure reads reject mutation fields; previews reject apply guards.

Unknown/duplicate/case-alias keys, nulls, wrong types, invalid UTF-8, excessive
nesting, trailing values, missing required plan/evidence fields and unsupported
params reject. False/zero evidence cannot be omitted to manufacture authority.
Future well-formed versions return `unsupported_version`, not fallback.

`--plan-file` accepts a complete saved preview response or complete plan; `-` reads
stdin. Apply requires the original explicit operation UUID and matching attempt ID
where relevant. Do not combine saved input with new intent flags: the CLI refuses
rather than silently ignoring them or regenerating defaults. Roots must still match
the reviewed execution scope. The CLI constructs full `Expected` guards from the plan.

Responses carry `contract`, `version`, `request_id`, `disposition`, typed results
and safe errors. `receipt` is durable evidence, not a live worker assertion.
Historical combined create or registration/open may also return `presentation_receipt`;
composed phases/outcome do not rewrite the parent receipt. Successful leftover
recovery returns `recovery_origin_receipt` with its permanent joined proof, without
changing the origin's unknown Git outcome. `next_actions` currently offers safe
`operation.inspect` navigation when a receipt is returned, **not retry/cleanup
authority**. Exit 0 means `succeeded` or `preview`, 2 invalid request, otherwise 1;
inspect the envelope and phases, not exit status alone.

## Data Flow

1. Discover the canonical common Git directory and hash it for repository identity.
   Linked checkouts share it; separate clones/relocation do not automatically do so.
   Registry UUIDs require current physical root/admin/backlink qualification;
   unregistered rows retain `checkout_id: null`. Reads never adopt replacements.
2. Preview captures original choices, resolved branch/base/path, inventory and
   physical parent evidence plus a digest. It reserves nothing and creates no
   metadata. Public remove preview now uses the protected review, not just the older
   prospective path check. Pagination returns whole records and a revision-bound
   cursor; drift returns `stale_revision`, not a silently continued snapshot.
3. Apply looks up matching historical intent before new defaults, capacity or
   effects. Replay returns recorded evidence, including prepared/unknown
   outcomes; it never resumes Git, attachment or a missing presentation stage.
   Safe schemas, namespace and joined relations still validate: replay is not
   unchecked bytes or a promise of zero Git qualification probes.
4. Fresh admission validates the entire plan and freshness again under cooperative
   ownership. Creation captures original private consent (supported initialized
   store or positive absence), publishes pending uncertainty before Git, registers
   exact checkout identity and uses bounded guarded attachment. Follow-up stages
   use matching original consent, never newly expanded approval.
5. Legacy combined-create/registration replay composes only retained parent/child
   evidence through a valid joined scope. Missing child is partial/not-attempted;
   no host stage is admitted or resumed. Retained host reconciliation replay must
   match the exact attempt proof and receipt revision through final composition,
   not substitute the current latest slot or a newer child.
6. Removal captures a full-scope operator-quiescence proof outside owner/private
   leases, then revalidates under ownership; it fabricates no closed/unbound host
   attestation. Runtime visibility remains unverified. Known successful or unresolved
   host history blocks removal forever with this binary. Force, acknowledgement and
   provider absence are not closure. Validated settled failed/no-effect history
   permits only that host component; all native removal guards still apply.

### Placement preferences and roots

Lifecycle metadata defaults to
`${XDG_STATE_HOME:-$HOME/.local/state}/yggdrasil/worktrees/<repo_id>` independently
of private data; `--state-root` selects its parent. Roots must not overlap each
other, checkouts or Git metadata. The optional `<state-root>/<repo_id>/preferences.json`
is strict version-1 JSON, at most **32 KiB**, with optional absolute `worktree_root`:

```json
{"version":1,"worktree_root":"/external/worktrees"}
```

Placement precedence is explicit `path` or `worktree_root` (mutually exclusive),
then preferences, then sibling placement. Explicit placement does not consume
preferences. A selected root derives `<root>/<main-repository-name>/<branch-slug>`;
fallback derives a sibling `<repository-name>-<branch-slug>`. Reading preferences
does not initialize state. Explicit Settings Save may initialize namespace/pin
metadata only. Namespace creation permits an exact physically owned/private
preferences-only seed, not arbitrary existing directories or partial-state
adoption. New-admission accounting reserves 32 KiB each for placement and separate
UI preferences even when absent; legacy existing-slot reads/finalization retain
the earlier absent-UI reservation. See [Preferences and Settings](worktree-preferences.md).
Historical replay does not reinterpret today's preferences.

## Edge Cases

- Ten-second read/review budgets and one shared **120-second apply budget** cover
   lookup, Git and attachment; nested stages may shorten,
  never renew it. Complete stdin/EOF precedes the probe budget; this is not an
  input-stream deadline or hard real-time guarantee.
- Advertised limits include 64 KiB request, 1 MiB response, 4 KiB path/ref, 8 MiB
  inventory, 4,096 entries and 128 page rows; child stdout/stderr retain 64 KiB each.
  Receipts reserve 64 KiB each (8 KiB growth), at most 1,000 records, 128 active/
   8 MiB, and 64 MiB total logical metadata including 4 MiB registry and two 32 KiB
   preference reservations for new admission. Registry supports 4,096 entries. Combined limits can
  refuse earlier; logical reservations do not guarantee disk/sync success.
- Retained host result is bounded to 4,096 bytes, host recovery to 2,047 bytes and
  ordinary reconciliation to 4 KiB. Query capabilities for the advertised limits;
  legacy budgets are not shrunk and empty adapter lists are not an integration seam.
- Unknown Git, attachment or host results retain fences; only the validated
  permanent leftover-recovery join releases the eligible origin's logical fences
  without rewriting its unknown Git history. No new host settlement proof can be
  published; retained settled failed/no-effect evidence must validate exactly.
  No recursive-delete fallback, lock breaking, owner takeover,
   agent stopping or setup runner exists. Explicit `recover_leftover` is limited to
   a durable settled-create witness and the still-registered exact linked target;
   appearance alone, legacy receipts and de-registered orphan filesystems refuse.
- Managed/partial attachment retries conservatively refuse. Prepared abandonment
  is **internal only**, pristine/unstarted and metadata-only; no public mode exists.
  Git hooks/filters remain trusted native code. Cooperative owned-group cancellation
  is not a sandbox or universal descendant containment; normal Git background
  semantics are preserved on healthy release.

### Historical checkpoint evidence

Earlier read-only, registry/internal-create, managed-defer, observation, retry,
removal and synthetic-host checkpoints established scoped safety contracts before
public wiring. Their former empty `apply_actions` and
`guarded_attachment_internal_create` label are **history**, not current capability
gates. Prior focused/full/race results and Darwin compile-only evidence do not
qualify the latest source, native macOS or minimum Go. The main owner maintains
the validation ledger; this page creates no plan or ticket.

Current host-cleanup six-package full-check/race gates and Darwin arm64 CLI/core/UI/
store compile-only checks passed in the main owner's run; see
[current validation](../index.md#current-host-cleanup-validation). Retained
fixtures/goldens and native public/UI tests remain. Registry v1/v2 origins and
tombstones stay readable without migration, rewrites or capacity shrink. Native
macOS, minimum Go 1.23, human/installed acceptance and full ARC-0047/0048 completion
remain unqualified.

## Example usage

Use an existing disposable test repository and reviewed absolute paths, not real
secrets. These commands are instructions, not executed validation. Preview is
read-only; the final command **creates a checkout/branch and may attach private links**:

```sh
ygg -C /path/to/test/repo worktree create --branch feature/example --operation-id 11111111-1111-4111-8111-111111111111 --json > create-preview.json
# Review the entire response, resolved target and warnings before applying.
ygg worktree create --plan-file create-preview.json --operation-id 11111111-1111-4111-8111-111111111111 --apply --json
ygg -C /path/to/test/repo worktree operation inspect 11111111-1111-4111-8111-111111111111 --json
```

Use the same explicit data/state roots for both steps if customized. Repeating the
apply returns history, not another creation. For recovery, first inspect; preview
`operation retry UUID --stage attachment --attempt-id NEW_UUID` or
`operation reconcile UUID --mode observe --attempt-id NEW_UUID`, review the
saved response, then explicitly apply with the identical attempt UUID. Eligibility
may refuse; a fresh UUID alone cannot clear uncertainty. Host execution is retired,
not enabled by configuring a provider.

## Related files

- [Creation and registry](worktree-create.md), [attachment](worktree-attachment.md),
  [ownership](worktree-ownership.md): identity, consent and cooperative fences.
- [Registration history](worktree-registration.md) and [leftover recovery](worktree-leftover-recovery.md):
  retained adoption origins versus the still-supported provenance-qualified remove mode.
- [Host presentation](worktree-host-presentation.md), [retry](worktree-attachment-retry.md),
  [reconciliation](worktree-reconciliation.md), [removal](worktree-removal.md),
  [removal guards](worktree-removal-guards.md), [internal abandonment](worktree-prepared-recovery.md).
- [`cmd/ygg/worktree.go`](../../cmd/ygg/worktree.go): flags and saved-plan loading.
- [`contract.go`](../../internal/worktree/contract.go),
  [`preview.go`](../../internal/worktree/preview.go),
  [`public_workflow.go`](../../internal/worktree/public_workflow.go): closed types,
  capabilities, dispatch, guards and replay.
- [`legacy_create_presentation.go`](../../internal/worktree/legacy_create_presentation.go),
  [`removal_bridge.go`](../../internal/worktree/removal_bridge.go),
  [`placement_preferences.go`](../../internal/worktree/placement_preferences.go):
  historical composition, full-scope operator proof and placement precedence.

[Architecture index](index.md)
