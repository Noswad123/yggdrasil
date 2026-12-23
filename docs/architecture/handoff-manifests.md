# Handoff manifest foundation

## Implemented boundary

`internal/handoff/` implements a pure, internal draft-v1 data contract: strict
export/collection decoding, inventory and identity validation, content comparison,
current local approval checks and affected-path conflict review. It opens no files,
spawns no commands, discovers no approvals, contacts no hosts and writes nothing.

The separate [local capture adapter](handoff-capture.md) reads selected files on
Linux/Darwin arm64; the validation package itself remains filesystem-free.
[Start](handoff-start-preview.md) supplies profiles, preview, separately confirmed
local creation and retained-payload evidence. A [framed stream/helper](handoff-transfer.md)
now verifies one received stream without filesystem effects. Separate
[held-root staging](handoff-staging.md) creates only an approved new workspace;
the [helper receive/retained sender](handoff-receive.md) boundary is separately
implemented. Separate internal SSH transport and a
[local-file Collect recovery/review candidate](handoff-collect.md) now exist;
the local Collect CLI is not a remote capture client. An independent
[read-only Linux producer/helper](handoff-remote-collect.md) now emits Collection plus
a new capture envelope around unchanged transfer framing. Pure `ReturnedExport`
owns the shared full-inventory mapping; `collect.ReturnExport` preserves its wrapper
behavior. Native local recovery/privacy validation remains pending despite its
updated, source-reviewed implementation.
Separate [Apply](handoff-apply.md) and [interactive composition](../guides/handoff-interactive.md)
are implemented; public Send/Apply execution remains blocked. There is **no accepted
installed complete workflow**; see the [finite completion gates](../plans/handoff-completion.md).
Existing worktree/store wire formats, behavior and receipts are unchanged. This
internal format is not a published compatibility promise or completed ARC-0060/0061.

## Models and wire validation

All wire fields are required, including `size: 0` and empty arrays. Null/nil lists
are not empty lists. Inventories and changes are strictly sorted by original UTF-8
path bytes; validators reject rather than sort/normalize caller-owned input.

| Model | Exact fields |
| --- | --- |
| File | `path`, `size`, `sha256`, `mode` (`regular` or `executable`) |
| Export | `contract`, `version`, `operation_id`, `workspace_id`, `incarnation`, `policy_digest`, `files` |
| Collection | `contract`, `version`, `operation_id`, `workspace_id`, `incarnation`, `capture_id`, `baseline_digest`, `files`, `changes` |
| Change | `path`, `action` (`add`, `modify` or `delete`) |

Contract is `ygg.handoff.v1`, version is integer `1`. IDs are distinct canonical
lowercase version-4 UUIDs within an envelope; hashes are lowercase 64-digit SHA-256
hex. A zero-byte File must use the known empty-content hash. Files describe only
byte metadata and executable intent, not chmod/ownership or physical file types.

`DecodeExport`/`DecodeCollection` first bound input and stream-count array entries
before typed decoding can allocate large slices. A global token budget and depth
limit also cover malformed/unknown structures. They reuse the existing strict JSON
decoder for duplicate/exact-case/unknown/null/Unicode checks, then compare complete
typed encoding with parsed input to reject omitted zero-valued fields. Canonical
encoded size is capped **before** completeness trees are built. Trailing documents,
fractional/exponent spellings for integers and integer overflow are rejected.

`Export.Validate` validates typed data. `Export.Digest` hashes its validated fixed-field
JSON encoding; reordering JSON object keys on input does not change this identity.
It binds exported inventory and operation/workspace/policy context, not just a Git
commit. `VerifyContent` compares only provided bytes with one File; it reads no path.

Decoding a Collection is structural validation only. It is not baseline verification,
source approval, proof of complete filesystem capture or permission to apply.

## Inventory and path rules

- Only declared regular/executable file metadata is accepted. Negative sizes,
  malformed hashes/modes, duplicates and unsorted inventories are refused.
- Paths are relative UTF-8 slash-separated components. Absolute/drive/UNC paths,
  backslashes, empty/dot/dot-dot components, control/format characters, trailing
  dots/spaces, reserved device names and unsafe portable punctuation are refused.
