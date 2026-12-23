# Review and capture with the developer Collect helper

## Overview

`cmd/ygg-handoff-collect-helper` is a separate developer-only executable for the
read-only Linux amd64/arm64 producer. It is not installed or itself an SSH client,
source apply, or a natively accepted backend. The separate
[SSH Collect command](ssh-collect.md) now invokes a selected helper through typed SSH.
The [architecture contract](../architecture/handoff-remote-collect.md) owns wire format,
authority and held-handle lifecycle. No command in this guide was executed.

**Do not pass full capture stdout to `ygg handoff collect --stream-file`.** That
[existing command](handoff-collect.md) still consumes explicitly selected local
fixtures with a **plain existing transfer stream** and separate Collection JSON.
The helper emits an outer capture envelope. Explicit `--remote` mode now negotiates,
captures and adapts that envelope internally; local-file mode is unchanged.
Native capture-client runtime qualification remains pending.

## API / Interfaces

```text
ygg-handoff-collect-helper capabilities
ygg-handoff-collect-helper review < intent.json
ygg-handoff-collect-helper capture --confirm-intent DIGEST --acknowledge-workspace --quiescent < intent.json
```

Use a separately selected existing developer executable, not an assumed installed
command. `help` also returns bounded JSON. The advertised Commands are `capabilities`,
`review`, `capture`. Responses use `ygg.handoff.collect-helper.v1`, integer version 1,
with a 128 KiB JSON cap. Capabilities report source-read-only, Linux capture support
(`candidate_native_pending`), and `native_accepted: false`; unsupported platforms
cannot capture. This does not modify the legacy four-command/64 KiB helper contract.

`review` reads only supplied intent data through **actual stdin EOF**. It opens no
root/source and grants no read consent. Its summary includes intent digest, root,
IDs, baseline/receipt/current-policy digests, approved paths/exclusions, baseline
counts and warnings. Retain and review the **entire original intent**, not just the
summary. Successful decoding/review cannot establish original receipt ACK, policy
freshness, source truth or approval provenance.

### Owner-supplied intent

Supply a closed `ygg.handoff.collect-capture-intent.v1` document, integer version 1.
Every field is mandatory, with exact spellings:

| Fields | Source / review obligation |
| --- | --- |
| `contract`, `version` | Exact intent contract and integer 1. |
| `root_path`, `root_identity` | Explicit known physical destination root and expected identity, not a workspace search or arbitrary source path. |
| `receipt` | Complete original expected workspace receipt; independently establish that the original sender observed this exact receipt **and known zero exit**. `ready.json` is not that evidence. |
| `baseline` | Complete strict original Export, matching receipt/workspace/incarnation and immutable baseline policy. |
| `capture_id` | Explicit distinct canonical lowercase UUIDv4 for this capture. |
| `policy_digest` | Independently trusted **current** policy digest, not authority copied from a received stream. |
| `paths`, `excluded` | Explicit sorted nonnull arrays of exact portable file paths and excluded component prefixes (`[]` if no exclusions). |

Intent input/canonical size is bounded to 8 MiB + 64 KiB; baseline retains its 8 MiB
manifest bound. Combined paths/exclusions JSON is bounded to 64 KiB and each array
to 20,000 entries. Unknown/duplicate/aliased keys, omissions, nulls and trailing
documents refuse. Use complete typed values, not placeholder receipts or partial
baseline objects. The internal `remotecollect.Intent` type and `DecodeIntent` define
the schema; this helper does not generate provenance or discover policy files.

**All baseline paths remain currently approved**, even unchanged/deleted files.
Explicitly include each new candidate, including approved paths expected absent.
Excluded prefixes use portable Unicode/case-fold component comparison. No directory,
glob, recursive inventory, unknown-path deletion inference or cache discovery exists.
Unknown observations refuse capture. The inventory is complete only within this
allowlist, not the whole workspace.

`capture` requires all three flags before `Produce`: exact reviewed intent digest,
explicit original workspace ACK assertion, and quiescent cooperating writers.
`--confirm-intent` accepts a lowercase 64-hex digest (separated or `=` form); boolean
flags are bare true or `=true` only. Repeats, aliases, unknown options, positionals
and terminators refuse. There are no arbitrary SSH/argv/environment/root flags,
backend selectors or qualification overrides. Flags are owner consent, not a means
to manufacture missing historical evidence.

## Data Flow

1. Independently obtain trusted baseline/receipt/root/current-policy data and prepare
   the complete intent outside protected roots. Review original sender ACK provenance.
2. Invoke `review`, supply actual stdin EOF, and inspect the original intent alongside
   every summary binding. Record `review.intent_digest`; do not confirm blindly.
