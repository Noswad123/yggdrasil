# Handoff profiles and machine selection

## Overview

A handoff profile is reusable local intent, not execution approval. V2 shares one
source policy and local layout across explicitly declared destinations. The public
Start producer remains **Mac arm64 only**. Configuration-format availability does
not establish installed-command acceptance or native Start qualification.

Default preview is an effect-free **local read**: it observes the profile,
Git source/status and lifecycle metadata but creates no worktree or payload and
sends nothing. Separately confirmed `--execute-local` can create the reviewed local
branch/worktree and private retained payload; it does not create a remote workspace.
Neither path invokes SSH, reads SSH configuration, performs network/host discovery,
installs tools or applies returned source. No actual source transfer, native
qualification or production-gate opening is established by this profile support.

## API / Interfaces

`--profile FILE` always names an explicit JSON file, not a registered profile name.
A suggested operator-owned location is
`~/.config/yggdrasil/handoff/profiles/my-project.json`; it is **not automatically
looked up**. There is no profile registry or setup command.

- V2: `contract: "ygg.handoff.profile.v2"`, integer `version: 2`, and
  `destinations` containing 1–32 `Remote` entries instead of v1's `remote` object.
  Each entry has required `ssh_host`, `address_family` and `root` fields.
- `--machine SSH_ALIAS` selects the entry whose `ssh_host` is an **exact,
  case-sensitive match**. The selector is the alias itself; there is no independent
  machine-name mapping, default destination or override. Selection is required even
  with one destination. The flag may be supplied only once.
- An alias is 1–128 ASCII characters, starts with a letter/digit and otherwise uses
  letters, digits, `.`, `_` or `-`. It is not `user@host`, a port or SSH arguments.
  Address family is exactly `auto`, `ipv4` or `ipv6`; it is intent, not a probe.
- V1 (`ygg.handoff.profile.v1`, version 1, single `remote`) remains accepted without
  `--machine` on Start. If supplied, the selector must exactly match the embedded
  `remote.ssh_host`; it cannot override that host. The separate Send command always
  requires `--machine`, including for v1.

Both formats are closed schemas: every field is required, including
`policy.excluded: []` when empty. Unknown/duplicate keys, nulls, omissions and
noninteger version/revision spellings refuse. Input and canonical profile size are
bounded to 64 KiB. The ID is a safe lowercase slug, revision a positive integer.

The profile must be outside the repository/source, operation and lifecycle
state/data roots: an effective-user-owned regular file, single hard link, no
symlinks (including path aliases), no group/other write or unsafe special bits.
The loader rechecks identity and metadata; cooperating writers must remain stable.
JSON roots are clean absolute paths: **no `~` or environment-variable expansion**.
Keep operation/state/data roots mutually disjoint and outside source/worktree
placement and Git metadata. The worktree parent cannot be inside the source;
the example uses wholly disjoint local roots. Remote roots are a separate POSIX
namespace and do not designate local writes.

The Mac `operation_root` is retained payload-byte/evidence storage, **not a
worktree**. The separate designated Mac `worktree_parent` places the Git worktree
created by the existing lifecycle kernel. The Linux remote workspace is a separate
Git-free destination; reviewed operation-root preparation does not create it.

## Data Flow

1. Read the explicit safe file; validate the entire schema and **every destination**,
   including unselected entries. Duplicate exact aliases refuse.
2. Resolve the selected entry plus all shared fields to the existing v1 internal
   profile. Profile version/digest resolution is unchanged. New previews independently
   use `ygg.handoff.start-preview.v2` with required `root_creation_effect`; external
   v2 profiles are unaffected. Legacy v1 preview digests/history remain supported.
3. Bind selected alias, root and address family, shared data and revision into the
   resolved profile digest and reviewed plan. Preview reopens/rechecks the profile
   before returning JSON.
4. For local execution, reload with the same selector, verify the saved complete
   plan and exact digest, then regenerate/revalidate before any local effect.

Between preview and separately approved execution, the distinct
[`--check-readiness` interface](handoff-readiness.md) can sample the complete saved
preview and local prerequisites on Mac arm64. It requires an updated installed
binary and explicit `--machine`, even for v1. Its separate CLI/result contracts
return `local_checks_passed`, not `local_ready` or approval; confirmation,
quiescence, branch/base and interactive flags are not accepted. It creates nothing
and uses no SSH. Stale input requires a fresh preview, never a rewritten saved plan.

## Edge Cases

- Missing v2 selectors and explicitly empty, malformed, repeated or unmatched
  selectors refuse; no fallback to another alias or SSH lookup occurs. Case-distinct
  aliases are distinct entries.
- Invalid unselected entries refuse the whole profile. Valid edits to unselected
  entries or destination ordering do not change the selected digest or invalidate
  its saved plan **unless revision changes**. Changing the selected alias/root/family,
  shared data or revision makes the reviewed plan stale: request a new preview.
- `policy.paths` is a nonempty, sorted, exact literal file inventory, not globs,
  directories or recursive discovery. `policy.excluded` is an explicit sorted list
  of excluded prefixes; selected files cannot fall under it. Preview requires clean
  committed tracked regular/executable files, with portable path and size checks.