- Git metadata names are refused at every depth. A component trie checks NFC plus
  Unicode case-fold collisions, including differently spelled directory ancestors,
  without quadratic retained full-prefix strings. Original spellings stay unchanged.
- File/ancestor collisions and case-only/normalization/file-to-directory transitions
  across old/new inventories are unsupported in v1, not silently reordered writes.
  Decomposed names can be valid alone; equivalent colliding spellings are refused.
- These are lexical rules, not physical identity, link-count/symlink observation,
  filesystem encoding support or a hostile concurrent-writer sandbox. Such checks
   belong to the separately bounded local capture and [Apply](handoff-apply.md) adapters.

| Bound | Enforced value |
| --- | --- |
| Input and canonical manifest JSON | 8 MiB each |
| Files / explicit changes | 20,000 / 40,000 |
| Path / component / depth | 4,096 UTF-8 bytes / 255 bytes / 128 components |
| File / aggregate declared contents | 64 MiB / 1 GiB, using metadata rather than large buffers |
| Local approval paths | At most 40,000, with at most 8 MiB combined path bytes |

The streaming token cap is `32 + 12 * MaxFiles + 8 * MaxChanges`; malformed nesting
beyond 32 levels is refused. Array counts and canonical expansion are separately
bounded: a small input full of empty objects or escaping-heavy strings cannot skip
the entry/encoded limits and create unbounded completeness trees.

## Baseline, current approval and exact changes

`Collection.ValidateAgainst(base, approval)` verifies matching operation/workspace/
incarnation and `base.Digest()`. It derives the exact sorted delta from complete
declared old/new inventories, including mode-only changes, then compares every
explicit Change. Missing deletions, spurious operations, wrong actions or incomplete
inventories cannot silently count as an unchanged result. Expected old/new metadata
comes from the two bound inventories rather than duplicated wire fields.

`Approval` is **trusted local caller input**, not a wire field. The caller must
obtain fresh explicit approval and its digest from the local operator/policy boundary.
The validator requires a current approved flag, valid digest and a safe sorted
exact-path allowlist covering every old and new path, including deleted paths.
Directories/globs are not grants. New paths need explicit coverage; current policy
narrowing/revocation refuses even if nothing changed. A newly approved policy can
have a different digest while immutable baseline provenance remains unchanged.

The package cannot establish who approved a policy, whether its digest matches
external configuration, whether observations are fresh, or whether any payload
actually represents a complete source tree. A received manifest cannot supply
Approval through these closed decoders. Future integration must not manufacture
local authority from untrusted peer fields or treat a digest/UUID as authentication.

## Pure affected-path review

`Review` performs baseline/current-policy validation and requires exactly one sorted
Observation per declared affected path. It never assumes an omitted observation
means absence or inspects unrelated local files.

- `present` requires valid File metadata for that same path.
- `absent` and `unknown` require no File metadata.
- Malformed/missing/extra observations refuse; explicit unknown state remains uncertain.
- An old affected file must exactly match its exported metadata; a new addition
  requires positively observed absence. Any divergence returns a conflict error,
  not a merge or overwrite. Unchanged/unrelated paths are not proposed effects.

Inputs must remain stable during validation; functions do not mutate or retain them.
Success grants no write authority, reserves no target and cannot prevent later
filesystem changes. Actual apply must recheck local policy, physical target identity,
preconditions and cooperating-writer quiescence, with honest partial outcomes.

## Checks and remaining work

Focused synthetic tests cover two unrelated layouts, strict JSON, exact/+1 bounds,
Unicode/case collisions, canonical identity, complete deltas, approval revocation,
missing/unknown/conflicting observations, input immutability and byte comparison.
The tests never read/execute the synthetic application's source, create worktrees,
contact hosts or use private profiles. They are not a real Mac/SSH roundtrip.

Exact commands, results, review corrections and retained-resource accounting belong
to the canonical ticket/session evidence. Continue with the
[remote handoff plan](../plans/remote-handoff.md) and [local capture contract](handoff-capture.md);
native/installed repository integration and guarded transport/Apply acceptance remain
separate from pure-data validation.

[Architecture index](index.md) · [Documentation index](../index.md)
