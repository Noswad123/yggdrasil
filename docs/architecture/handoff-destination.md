# Read-only Linux destination admission

## Scope and compatibility

`internal/handoff/destination/` provides a read-only destination guard and separately
approved [create-only staging](handoff-staging.md). Admission itself creates no
workspace or payload; neither path opens raw devices or invokes programs. There
is no SSH transport. The [explicit receive helper](handoff-receive.md) now imports
this guard and advertises candidate Linux availability with native qualification
outstanding. Read-only inspection still does not establish backing eligibility.

Two deliberately narrow code candidates exist on Linux amd64/arm64: XFS with an
internal log/zero realtime allocation, and the separately defined [singleton Btrfs
profile](handoff-btrfs.md), both on direct PCIe NVMe namespace/partition topology.
Other filesystems/topologies refuse. This includes
ext4, noncandidate Btrfs layouts, overlay/network/FUSE/memory filesystems, device mapper, MD, loop, USB,
SATA/SAS/SCSI, fabrics, virtio and NVMe multipath heads. Unsupported does not mean
unsafe generally; it means this adapter cannot establish its required evidence.
No actual operator filesystem or live topology was inspected/qualified by this slice.
Neither candidate has positive native target qualification; Btrfs model/ABI tests
must not be described as a qualified operator destination.

The native bindings follow reviewed Linux v6.12 interfaces. Availability is not
all-kernel/device qualification, hardware attestation, exclusive ownership, reserved
space, guaranteed writes or a ready workspace. Trusted kernel/mount namespace,
ordinary local I/O, stable configuration/administration and cooperating quiescent
writers are scope conditions. Privileged mount manipulation and transient ABA
changes between samples are not excluded.

## Held-root review and authority

1. `InspectRoot(ctx, path)` opens an explicitly selected pre-existing physical
   directory component-by-component without following symlinks. Paths use bounded
   canonical absolute/portable components, including the Git-metadata exclusions.
2. Ancestors must belong to root or the effective user, without group/other writes
   or special bits. The final root must be effective-user-owned, exactly `0700`.
   Shared sticky temporary ancestors are intentionally unsupported.
3. `Fstat` and `Statx(AT_EMPTY_PATH)` on each held directory must agree. Required
   returned masks and ordinary `STATX_MNT_ID` support are checked. The local `RootRef`
   binds path/device/inode/mount; the inspection retains the actual descriptor
   through review rather than relying on a permanent device/inode token.
4. Trusted local `Approval` must confirm exact RootRef, complete canonical Export
   digest, fixed `PolicyDigest()` and quiescence. The complete manifest binds the
   operation/workspace/incarnation/source-policy identities; destination policy is
   separate. No received-stream decoder grants approval or chooses a root.
5. `OpenApproved` consumes the inspection on every attempt. It validates intent,
   rechecks held metadata and the full named ancestor chain, checks namespace/retention,
   samples backing/resources, then repeats root/namespace checks before returning.
   Failure returns no admission and closes its owned descriptor.

The deterministic proposed child is `workspace-<workspace UUID>`. Any existing object
at that name refuses without adoption/replay. Existing root entries are counted
nonrecursively under a bounded read;128 or more entries refuse another operation.
This bounds namespace admission, not retained historical bytes. No entry is deleted,
changed, reserved or recursively inspected by admission.

Successful `Admission` retains the same descriptor and returns only local snapshot
metadata; it exports no writable FD. Snapshot paths/counters are not transport
receipts or continuing authority. `Stage` consumes the held object with a separate
current write grant and fresh revalidation, not a reopened path or read-only consent.
Unused inspections/admissions must
be closed; these objects are single-use/nonconcurrent. Normal metadata reads may
update access times. The caller must establish real consent/configuration freshness;
equality checks cannot establish its provenance or monitor later revocation.

## Filesystem and kernel topology evidence

All filesystem/geometry/capacity observations use the held root, not its pathname.
XFS modern `FSGEOMETRY` has a native LP64,256-byte ABI, request `0x8100587e`, version5;
size/offset assertions and synthetic tests cover amd64/arm64 representations. Require
an internal log range, zero realtime blocks/extents, nonempty filesystem identity,
consistent block units and no reported sickness. Zero reported sickness is not an
exhaustive health certificate. Zero realtime allocation capacity does **not** prove
that no realtime device was opened or that no flush could ever reach one.

Bounded own-process mountinfo must match the held ordinary mount ID and device,
XFS type, writable mount/super options and filesystem-root `/`. Subtree-root mounts
refuse; whole-filesystem bind aliases are not proven absent. The selected mount ID
still binds the exact held object. A source-device pathname is never authority.

