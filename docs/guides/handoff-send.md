# Review and attempt a handoff send

## Overview

`ygg handoff send` continues an **already successful local Start**, without repeating
Start, Git creation or capture. It has three separate stages: offline intent preview,
explicit SSH metadata probe, and a confirmed execution attempt. **Execution is still
qualification-blocked; this command does not currently send source.** No flag opens
the fixed public coordinator gate. Command availability is not installed acceptance,
live SSH evidence, native execution qualification or an end-to-end handoff.

Native Start, Mac/SSH runtime, destination and live roundtrip acceptance remain open.
Separate [SSH Collect](ssh-collect.md), [Apply review/attempt](handoff-apply.md),
[interactive Start/Collect composition](handoff-interactive.md) and
[helper build targets](../operations/handoff-build.md) are implemented, without
opening public Send/Apply gates. See the [completion checklist](../plans/handoff-completion.md).
See [profiles and local Start](handoff-profiles.md) for the preceding stage and the
[send architecture](../architecture/handoff-send.md) for ownership and contracts.

## API / Interfaces

All three stages require explicit `--profile FILE`, `--machine SSH_ALIAS`,
`--operation-id UUID`, `--local-ready-file FILE` and `--transport-config FILE`.
All output is bounded JSON, even without `--json`; `ygg handoff send help` emits
JSON help. Duplicate flags, unknown flags and positional arguments refuse.

- Keep the original opaque local Start operation UUID unchanged. Do not derive a
  replacement from a path, branch or machine.
- `--machine` is mandatory on **Send even for v1 profiles**. It selects the exact
  declared alias, case-sensitively. The profile schema is unchanged. Transport JSON
  `machine` must exactly assert the selected alias; it is not another selector or
  override. Repeat the selection used by the successful local operation.
- If omitted in the offline preview, an attempt UUID is allocated once and returned
  as `preview.attempt_id`. Preserve it. Both probe and execute require that same UUID
  explicitly via `--attempt-id`. It must be distinct from the operation UUID and,
  when retained metadata is inspected, workspace/incarnation UUIDs. These are lowercase
  UUIDv4 values. A new attempt ID is **not resume or replay permission**.
- Probe requires `--probe-metadata --confirm-preview DIGEST
  --acknowledge-local-ready`. Execute instead requires `--execute --plan-file FILE
  --confirm-plan DIGEST --acknowledge-local-ready --quiescent`.

### Local readiness is a prerequisite, not something Send repairs

You must already have received and saved the **complete successful local Start CLI
envelope** (`ygg.handoff.cli.v1`, `disposition: "local_ready"`), with the original
command observed to exit successfully and its output successfully delivered. Save it
outside protected roots. A plain `local_start` result, a Start preview, payload
receipt or payload `ready.json` alone is not accepted. Do not fabricate an envelope
from disk markers, or treat a successful-looking file after failed output/exit as
acknowledged readiness.

`--acknowledge-local-ready` is your trusted **local assertion** of that original
success. Metadata cannot supply it, and saved reviews/digests do not imply it.
Probe and execute also validate retained create/payload provenance and manifest
metadata; their validation does not replace the assertion. If the local outcome is
partial, unknown or missing that observation, stop and inspect the original operation.
Send never recreates a checkout, recaptures source, invokes Git, replays Start or
adopts an uncertain local outcome.

### Separate explicit transport configuration

A suggested operator-owned location is
`~/.config/yggdrasil/handoff/transports/devbox.json`. This is **not automatically
looked up or created**: pass its actual file path with `--transport-config`.
Do not add these fields to the project profile. Every member below is required,
including `auth_socket` when empty. Unknown/duplicate keys, omissions, nulls or
noncanonical integer spellings refuse. Maximum transport input is 64 KiB.

```json
{
  "contract": "ygg.handoff.ssh-config.v1",
  "version": 1,
  "machine": "dev-linux",
  "ssh_path": "/usr/bin/ssh",
  "ssh_digest": "REPLACE_WITH_LOCAL_SSH_SHA256_LOWER64HEX",
  "remote_helper_path": "/home/example/.local/libexec/ygg-handoff-helper",
  "remote_helper_digest": "REPLACE_WITH_APPROVED_REMOTE_HELPER_SHA256_LOWER64HEX",
  "work_dir": "/Users/example/HandoffTransportWork/devbox",
  "home_dir": "/Users/example",
  "auth_socket": "",
  "journal_root": "/Users/example/HandoffSendJournals/my-project"
}
```

