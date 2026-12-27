# Read-only local handoff readiness

## Overview

`ygg handoff start --check-readiness` samples local prerequisites for a complete
saved Start preview. Runtime support is **Mac arm64 (Darwin arm64) only**. It is
separate from preview generation, confirmed local execution and interactive Start.
An updated installed `ygg` binary with this flag is required; uncommitted source
availability does not establish installed-command acceptance.

All checks are local and read-only: no `payload.Begin`, operation reservation,
`mkdir`, lifecycle apply, hook-fence acquisition, branch/worktree creation, source
capture, payload publication or SSH. Git and bounded native storage metadata are
read; this is not an operational-metadata-read-free or sandbox claim.

Missing operation storage (including missing parents) is now **planned, not
created**. A fresh v2 preview lists the exact private directory chain; readiness
samples its existing anchor. Neither preview nor readiness repairs permissions.

Success is **`local_checks_passed`**, never `local_ready`, approval, reservation or
full native qualification. Both public Send and source Apply fixed qualification
gates stay closed; no flag enables them. Destination native qualification remains
unrun. This interface is not an operational release or end-to-end acceptance claim.

## API / Interfaces

```text
ygg handoff start --check-readiness --profile FILE --machine ALIAS --plan-file FILE [--json]
```

- Profile and plan files are explicit; `--machine` is required, including for v1,
  and selects the exact declared alias. There is no SSH lookup or host probe.
- No confirmation (`--confirm-plan`), `--quiescent`, `--branch`, `--base`,
  `--operation-id`, `--interactive` or `--execute-local` flags are accepted.
  Operation identity, branch and pinned base come from the saved preview.
- The input is the complete plain `ygg.handoff.start-preview.v2` (or legacy v1) plan or complete
  successful `ygg.handoff.cli.v1` preview envelope, not a nested lifecycle plan,
  extracted digest or readiness result. Preserve every field, warning and zero value.
  It must be a bounded (1 MiB), effective-user-owned, single-link regular file,
  physically spelled without symlink aliases, unsafe bits or group/other write.
- Output is always JSON, even without `--json`. The separate envelope contract is
  `ygg.handoff.start-readiness-cli.v1`, version 1, with `disposition`, `warning`,
  `result` and `error`. It does not replace or revise the saved preview contract.
- For a v2 preview, a successful `result` has contract `ygg.handoff.start-readiness.v2`,
  `disposition: "local_checks_passed"`, the reviewed `operation_id` and
  `plan_digest`, `local_checks: "sample"`, `remote_send: "qualification_blocked"`,
  `source_apply: "qualification_blocked"` and warnings. It also includes
  `operation_storage: {disposition, create}`: disposition is `existing_private`
  with `create: []`, or `will_create` with ordered `{path, mode: 448}` entries.
  JSON decimal `448` means octal `0700`. Legacy v1 previews retain the v1 readiness
  result without this field and can use existing private storage only. Exit is 0.
- Refusal has `disposition: "refused"`, `result: null` and a classified error;
  usage errors exit 2, other failures exit 1. Where available, `error.details`
  contains structured `reason`, `scope`, `origin`, `key`, `view` and `path` evidence.
  Configuration origins and keys are sanitized/redacted, including driver names
  and conditional include keys; values, raw commands and raw stderr are not emitted.
  Paths may still identify local files: review output as local evidence.

The internal API is
`start.CheckReadiness(context.Context, start.Profile, start.PreviewPlan) (start.ReadinessResult, error)`.
Production callers cannot select a platform or backend.

## Data Flow

1. Load the exact selected profile and safely decode the complete saved preview;
   recheck the profile digest. Refuse an existing operation namespace without replay.
2. Regenerate the full read-only preview with the saved operation ID, branch and
   pinned base commit; compare the entire plan, not just its digest or selected files.
   Rediscover repository identity and repeat local admission.
3. Assess native configuration and attributes for the whole checkout before status
   can invoke conversion. Check source HEAD and the requested base's whole commit
   tree, plus index/cached and working views over the union of tree/index paths.
   Native default global/system attributes remain in scope; guarded read-runner
   working/cached attribute checks also apply before source status.
4. Hold and revalidate the reviewed existing directory identities and missing suffix,
   without preparing it. Sample positive native APFS/HFS physical-storage proof and
   at least **2 GiB** currently free on the nearest existing anchor (the operation
   root when already present). Confirmed Start repeats proof on the final root after
   creation. Capacity is not reserved; readiness does not exercise `BeginHeld` or
   its operation-root entry limit. Existing/final private roots require physical
   spelling, effective-user ownership, exact `0700` and no ACL. Ancestors may have
   the ordinary Mac HOME non-inheriting deny-delete-only ACL, with effective
   write/search at the anchor; unsafe ACLs, flags or metadata refuse without repair.
5. Recheck the profile after the sample and emit only the separate readiness result.
   Inputs and capacity can change immediately afterward.

## Edge Cases

### Configured drivers are not necessarily active

