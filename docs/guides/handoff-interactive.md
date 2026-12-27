# Interactive handoff composition

## Overview

Normal CLI interactive paths are wired to the existing production SDKs. One Start
invocation composes local review/creation with separate Send review/attempt; one
remote Collect invocation composes capture/recovery with Apply review/attempt.
**This is code completion, not full operational acceptance:** Send and source Apply
remain publicly qualification-blocked, and native prerequisites are unchanged.
See the [acceptance checklist](../plans/handoff-completion.md).

## API / Interfaces

These are the accepted input shapes (uppercase operands are placeholders):

```text
ygg handoff start --interactive --profile FILE --machine ALIAS --branch BRANCH --transport-config SENDCFG [--base REF] [--operation-id UUID] [--attempt-id UUID]
ygg handoff collect --interactive --remote --profile FILE --machine ALIAS --operation-id UUID --local-ready-file READY --policy-file POLICY --workspace-receipt-file RECEIPT --send-review-file SENDREVIEW --transport-config COLLECTCFG --recovery-root ROOT [--capture-id UUID]
```

Start defaults base to `HEAD`; omitted operation/attempt IDs are generated once.
Collect requires the original operation ID; omitted capture ID is generated once.
Attempt/capture must differ from operation. IDs are lowercase UUIDv4. Send and
Collect use **different transport schemas/files**, documented in [Send](handoff-send.md)
and [SSH Collect](ssh-collect.md). Unknown/duplicate flags, positional operands and
classic execution/saved-plan flags refuse. There is no `--yes` or interactive `--json`
flag; output is already JSON. Help: `ygg handoff start --interactive help` or
`ygg handoff collect --interactive help`.

### Controlling-TTY consent only

Prompts open `/dev/tty` read/write and require both a character device and native
terminal ioctl success (Linux `TCGETS`, Darwin `TIOCGETA`). Stdin is never consent;
pipes, redirected files, prompt injection into stdin and non-TTY character devices
cannot supply approval. No controlling TTY, EOF, no reply, wrong reply or I/O failure
means false/declined, not implicit yes.

Each stage displays its complete bounded metadata and effects, then separately asks
for required assertions: exact `ack local-ready`, `ack workspace`, and/or
`ack quiescent`, followed by exact `yes <full digest>`. Only the assertions requested
for that stage are asked. A digest reply alone supplies no ACK. Replies require a
completed newline; CRLF is accepted, arbitrary whitespace/case changes are not.

## Data Flow

1. **Start:** load profile and Send config, preview local Start, ask quiescence and
   full-digest consent, recheck selection, then call `start.ExecuteLocal`. Existing
   operation storage may be used, or the fresh v2 preview may plan an exact missing
   `0700` chain for separately confirmed creation. Preview itself creates nothing
   and repairs no permissions; lifecycle storage/admission rules are unchanged.
   Private attachments remain unsupported. Native Mac Start qualification is not inferred.
2. Only `local_ready` plus a **nil SDK error** supplies this driver's in-memory
   LocalReady acknowledgment. Markers are never inspected to infer success. Review
   Send metadata under a separate prompt; SSH trust/config hooks may execute.
   Review source-export/remote-creation intent under another prompt, then call
   production `send.Execute`: its public coordinator gate still refuses effects.
3. **Remote Collect:** load exact original evidence/current policy/config, preview,
   ask LocalReady/workspace/quiescence assertions and digest approval for SSH metadata
   review. Freshly reload; call `collect.ReviewRemote`. Separately prompt again for
   capture/recovery. Freshly reload and call `collect.RecoverRemote` with all original
   Mac arm64/privacy/storage, observer and producer-completion checks intact.
4. Only nil recovery error plus a complete verified **clean** recovery result proceeds
   in this interactive composition. Conflicts/local-unknown stop and retain evidence;
   standalone [Apply review](handoff-apply.md) has separate acknowledged reopening rules.
   Successful recovery observed in memory supplies the recovery ACK, not a marker.
5. Review Apply with both ACKs/quiescence, show the full plan, ask LocalReady and
   quiescence assertions plus exact digest confirmation, recheck inputs, then call
   production `collect.Apply`. Its public gate still returns qualification refusal.

Each SDK budget starts after human review (15 minutes, bounded by caller context).
Inputs/configuration are rechecked between phases; no test backend, qualifier,
environment variable or human ACK bypasses production admission.

## Edge Cases

Stdout is **one bounded metadata-only** `ygg.handoff.interactive-cli.v1` JSON result;
prompts are on the controlling TTY. Independent `localStart`, `send`, `capture`, `apply`
objects record dispositions/results/errors and operation/attempt/capture IDs.
Earlier successful work remains after later refusal, decline or unknown outcome.
There is no automatic rollback, retry, cleanup, file saving or installation.

Start's v2 preview binds `root_creation_effect` (existing ancestor identities and
ordered missing paths). Review these effects before consenting. `localStart` retains
the classic result's independent `root_creation` and `operation_reservation` evidence:
known created paths survive partial/unknown reports, including sync/close uncertainty.
Creation can precede reservation, so a crash may leave private empty directories
without a durable operation record. Inspect and retain known paths, then obtain a
fresh plan and explicit review rather than blindly rerun. Protected-root aliases and
held bindings are revalidated; execution drift prevents successful LocalReady.

The Mac operation root stores retained bytes/evidence, not the Git worktree. The
separate designated Mac `worktree_parent` places the lifecycle-created checkout;
the Linux Git-free destination is separate and is not created by this preparation.

When available, `local_ready` is a nested classic successful `ygg.handoff.cli.v1`
envelope and `collect_result` is a nested classic successful
`ygg.handoff.collect-remote-cli.v1` envelope. For later classic commands, **explicitly
extract and safely save the entire nested envelope**, not its `.local_start`/`.result`,
and not the outer interactive workflow document. Retain the full outer phase report
too. A later gate refusal/nonzero overall exit does not erase an independently
successful earlier phase. Continuation must rely on known successful phase outcome,
complete output delivery and original ACK history, never reconstructed markers.

Output overflow preserves phase dispositions/IDs but drops oversized results and
continuation envelopes, reports unknown and exits nonzero. Failed/short stdout also
exits nonzero: do not assume complete continuation data was delivered or replay to
obtain it. Capture/recovery may already have effects even when reporting fails.

## Example usage

The two input shapes above are illustrative, **not executed examples**. Review all
existing prerequisites before invocation; no bootstrap files, helpers or SSH trust
are prepared. Only the exact reviewed operation-root chain can be prepared by
confirmed local Start, not arbitrary storage or remote workspaces. Expect a stop before Send/Apply effects even
if every prompt is answered correctly. Building helpers does not change this:
see [build operations](../operations/handoff-build.md).

## Related files

- [Interactive driver and prompts](../../cmd/ygg/handoff_interactive.go) · [CLI dispatch](../../cmd/ygg/handoff.go)
- [Linux terminal proof](../../cmd/ygg/handoff_interactive_tty_linux.go) · [Darwin terminal proof](../../cmd/ygg/handoff_interactive_tty_darwin.go)
- [Start contract](../architecture/handoff-start-preview.md) · [Apply contract](../architecture/handoff-apply.md)

[Guides index](index.md) · [Documentation index](../index.md)