**This example is deliberately invalid until both digest placeholders are replaced.**
Each digest must be exactly 64 lowercase hexadecimal characters (`[0-9a-f]{64}`)
for the separately selected artifact, not a label or an arbitrary valid-shaped hash.
The local SSH artifact is inspected against its digest at probe/execute time. The
remote helper digest is configured provenance, **not remote binary attestation**;
Send does not install or remotely hash the helper.

Paths are illustrative, clean absolute paths, with no `~` or environment expansion
inside JSON. With the [profile example](handoff-profiles.md), work and journal roots
are disjoint from each other and **all five profile roots**: source, worktree placement
parent, operation, lifecycle state and lifecycle data. Keep that disjointness when
substituting real paths; do not put either root below the worktree parent. Conservative
Unicode/case-fold overlap checks apply. The remote helper/root use a different
namespace and do not select local writes. `home_dir` may contain project roots;
it is the child's HOME, **not an OpenSSH configuration root**. OpenSSH still uses
the native user's passwd-home/system configuration, without an isolated `-F` root.

`auth_socket: ""` explicitly omits `SSH_AUTH_SOCK`; there is **no environment
fallback**. Supply an explicit absolute socket path if needed. The narrow child
environment otherwise uses fixed PATH/locale, configured HOME and work-dir TMPDIR.
Existing SSH configuration, helpers, credentials and known-host trust must be trusted
and stable. `Include`, `Match exec`, `ProxyCommand`, `ProxyJump` and
`KnownHostsCommand` may run code or change files during a probe; fixed connection
options are not a sandbox for those hooks or every proxy hop.

### Input and storage safety

Keep profile, local-ready envelope, transport configuration and saved send review
outside **source, worktree placement, operation, lifecycle state/data, transport work
and journal roots**. Use bounded, effective-user-owned, physical-spelled regular
files: single hard link, no symlinks/aliased ancestors, group/other write or unsafe
special bits. File identity/metadata are rechecked. Profile and config caps are
64 KiB each, local-ready envelope 1 MiB, saved send review/output 256 KiB; the nested
coordinator plan has its own 64 KiB cap. Stable cooperating writers/ancestors remain
necessary; these checks are not a hostile-same-user sandbox.

Prerequisites are stage-specific:

| Stage | Storage/artifact observations |
| --- | --- |
| Offline preview | Reads only the three explicit local input files and validates selected path shapes/disjointness. It does **not** probe work/journal existence, retained storage, SSH artifacts or native facilities. |
| Metadata probe | Requires existing private retained operation/provenance and payload metadata; inspects the pinned local SSH executable, native observation facility and existing owner-private physical `0700` transport work directory/lease. The remote selected root/helper and existing SSH trust must support metadata controls. Journal is intent only, not created or opened. |
| Execution attempt | Reloads explicit inputs and saved review, reopens retained metadata and checks current peer/artifact identity. The fixed qualification gate stops before controls or journal access. The coordinator's later journal prerequisite is a pre-existing physical owner-private `0700` root, disjoint from local operational roots; today's blocked attempt does not prove it usable. |

There is no automatic mkdir, chmod, tool installation, known-host repair, profile
setup or operator-state initialization. Prepare and review prerequisites separately;
an offline preview is not proof they exist. Transport inspection may acquire/release
its work-directory lease; do not describe the approved probe as universally write-free.

## Data Flow

1. **Offline:** load explicit profile, saved local-ready envelope and transport JSON;
   validate selections and recheck them. Return intent, counts, paths, attempt ID and
   digest without retained/source reads, artifact inspection, Git, SSH or creation.
2. **Probe:** require the exact current preview digest and trusted readiness assertion
   before retained metadata inspection or peer construction. Perform selected-root
   inspection, capabilities, then selected-root reinspection: **three SSH controls**,
   each capped at 30 seconds, within a 90-second overall probe budget (the coordinator's
   inner two-control review has a 60-second cap). Require bounded complete replies,
   actual EOF and known-zero exits. No source/blob bytes, receiver start, journal
   creation or source-export authority follows. Return a full `review_only` review.
3. **Attempt:** freshly load profile/config/readiness and full saved review, compare
   all bindings and outer digest, reopen source metadata and match source/manifest/
   workspace/incarnation plus peer artifact identity. Call **only public
   `coordinator.Execute`**. Its fixed empty qualification set returns nonzero
   `qualification_blocked` before any execution controls, receive, journal or retained
   blob reads. Earlier invalid/stale inputs may refuse before reaching that gate.

The source policy remains the unchanged sorted **exact-file inventory**; no globs,
recursive discovery, broadened private-file consent or recapture is introduced.

## Edge Cases

