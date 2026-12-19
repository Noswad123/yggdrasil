# Explicit local source capture

## Implemented scope and platforms

`internal/handoff/capture/` adds read-only local inventory/hash capture to the
[pure manifest foundation](handoff-manifests.md). It reads **only explicitly selected
files** under an inspected root. It never enumerates unselected directories, reads
ignore/configuration files, invokes Git/SSH, imports/executes the selected source,
stores payloads or writes source. Normal reads may update filesystem access times.

**Linux is the only publicly qualified capture backend.** It uses descriptor-relative
`openat`, `O_PATH` and trusted kernel `/proc/self/fd`. A Darwin candidate now uses
`golang.org/x/sys/unix`, but public InspectRoot/Capture still return unsupported
there: its private qualification constant is false. There is no runtime switch or
environment flag that enables public Mac capture. Other platforms remain unsupported.
Cross-compiling candidate tests is not native qualification.

The user-approved build minimum is now **Go 1.26**, with pinned `golang.org/x/sys
v0.51.0`; `x/text v0.28.0` is unchanged. Development used the existing newer compiler,
not a newly installed toolchain or an exact-Go-1.26 runtime qualification. Preserve
the [dependency notices](../../THIRD_PARTY_NOTICES.md) when distributing artifacts.

The intended Mac-owned Git workflow is still undelivered. This internal adapter
does not provide a CLI, profile loader, clean-Git-baseline proof, remote helper,
export/collection transport, payload snapshot, apply engine or installed workflow.

## Explicit selection and local authority

- `InspectRoot(path)` opens directory metadata only. It requires a canonical
  absolute physical spelling; symlink resolution is not an approval mechanism.
  Git-metadata components are forbidden in the absolute root as well as selected
  relative paths. This is lexical refusal, not a Git/bare-repository detector or
  source-eligibility discovery. Files beneath the root are not read by inspection.
- Its local `RootRef` contains that exact path and a device/inode identity. This is
  planning/stale-target metadata, **not** authentication, a durable incarnation token
  or permission to read any file. Obtain a fresh reference before reviewing capture.
- `Selection` contains the RootRef, sorted exact file paths and explicit sorted
  nonnil excluded prefixes. Empty lists are explicit; nil is not an implicit default.
  Prefixes use the same portable validation as files, so redundant ancestor/child
  exclusions are refused rather than interpreted inconsistently.
- `Approval` must come from current trusted **local** review. It requires an approved
  flag, exact RootRef/selection/exclusions match and valid policy digest. It has no
  received-manifest decoder and cannot be manufactured from peer metadata.
- Exclusions match whole path components using the manifest NFC/case-fold comparison.
  `private` excludes `PRIVATE/a` but not `private-other/a`. Git metadata names are
  already forbidden; no directory/glob/extension becomes an implicit source grant.

Pure selection/binding/exclusion checks run before the backend opens the source
root or any selected file. No policy discovery, automatic approvals or secret-content
classification occurs. The caller must establish provenance, actual source eligibility
and freshness, keep inputs stable, and coordinate policy revocation with cancellation;
an immutable caller-supplied struct cannot monitor external policy changes itself.

## Descriptor and permission boundary

Linux walks from `/` one component at a time using directory descriptors and
no-follow flags. It never passes an untrusted multi-component suffix to a source
open. System ancestors need not belong to the user, but the selected root and
selected descendant directories must be effective-user-owned, not group/other
writable and free of setuid/setgid/sticky bits. No permissions are changed.

Each leaf is first opened with `O_PATH|O_NOFOLLOW` and inspected without a data-open
handler. Accept only effective-user-owned regular files on the selected root's
device, link count exactly one, no group/other writes or special permission bits.
Symlinks, hardlinks, directories, FIFO/socket/device leaves, missing paths and
unsupported permissions refuse; absence never becomes a deletion.

Only after metadata and current location checks does the adapter reopen its still-held
leaf descriptor through trusted procfs for reading. Reopening a mutable source
pathname would allow a substituted device/symlink between type inspection and open;
that fallback is deliberately absent. The data descriptor is checked against the
pinned metadata before reading, and all owned descriptors close on success/refusal.

This is a conservative local-source policy, not private-store `0600`/`0700` rules.
Read-only source is supported. Any execute bit maps to manifest executable intent;
the adapter does not preserve arbitrary mode/ACL/xattr semantics. Cross-device
selected subtrees are unsupported. Ordinary local filesystems/trusted kernel mounts
and cooperating writers are scope conditions—not a privileged mount/FUSE sandbox.