Native readers hold trusted procfs/sysfs anchors and verify their filesystem type.
Only the selected device's sysfs topology is queried; mountinfo necessarily reads
the bounded own-process mount table, not just one line. Kernel symlinks are allowed
only under confined `openat2(RESOLVE_BENEATH|RESOLVE_NO_MAGICLINKS)` resolution;
attribute reads additionally forbid symlinks. Canonical resolved locations come
from this process's own held FD links. No other process or raw device is inspected.

Positive NVMe evidence binds numeric root device, actual partition metadata/parent,
block subsystem, namespace ID, exact namespace/controller/PCI relationships,
controller `pcie`/`live`/address, PCI class `0x010802` and bound `nvme` PCI driver.
Names constrain the supported shape but never substitute for those relationships.
Empty namespace slaves is necessary negative evidence, not sufficient proof itself.
Two topology passes and geometry comparisons must agree; final filesystem identity,
units and flags must remain stable. Available global capacity may legitimately change
and is checked from the final sample.

Each topology pass permits at most64 metadata queries, attributes at most128 bytes,
resolved paths at most4096 bytes and mountinfo at most1MiB with16KiB lines. Directory
enumeration is bounded. No all-disk scan, external command, fallback proof or public
test override exists. Context is checked between native operations, not claimed to
interrupt arbitrary kernel/filesystem syscalls universally.

### Ext4 gap and separate Btrfs evidence

Reviewed [ext4 v6.12 reporting](https://github.com/torvalds/linux/blob/v6.12/fs/ext4/super.c)
does not reliably expose external journal selection in mountinfo, including selection
from the on-disk superblock. Its absence cannot establish complete primary-write
backing. The Btrfs candidate uses separate filesystem identity/member/topology and
resource policy rather than merely adding its magic value; its assumptions and
limits are authoritative in the separate contract.

[XFS geometry/layout](https://github.com/torvalds/linux/blob/v6.12/fs/xfs/libxfs/xfs_fs.h),
[geometry population](https://github.com/torvalds/linux/blob/v6.12/fs/xfs/libxfs/xfs_sb.c)
and [ioctl dispatch](https://github.com/torvalds/linux/blob/v6.12/fs/xfs/xfs_ioctl.c)
provide the current narrow layout evidence. NVMe relationship checks follow the
reviewed [controller attributes](https://github.com/torvalds/linux/blob/v6.12/drivers/nvme/host/sysfs.c)
and [PCI driver](https://github.com/torvalds/linux/blob/v6.12/drivers/nvme/host/pci.c).
These prove kernel-reported topology under stated assumptions, not physical media
authenticity: PCIe storage can be emulated and firmware can hide indirection.

## Resource policy

Existing manifest bounds remain unchanged. Destination planning counts distinct
implied directories using a bounded component trie, with at most20,000 directories.
The128-entry retention rule applies to the external namespace root, **not** to
top-level source files. Let `N` be files, `D` implied directories and `K=16` reserved
staging/control objects. Allocation units must be powers of two in512..65536 bytes.

```text
payload = sum(each file size rounded up to the validated allocation unit)
objects = N + D + K
requiredBytes = 2*payload + 64KiB*objects + 64MiB
requiredInodes = objects + max(1024, ceil(objects/10))
```

Arithmetic overflow, invalid allocation units, readonly state, inconsistent block/
inode counters, unknown inode counts and insufficient `Bavail`/`Ffree` refuse.
The public capacity check retains meaningful-inode requirements. Only privately
validated Btrfs samples can describe dynamic/not-reported inodes and enforce their
additional metadata/System budgets; no public accounting label bypasses checks.
The plan is bound to the observed allocation unit. Coefficients are conservative
application policy, not a proven allocation upper bound, user/project quota proof
or reservation. Later staging can still fail and must retain honest partial outcomes.

## Verification and next boundary

Owned synthetic root fixtures exercise native descriptor/mount-ID guards without
probing live disk topology. Fake kernel observations exercise positive/negative
NVMe shapes, geometry, two-pass drift, mount joins, budgets, resources, namespace
retention and cancellation; successful synthetic admission creates nothing. Linux
focused/race/vet passes; arm64 native code and Darwin unsupported path cross-compile
only. Actual proc/sys anchor acquisition, positive ioctl/topology and native close-
error behavior are not runtime-qualified by these fixtures.

Held-root staging/tree verification/publication is now implemented under its
[separate write contract](handoff-staging.md). Stable backing identity/configuration
is retained privately across admission and staging; changing capacity is sampled
separately. Native target qualification, helper/transport integration and any
additional operator-required filesystem adapter remain separate gates. Explicit
helper receive does not add SSH, source apply or a repeated completed Mac disk loop.

[Architecture index](index.md) · [Transfer/helper](handoff-transfer.md) ·
[Remote handoff plan](../plans/remote-handoff.md)