- A changed profile/config/readiness, mismatched approval, unsafe external file,
  changed peer artifact or incompatible metadata refuses. Review fresh intent rather
  than editing a digest to force acceptance. No digest authenticates the remote or
  grants qualification.
- All modes emit `ygg.handoff.send-cli.v1`, version 1. Offline success has
  `disposition: "offline_preview"` and `preview`; probe success has
  `disposition: "review_only"` and `review`. In a successful probe envelope,
  `preview`, `result` and `error` are explicitly null. Save that whole successful
  envelope directly as `--plan-file`; a complete plain `ygg.handoff.send-review.v1`
  Review is also supported. A nested coordinator plan alone is not a send review.
- Usage errors exit 2; refusals/blocked attempts exit nonzero (normally 1). A valid
  blocked attempt reports `error.code: "qualification_blocked"`, with no receipt and
  receive/sender/half-close/reply not attempted. Do not mistake that for a transfer.
- Preserve successful local worktrees/payloads and uncertain evidence. Existing
  fences or unknown outcomes never authorize a new attempt to resume. There is no
  automatic retry, cleanup, remote overwrite or end-to-end/native-qualified path.

## Example usage

These commands are **not executed evidence**. They assume a separately reviewed
profile and corrected transport file, a previously observed successful local-ready
envelope, and safe existing external review storage. `OPERATION_UUID` below means
the original local Start UUID, not a new one. All uppercase operands must be replaced.
The examples use the profile guide's `dev-linux` alias and unchanged local roots.

### 1. Default offline preview

```text
ygg handoff send --profile /Users/example/.config/yggdrasil/handoff/profiles/my-project.json --machine dev-linux --operation-id OPERATION_UUID --local-ready-file /Users/example/HandoffReviews/my-project-local-ready.json --transport-config /Users/example/.config/yggdrasil/handoff/transports/devbox.json --json
```

Review the full JSON. Record **`preview.attempt_id`** as `ATTEMPT_UUID` and
**`preview.digest`** as `PREVIEW_DIGEST`. An omitted attempt is allocated for this
preview only: rerunning without it chooses another, so repeat the returned value
explicitly for every subsequent stage (and for another preview of the same intent).

### 2. Separately approved SSH metadata probe

Only after reviewing SSH effects and asserting the original successful local Start:

```text
ygg handoff send --profile /Users/example/.config/yggdrasil/handoff/profiles/my-project.json --machine dev-linux --operation-id OPERATION_UUID --attempt-id ATTEMPT_UUID --local-ready-file /Users/example/HandoffReviews/my-project-local-ready.json --transport-config /Users/example/.config/yggdrasil/handoff/transports/devbox.json --probe-metadata --confirm-preview PREVIEW_DIGEST --acknowledge-local-ready --json
```

Check successful exit and `review_only`; save the **complete stdout envelope** in
`/Users/example/HandoffReviews/my-project-send-review.json` using your approved safe
file-saving method. The command does not create that review file. Review all bindings,
not just counts. Record **`review.digest`** as `REVIEW_DIGEST`: this is the outer send
Review digest, **not `review.plan.digest`**. For a plain Review it is the top-level
`digest`, not `plan.digest`. The two approvals are not interchangeable.

### 3. Confirmed attempt (expected qualification refusal, not sending)

After full review and a fresh assertion of stable source/configuration and cooperating
quiescent writers, repeat the same operation, attempt, files and selection:

```text
ygg handoff send --profile /Users/example/.config/yggdrasil/handoff/profiles/my-project.json --machine dev-linux --operation-id OPERATION_UUID --attempt-id ATTEMPT_UUID --local-ready-file /Users/example/HandoffReviews/my-project-local-ready.json --transport-config /Users/example/.config/yggdrasil/handoff/transports/devbox.json --execute --plan-file /Users/example/HandoffReviews/my-project-send-review.json --confirm-plan REVIEW_DIGEST --acknowledge-local-ready --quiescent --json
```

If preceding validation succeeds, expect nonzero `qualification_blocked`. Neither
`--execute`, acknowledgment nor quiescence enables native qualification. Do not
replay Start or allocate another attempt to bypass the refusal.

## Related files

- [Send ownership and contracts](../architecture/handoff-send.md)
- [Start/readiness contract](../architecture/handoff-start-preview.md)
- [SSH transport and trusted configuration](../architecture/handoff-sshpeer.md)
- [Coordinator gate and operation fencing](../architecture/handoff-coordinator.md)
- [Remaining handoff plan](../plans/remote-handoff.md)
- [Send CLI](../../cmd/ygg/handoff_send.go)
- [Input/config/review orchestration](../../internal/handoff/send/send.go)

[Guides index](index.md) · [Documentation index](../index.md)