### Darwin candidate: different mechanism, unchanged cooperative scope

Shared POSIX code owns selection-independent traversal, metadata comparison, bounds,
two full reads, sampled chain checks, failure cleanup and result validation. Linux
keeps its O_PATH/procfs leaf mechanism; it is not replaced with a mutable-name open.

The Darwin candidate opens directory components with directory/no-follow/close-on-exec
flags and requires readable/searchable selected directories. For the final leaf:

1. `Fstatat` with `AT_SYMLINK_NOFOLLOW` observes metadata through the anchored parent.
   Static symlinks, special files, hardlinks, wrong owners/modes/devices refuse before
   the leaf data-open.
2. `Openat` opens that single name relative to its still-held parent using read-only,
   no-follow, nonblocking and close-on-exec flags. There is no absolute-path reopen.
3. Before reading any content, `Fstat` of the opened handle must match the prechecked
   device/inode, type, link count, UID, **GID**, permissions, size, mtime and ctime.
   A mismatch returns no usable result. Reads thereafter use the held data descriptor.

This is **not Linux O_PATH-equivalent handler exclusion**. A noncooperating concurrent
special-file substitution may invoke an open handler before post-open refusal;
`O_NONBLOCK` neither eliminates side effects nor guarantees interruptibility. No
event-only flag is treated as O_PATH. The candidate is scoped to the existing
owned, quiescent, ordinary-filesystem contract, not hostile mutable directories.
Native review must acknowledge this difference, not generalize the Linux guarantee.

## Two-pass capture and result

`Capture(ctx, selection, approval)` performs two complete streaming reads of every
selected file with one reusable 64 KiB buffer. Before/after reads and across passes,
it compares identity, regular type, link count, owner/group, permissions, size,
mtime, ctime and content digest. Atime is deliberately not a stability field.

Fresh walks also compare sampled absolute-root and selected-directory chains, so
retaining an old root descriptor alone cannot hide a replacement at its pathname.
Directory signatures compare device/inode/type/permissions/owner, not directory
mtime/ctime: unrelated unselected activity must not silently become source discovery.
Pass-end sweeps recheck earlier leaves after later files, including the final sweep.

Bounds reuse the manifest path/count/byte caps. Declared file and per-pass aggregate
sizes are checked before reading; actual bytes are counted across both passes.
Each read stops at expected size plus one detection byte. Growth, truncation,
rewrites, permission/link/identity changes, hash mismatch, cancellation or I/O failure
return an error and **zero usable Result**, never a successful partial inventory.
Context is checked during traversal/reads/revalidation; it cannot make arbitrary
filesystem syscalls universally interruptible or guarantee a hard wall-clock deadline.

Success returns only the local RootRef, policy digest and sorted manifest File
metadata/hashes. No source bytes, readers, descriptors, callbacks, payload files or
write grant escape. Two passes compare full streamed digests, not retained byte
arrays. The caller must verify actual later payload bytes again; live paths may change
after return. No concurrent-writer exclusion or atomic multi-file snapshot is promised.
Cooperating writers must be quiescent; transient replace-and-restore between samples
and privileged identity/mount manipulation are outside the guarantee.

## Validation and limits

Owned synthetic filesystem fixtures cover unrelated TS/Python layouts, exact local
approval/exclusions, selected-only reads, unsafe paths/file types/permissions,
root/ancestor/directory/leaf replacement, full second reads, final-sweep drift,
streaming/aggregate limits, cancellation and descriptor cleanup. Sparse oversized
fixtures refuse from metadata without allocating a file-sized buffer. The only
callback/reduced-limit seams are unexported deterministic test parameters; public
Capture always uses fixed limits and no callback.

Foreign-UID mutation tests require privileges and may be skipped; disclose those
skips rather than claiming ownership qualification. Tests do not install a service,
touch real private profiles, capture actual repositories or execute the fixture source.
Exact checks/results/cleanup belong to canonical ticket/session evidence. The
[native Mac qualification checkpoint](../plans/handoff-native-qualification.md)
defines the remaining operator-only gate. Candidate fixtures require a test-only
opt-in; the opt-in never enables public capture.

Before an actual Mac-to-SSH workflow: natively qualify the macOS candidate, select and
review real source policy, integrate clean-baseline/lifecycle checks, bind retained
payload bytes, and deliver transport/recovery/apply with final human acceptance.
This adapter's passing Linux fixtures do not satisfy those gates.

[Architecture index](index.md) · [Remote handoff plan](../plans/remote-handoff.md)
