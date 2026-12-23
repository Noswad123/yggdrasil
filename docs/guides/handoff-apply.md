# Review and attempt returned-source Apply

## Overview

`ygg handoff apply` implements a separate, noninteractive local review and confirmed
attempt after acknowledged verified Collect recovery. **Public execution remains
qualification-blocked.** Review can read retained bytes and affected source paths;
it does not enable mutation, contact SSH, recapture or replay Start/Collect.
See the [implementation contract](../architecture/handoff-apply.md) and
[finite completion checklist](../plans/handoff-completion.md).

The target is the historical `LocalReady` checkout (`WorktreePath`, reopened as
`CheckoutProof.Path`), **not the profile's original `SourceDir`**. Received filenames
are relative candidates, never absolute path authority. No merge, stash, reset,
stage, commit, index refresh, automatic rollback or retry is provided.

## API / Interfaces

Every review and attempt requires all of these selections and assertions:

| Flag | Meaning |
| --- | --- |
| `--profile FILE --machine ALIAS` | Unchanged historical selected Start profile and exact declared alias; no host is contacted. |
| `--operation-id UUID --capture-id UUID` | Original Start UUID and distinct verified recovery CaptureID, both lowercase UUIDv4. |
| `--local-ready-file FILE` | Complete originally observed successful Start CLI envelope, not a marker or plain result. |
| `--policy-file FILE` | Separate current exact-file `ygg.handoff.collect-policy.v1` approval. |
| `--recovery-root DIRECTORY` | Existing separate private recovery root containing `collect-<CaptureID>`. |
| `--collect-result-file FILE` | Complete observed local-file or remote Collect CLI result envelope, not `ready.json` or a bare receipt. |
| `--acknowledge-local-ready` | Assert original successful LocalReady output and exit were observed. |
| `--acknowledge-recovery` | Assert verified recovery completion and complete output were observed. |
| `--quiescent` | Assert stable source, policy, configuration and cooperating writers throughout review/attempt. |

**Both ACKs and quiescence are mandatory even for read-only review**, before retained
body or affected-source review. The recovery ACK need not assert zero overall Collect
exit: verified recovery with conflicts/local-unknown review can legitimately exit 1.
Partial or publication-unknown recovery is never sufficient. An old clean report is
not current source truth; a fresh review must succeed globally.

Keep input files and saved plans outside all protected profile roots (including the
entire worktree placement parent) and recovery root. Bounded, owned, single-link,
physical-spelled regular-file checks apply. Nothing prepares or repairs storage.

Current policy uses the [Collect policy schema](handoff-collect.md#separate-current-policy).
It must cover **all baseline and returned paths**, including unchanged/deleted paths
and new additions; exclusions/revocation refuse before returned body reads. A reviewed
policy revision may differ from historical recovery ingress policy. Do not edit the
historical profile or relabel the retained manifest/receipt to match it.

Output is always `ygg.handoff.apply-cli.v1` JSON; `--json` is optional. Unknown,
duplicate, omitted required flags and positional arguments refuse (usage exit 2).
`ygg handoff apply help` emits JSON help. Review cannot accept execution-only flags.

## Data Flow

1. Load and validate explicit evidence, current policy and trusted assertions.
2. Reopen acknowledged recovery and verify every retained returned body before
   observing affected source files. Recheck checkout/lifecycle lineage and roots.
3. Compare every affected local path with the baseline: additions require absence;
   modification/deletion require matching bytes and portable executable mode.
   **Any conflict, unknown state, unsafe metadata or preflight failure refuses the
   entire plan**, not just that path. Unrelated dirty files/index are preserved.
4. Review the full plan: exact source root, steps, before/after metadata, native
   bindings, new directories, mode policy, recovery and journal location, warnings
   and execution qualification. Read-only review creates no owner lock or journal.
5. Explicitly save the complete successful review envelope or complete bare plan,
   record `plan.digest`, then repeat identical selections/assertions with `--execute
   --plan-file FILE --confirm-plan DIGEST`. A digest alone is not a saved plan.
6. With valid pure admission, public `collect.Apply` returns `qualification_blocked`,
   `source: "not_attempted"` before backend I/O, owner acquisition, journal or source
   effects. CLI evidence loading before that call is not mutation qualification.

## Edge Cases

The private effect engine is implemented, not publicly enabled or native-qualified.
New files map regular/executable intent to `0600`/`0700`; new directories use `0700`.
Replacements preserve the existing private (`0600`/`0700`) versus public-read
(`0644`/`0755`) class and file GID. Unsupported file xattrs, ACLs, flags and
noncanonical modes refuse, not silently strip or repair metadata. See the
[native metadata and race boundaries](../architecture/handoff-apply.md).

Retain the **full result**, not a boolean “applied”: `disposition`, `source`, IDs,
`journal_directory`, recovery receipt, `paths` and `directories`, including each
`path`, `action`, `state`, and `stage`. Source accounting distinguishes
`not_attempted`, `applied`, and `unknown`; path states also expose staging/publication.
Hidden staging files or new parents are already effects, even before final publication.
Preserve journals, staging and recovery on errors, interruption or failed output;
do not replay, delete evidence or infer rollback. Later close/journal failure can
make the overall outcome unknown without erasing earlier per-path successes.

## Example usage

Schematic only; **not executed**, not a native acceptance procedure. Replace every
uppercase operand with independently reviewed existing inputs. Save output by an
explicit safe method that cannot truncate inputs or existing evidence.

```text
ygg handoff apply --profile FILE --machine ALIAS --operation-id OPERATION_UUID --capture-id CAPTURE_UUID --local-ready-file READY --policy-file CURRENT --recovery-root ROOT --collect-result-file COLLECT_RESULT --acknowledge-local-ready --acknowledge-recovery --quiescent
```

After successful complete review output/exit, save the full envelope as `APPLY_PLAN`
and review its `plan.digest` as `APPLY_DIGEST`. This next command is an expected
qualification refusal, not an available native mutation workflow:

```text
ygg handoff apply --profile FILE --machine ALIAS --operation-id OPERATION_UUID --capture-id CAPTURE_UUID --local-ready-file READY --policy-file CURRENT --recovery-root ROOT --collect-result-file COLLECT_RESULT --acknowledge-local-ready --acknowledge-recovery --quiescent --execute --plan-file APPLY_PLAN --confirm-plan APPLY_DIGEST
```

## Related files

- [Apply CLI](../../cmd/ygg/handoff_apply.go) · [Plan/types](../../internal/handoff/collect/apply_types.go)
- [Review](../../internal/handoff/collect/apply_plan.go) · [Public gate/private engine](../../internal/handoff/collect/apply.go)
- [Interactive composition](handoff-interactive.md) · [SSH Collect](ssh-collect.md)

[Guides index](index.md) · [Documentation index](../index.md)