3. Stop cooperating source/configuration writers. Confirm that exact unchanged intent,
   assert original receipt-plus-zero-exit history, then explicitly choose capture.
4. Capture opens only derived `workspace-<WorkspaceID>`, validates immutable controls
   and held bindings, observes every approved path twice, and streams all present
   approved files, including unchanged files. Final reobservation of all paths and
   successful verification/closes precede terminal output.
5. An internal SDK consumer can call `remotecollect.Open` with independently trusted
   expectations, read every file and `Finish` through actual EOF, **and** separately
   require known producer exit 0. Preserve incomplete/unknown output privately.
   The separate [SSH Collect path](ssh-collect.md) binds/adapts the envelope into
   Retain and requires successful producer completion before recovery readiness.

## Edge Cases

- **Output is the caller's responsibility:** use a pre-existing private external
  parent, disjoint from workspace/source, metadata, stores and all input files.
  Shell redirection opens/truncates a target **before the helper starts**. The helper
  cannot prevent an unsafe selected writer from overwriting source or inputs.
- Capture stdout is **binary only**. Failure emits constant sanitized stderr
  (`collect helper failed; output is incomplete or unconfirmed.`), never appended
  JSON. Do not merge stderr into the stream. A binary prefix or even complete bytes
  without actual EOF and known zero exit is not success, ACK or native acceptance.
- Limits: 64 MiB per file, 1 GiB aggregate payload, 20,000 files. Source writers must
  remain quiescent; sampled consistency is not an atomic or hostile-same-user snapshot.
  Receipts do not establish historical inode continuity or prevent reconstruction.
- The executable has a fixed 15-minute watchdog (exit 124). Signal-context cancellation
  arms a fixed two-second hard-exit grace **before** closing owned stdin/stdout/stderr;
  signal fallback is exit 1 even when inherited blocking-pipe close cannot complete.
  No runtime budget flags exist. Forced exit is not rollback or proof a kernel syscall
  stopped. Libraries borrow I/O and provide cooperative context checks only; callers
  must unblock arbitrary I/O/writers, and cleanup joins workers rather than detaching.
- No source paths, namespaces, recovery records or leases are written by the producer;
  no adoption, Stage, permission repair, installation, deployment or server setup is
  performed. Native Mac privacy implementation is source-reviewed and updated, but
  native validation/recovery usability remains pending; this Linux helper changes no gate.

## Example usage

Illustrative only. Assume `/home/example/CollectPrivateInputs/intent.json` already
contains the complete reviewed owner intent, `/home/example/CollectPrivateOutput`
is an explicitly approved **pre-existing owned private `0700` external directory**, and
`/home/example/DeveloperTools/ygg-handoff-collect-helper` is the separately selected
existing developer binary. Verify physical paths, private ancestors, disjointness
and available storage independently. Nothing below installs/builds the executable
or creates/repairs directories or permissions.

```sh
/home/example/DeveloperTools/ygg-handoff-collect-helper capabilities
/home/example/DeveloperTools/ygg-handoff-collect-helper review \
  < /home/example/CollectPrivateInputs/intent.json
```

After full review, replace `REVIEWED_INTENT_DIGEST` below with that exact digest.
Select a **new** output name; do not reuse an existing or uncertain capture file.
The scoped subshell uses private creation permissions and noclobber, not permission
repair. These precautions still depend on a trusted stable external parent.

```sh
(
  umask 077
  set -C
  /home/example/DeveloperTools/ygg-handoff-collect-helper capture \
    --confirm-intent REVIEWED_INTENT_DIGEST \
    --acknowledge-workspace --quiescent \
    < /home/example/CollectPrivateInputs/intent.json \
    > /home/example/CollectPrivateOutput/capture-unique-new.stream
)
```

Observe this invocation's exit status independently; saved bytes do not preserve
process success. Do not replay failed output or infer success from its length.
This example saves a capture envelope, **not** a ready-to-use old `--stream-file`
fixture. Stage/Produce/helper/Decode/Retain integration fixtures demonstrate format
composition on the original suffix, not installed/native acceptance. Separate
owned fake-SSH client fixtures are scoped in the [client contract](../architecture/handoff-ssh-collect.md#evidence-and-remaining-validation).

## Related files

- [Protocol, authority and lifecycle](../architecture/handoff-remote-collect.md)
- [Intent schema/decoder](../../internal/handoff/remotecollect/intent.go) · [Expected/decoder](../../internal/handoff/remotecollect/wire.go)
- [Fixed helper library](../../internal/handoff/collecthelper/run.go) · [Standalone entry point](../../cmd/ygg-handoff-collect-helper/main.go)
- [Local-file recovery/review](handoff-collect.md) · [Remaining workflow and qualification](../plans/remote-handoff.md)

[Guides index](index.md) · [Documentation index](../index.md)