- Preview is not a reservation or export permission. Local execution also requires
  private physical operation storage (existing or exactly planned by a fresh v2
  preview for confirmed creation), inactive checkout processing and
  no repository private store. Configured inactive LFS/other drivers can pass only
  after whole-checkout native and guarded attribute checks, not merely the selected
  export files; even a README-only policy has no exemption. Unsupported configuration
  contexts still fail closed. Native Git must support `check-attr --source`; the
  existing core Git 2.31 minimum alone is insufficient. Do not disable filters/LFS
  or repair global configuration to bypass admission. Existing operations are not
  replayed; inspect retained evidence after partial/unknown outcomes. See the
  authoritative contract below for admission
  and recovery boundaries.
- Missing operation roots/parents are only planned by preview/readiness, never
  created or permission-repaired. The v2 effect binds existing anchor identities and
  an ordered `0700` creation chain. Existing/final roots must be owned, physical,
  exact `0700` with no ACL; the narrow ordinary HOME ancestor deny-delete-only ACL
  allowance is not permission to relax private-root privacy. Unsafe ACLs/flags refuse.
- V1 saved previews authorize existing roots only. Use an updated installed binary
  to generate and review a fresh v2 preview before creation; never hand-edit old
  warnings, contracts or digests. After partial/unknown creation, retain known paths
  and inspect before fresh planning and explicit review. Empty private directories
  may exist before any durable operation record; blind reruns are not recovery.

## Example usage

This is a complete v2 JSON example, not a command to create operator configuration.
Paths, source inventory and aliases are illustrative and require separate review;
the example does not assert that these locations or hosts exist.

```json
{
  "contract": "ygg.handoff.profile.v2",
  "version": 2,
  "id": "my-project",
  "revision": 1,
  "source_dir": "/Users/example/Projects/my-project",
  "worktree_parent": "/Users/example/HandoffWorktrees/my-project",
  "operation_root": "/Users/example/HandoffOperations/my-project",
  "lifecycle_state_root": "/Users/example/HandoffState/my-project",
  "lifecycle_data_root": "/Users/example/HandoffData/my-project",
  "destinations": [
    {
      "ssh_host": "dev-linux",
      "address_family": "auto",
      "root": "/home/example/workspaces/my-project"
    },
    {
      "ssh_host": "dev-linux-v6",
      "address_family": "ipv6",
      "root": "/home/example/workspaces/my-project-v6"
    }
  ],
  "policy": {
    "paths": ["README.md", "src/main.ts"],
    "excluded": []
  }
}
```

Assuming a separately reviewed profile already exists at the explicit path below,
preview only (JSON to stdout; no local creation or remote effects):

```text
ygg handoff start --profile /Users/example/.config/yggdrasil/handoff/profiles/my-project.json --machine dev-linux --branch handoff/demo --base HEAD --json
```

The command shape and `ygg handoff start --help` are unchanged. With an updated
installed binary this generates a fresh v2 preview, including any missing operation
storage chain. Source availability is not installed-release or native acceptance;
no operator filesystem commands or Mac commands were executed for this update.

Review and retain the **complete** successful JSON envelope or plain plan in a safe,
owner-controlled, single-link regular file outside source/operation/lifecycle roots.
Do not extract only `worktree_preview` or a digest. After separate approval of the
local writes and acknowledgement of stable source/configuration and no competing
writers, the distinct local-effect command repeats the same machine:

```text
ygg handoff start --execute-local --profile /Users/example/.config/yggdrasil/handoff/profiles/my-project.json --machine dev-linux --plan-file /Users/example/HandoffReviews/my-project-preview.json --confirm-plan DIGEST --quiescent
```

`DIGEST` must be replaced with the exact reviewed plan's 64-character lowercase hex
`digest`. Branch/base/operation identity come from the saved plan, not extra execution
flags. This invocation may first create the exact reviewed operation-storage chain,
then create the local worktree and retained payload, **not
send them**. These examples have not been executed or natively qualified here.

After receiving and saving the complete successful `local_ready` CLI envelope with
the original successful exit/output observation, continue with the separate
[send workflow](handoff-send.md). It uses this unchanged profile plus an explicit
transport file: default offline intent, separately approved SSH metadata review,
and an execution attempt that remains qualification-blocked. Do not replay Start
to repair missing acknowledgment or an uncertain outcome.

## Related files

- [Read-only readiness workflow and reported Mac example](handoff-readiness.md)
- [Start profile/preview/local execution contract](../architecture/handoff-start-preview.md)
- [Remote handoff plan and remaining gates](../plans/remote-handoff.md)
- [Selection schema and resolution](../../internal/handoff/start/machine_profile.go)
- [Profile loading and validation](../../internal/handoff/start/profile.go)
- [Shared profile, remote and policy types](../../internal/handoff/start/types.go)
- [Preview CLI](../../cmd/ygg/handoff.go) and [local execution CLI](../../cmd/ygg/handoff_local.go)

[Guides index](index.md) · [Documentation index](../index.md)