Configured LFS or other drivers' `clean`, `smudge`, `process` and `required` keys
are allowed only when **no `filter` or `working-tree-encoding` attribute is
declared in any assessed view**, including unset/false declarations. This is not
an LFS exemption or permission to invoke a driver. Unknown driver settings refuse.
A `README.md`-only export policy provides **no exemption**: local worktree creation
checks out the entire base tree, including unselected files.

Includes/conditional includes, worktree configuration, repository `info/attributes`,
explicit `core.attributesFile`, hook/fsmonitor overrides and other unsupported or
unknown core contexts fail closed on presence, regardless of value. Inherited
`GIT_`/hook context, checkout hooks/managed-hook artifacts, private repository stores,
replacement refs and grafts also refuse. No mutation-policy override, LFS/filter
disablement or global-configuration repair is part of readiness or its remediation.

Native Git must support **`check-attr --source`**. The project's existing Git 2.31
core minimum is not proof of this capability. Failed, unsupported or bounded-out
metadata probes refuse; readiness does not install or upgrade Git automatically.

### Stale plans and later execution

If inputs changed or the saved plan is stale, **request and review a fresh complete
preview**. Do not fabricate missing fields, rewrite warnings, edit the digest or
patch the saved plan to force acceptance. Existing serialized preview warnings and
contracts remain unchanged, even where their historical wording is broader than
current admission.

An old v1 preview cannot authorize directory creation. Obtain a **fresh v2 preview**
with an updated installed binary and review its `root_creation_effect`; do not
hand-edit or upgrade the saved v1 JSON. Preview version is independent of profile
version: external v2 profiles still resolve to the unchanged internal v1 profile.

Readiness acquires no lifecycle owner/hook fences and grants no execution consent.
Separately approved local execution repeats admission and installs a metadata-only
check inside the existing lifecycle owner/admission and hook fences immediately
before native creation; those fences are rechecked after the callback. Replacement
refs/grafts refuse at that final boundary too. Admission and cleanliness are checked
again on the created checkout before capture. These are cooperative samples, not
a hostile-writer lock. Existing operations are never replayed; partial/unknown
outcomes require inspection, not retry, adoption or rollback. See the
[execution contract](../architecture/handoff-start-preview.md#reviewed-local-execution).
Root creation can precede operation reservation: interruption may leave private
empty directories without a durable operation record. Retain the report's known
created paths, inspect them, then obtain a fresh plan and explicit review before
any new attempt; do not blindly rerun Start.

## Example usage

**Illustrative only; not run on the Mac.** The user-reported setup is source
`/Users/jdawson/code/m-explore` with export selection `README.md` only, a v2 profile
at `/Users/jdawson/.config/yggdrasil/handoff/profiles/m-explore.json`, and a complete
saved preview at `/Users/jdawson/HandoffReviews/m-explore/start-preview.json`.
`bumblebee.local` is the declared destination alias; its Linux root is unverified.
These reports are not filesystem, installed-binary or destination validation.

The Mac `operation_root` retains payload bytes and evidence, **not a Git worktree**.
The separate designated Mac `worktree_parent` is where the existing lifecycle kernel
creates the reviewed Git worktree. The Linux destination is a separate Git-free
workspace namespace, not created by this change; Send/Apply gates remain closed.
Before creation, regenerate and review a fresh v2 preview using the unchanged
preview command shape in the [profile guide](handoff-profiles.md#example-usage).
Help remains `ygg handoff start --help`; no Mac command was run here.

Only with an updated installed binary that supports the flag, on Mac arm64, and
the reviewed files already present:

```text
ygg handoff start --check-readiness --profile /Users/jdawson/.config/yggdrasil/handoff/profiles/m-explore.json --machine bumblebee.local --plan-file /Users/jdawson/HandoffReviews/m-explore/start-preview.json --json
```

Do not add confirmation, quiescence, branch/base or interactive flags. If this
preview is stale, request a fresh complete preview rather than reconstructing or
rewriting it. A passing sample neither verifies the Linux root nor authorizes a send.

## Related files

- [Profiles and exact machine selection](handoff-profiles.md)
- [Start preview, admission and partial-outcome contract](../architecture/handoff-start-preview.md)
- [Readiness API/result](../../internal/handoff/start/readiness.go)
- [Readiness CLI/envelope and safe plan reader](../../cmd/ygg/handoff_readiness.go)
- [Native configuration and whole-checkout attributes](../../internal/handoff/start/readiness_git.go)
- [Preview](../../internal/handoff/start/preview.go), [guarded Git reads](../../internal/handoff/start/git.go)
  and [saved-plan decoding](../../internal/handoff/start/saved.go)
- [Local execution](../../internal/handoff/start/execute.go) and
  [lifecycle final admission](../../internal/worktree/create.go)
- [Private operation root](../../internal/handoff/payload/store.go) and
  [native storage proof](../../internal/handoff/storageproof/check_darwin.go)
- [Reviewed root types](../../internal/handoff/start/operation_root_types.go),
  [held-root preparation](../../internal/handoff/start/operation_root_posix.go) and
  [Darwin privacy proof](../../internal/handoff/start/operation_root_darwin_arm64.go)

[Guides index](index.md) · [Documentation index](../index.md)
