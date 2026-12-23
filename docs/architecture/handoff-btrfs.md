# Candidate Btrfs destination profile

## Scope: code compatibility, not native qualification

Linux amd64/arm64 destination admission now has a second candidate adapter for
ordinary single-device Btrfs on the existing direct-PCIe-NVMe topology. It shares
[held-root approval](handoff-destination.md) and [create-only staging](handoff-staging.md),
without changing their inode/mount/permission checks or publication semantics.

**No native Btrfs ioctl, sysfs topology query, operator filesystem probe or real
receive ran during development.** Evidence is static Linux v6.12 source/ABI review,
synthetic metadata, owned-directory reader tests and owned filesystem staging with
private fake backing. Public coordinator qualification still admits nobody. This
is not blanket Btrfs support or an execution/rollout grant.

The destination policy has a new v2 identity and digest. Old confirmations/plans
must be freshly reviewed; historical receipt bytes and old policy hashes are not
rewritten, upgraded or treated as current consent. Helper/manifest receipt schemas
and the staging-policy identity are unchanged.

## Supported candidate configuration

Require all of the following, refusing missing/unknown/ambiguous evidence:

- Writable Btrfs superblock/mount and containing subvolume; raw subvolume root flags
  exactly zero. Ordinary FSID, metadata UUID equal to FSID, no temporary FSID.
- Exactly one main device and exact singleton **devinfo and devices** inventories,
  one present writable metadata member, no current replacement target or exclusive
  topology operation. Missing/present seed devices must not enlarge either inventory.
- Enabled feature allowlists: compat0; compat-RO3 or0xb; incompat bits only in
  `0x037b`. Unknown bits, mixed allocation, zoned, metadata-UUID identity mode, RAID
  features and other excluded layouts refuse, not a claim that they are generally
  invalid filesystems.
- Exactly one DATA/SINGLE, one METADATA/SINGLE-or-DUP, one SYSTEM/SINGLE-or-DUP and
  one global-reserve space row. No multiple profiles, mixed DATA|METADATA, RAID,
  unknown flags, omitted rows or potentially truncated64-row results.
- Root's containing tree is top-level ID5 or an ordinary subvolume ID>=256. Top-level
  tree may have a zero subvolume UUID with zero parent/dir IDs; ordinary subvolumes
  require a UUID. Snapshot/received ancestry fields are identity, not consent.
- Mountinfo's selected ordinary mount ID and exactly one canonical `subvolid` match
  the held FD's containing subvolume. Ordinary `/@home`-style mounts are supported;
  an unmounted nested subvolume whose tree differs from the mount-root tree refuses.
- Strict current mount-option parsing, writable flags and barriers. Unknown options,
  `nobarrier`, degraded/rescue/recovery modes and active autodefrag refuse.

There is **no historical recovery attestation**. Linux clears some one-shot options,
including `usebackuproot`; absence from current mountinfo cannot prove they were
never used. Trusted administrative history, kernel/namespace, ordinary I/O and
cooperating stable writers remain assumptions. The adapter observes current states,
not immutable media, complete health or privileged-mount isolation.

## Held-FD identity and singleton backing join

Do not apply the XFS device-number join to Btrfs. Directory getattr/statx device,
mountinfo superblock device and actual member block device are distinct domains.
The normal Fstat/Statx equality on the **same inode** and staging mount-crossing
checks remain unchanged; only backing discovery is filesystem-specific.

Through the same ordinary opened directory FD:

1. `FS_INFO` returns nonzero FSID, singleton count/max member ID and acknowledged
   metadata-UUID query. The selected FSID chooses its confined sysfs subtree.
2. `GET_SUBVOL_INFO` binds containing tree/UUID/raw writable flags to that FD;
   inode256 or administrator privileges are not required for this query.
3. `DEV_INFO(max_id)` must return that ID, a nonzero member UUID, owning FSID equal
   to the selected FSID and sensible configured size/usage. Its informational
   device pathname is never interpreted, selected, logged as authority or opened.
4. Exact singleton `devinfo/<id>` must report selected FSID, in-filesystem metadata,
   present, nonreplacement and `writeable=1`. The spelling is kernel `writeable`.
5. The sole filesystem-owned `devices` symlink resolves under trusted sysfs to an
   actual block object. Read its canonical numeric `dev`; `/sys/dev/block/M:m` must
   resolve to the same object. Reuse the existing full positive NVMe proof, including
   actual partition/controller/PCI/driver relationships, not device-name heuristics.

Linux v6.12 places seed information beneath the mounted main inventories: present
seeds have both links and devinfo, missing seeds remain in devinfo. `num_devices==1`
alone excludes neither. The UUID/member-ID-to-block association is a documented
**trusted-kernel singleton inference**, not a general explicit UUID-to-dev edge.
Multi-device, seed, degraded, replacing or ambiguous sets are unsupported.

Two full selected-metadata passes, with post-proof layouts and final statfs identity/
unit/flags checks, must agree on stable fingerprint fields. FS/subvolume/member
identity, configured member size, features, allocation profiles and canonical NVMe
relations are bound. Generations, transaction times, allocation totals/usage and
reservation counters are not frozen against ordinary activity. No atomic snapshot
or exclusion of transient ABA changes is claimed.

## Native interface and bounded acquisition

The native LP64 read-only interfaces use zeroed buffers and exact request fields:

| Query | Buffer bytes | Request |
| --- | ---: | --- |
| FS_INFO |1024|`0x8400941f`|
| DEV_INFO |4096|`0xd000941e`|
| GET_FEATURES |24|`0x80189439`|
| SPACE_INFO |1552 for64 rows|`0xc0109414` encodes the16-byte header|
| GET_SUBVOL_INFO |504|`0x81f8943c`|

Size/offset and independently decoded request-direction/type/number/size assertions
cover amd64/arm64. Raw root readonly bit is1, unlike the older get/set operation
flag2; this writable candidate accepts no raw root flags. Missing/denied/older
interfaces fail closed, with no compat, raw-device, privileged status or command fallback.

Each sample has five fixed ioctl buffers; two complete passes with post-layout
samples use20 ioctl calls and two <=1MiB mountinfo reads. A shared64-query sysfs
budget per complete pass includes Btrfs attributes, singleton listing, counters and
NVMe relationships. Attributes <=128 bytes; canonical resolved paths <=4096 bytes;
singleton listing reads at most two names plus an empty-EOF confirmation. No
all-device scan or looping through sparse member IDs. Kernel CPU is not bounded
by userspace buffers: SPACE_INFO can scan many block groups and tree queries can
block. Context checks do not make arbitrary ioctls universally interruptible.

## Reservation-aware resource observations

Btrfs reports no meaningful statfs inode availability (`Files=Ffree=0`). Public
`CheckCapacity` still refuses unknown inode counts. No exported label or made-up
inode count enables a bypass. Only a private validated Btrfs sample can use dynamic
accounting, and the local Snapshot describes it as `dynamic_not_reported`.

The existing full logical-byte safety envelope and read-only/counter/overflow checks
remain. Metadata and System have additional sampled logical-byte checks. Read total,
used, pinned, reserved, may-use, readonly and zone-unusable counters for each type.
Cross-interface allocated totals/used bytes must agree with the single SPACE_INFO
profile. Across passes, choose minimum total and maximum of **each** unavailable
counter, then checked subtraction. Subtract the maximum full global-reserve target
from Metadata only, intentionally conservative even if may-use already accounts it.

Require Metadata headroom >= `64KiB*(files+directories+16)+64MiB`, and System >=1MiB.
DUP is already logical accounting: no replication multiplier or halving is applied.
Overcommitted or inconsistent samples refuse as resources, not alleged corruption.

These are reservation-aware observations, **not actual reservations or a guaranteed
lower bound under arbitrary concurrent changes**. Per-file sysfs samples are not
atomic; matching totals/profiles and repeated conservative samples do not eliminate
transfers between counters, queued demand, fragmentation, COW amplification, quotas,
balance/reclaim or other subvolume activity. Later ENOSPC/EDQUOT/I/O failure remains
possible and must preserve partial/unknown evidence. Full envelope is rechecked at
both admission and staging prereadiness, in addition to allocated staging.

## Source evidence and remaining gate

Reviewed upstream Linux v6.12 [UAPI](https://github.com/torvalds/linux/blob/v6.12/include/uapi/linux/btrfs.h),
[ioctls](https://github.com/torvalds/linux/blob/v6.12/fs/btrfs/ioctl.c),
[sysfs membership/counters](https://github.com/torvalds/linux/blob/v6.12/fs/btrfs/sysfs.c),
[space accounting](https://github.com/torvalds/linux/blob/v6.12/fs/btrfs/space-info.c)
and [mount/statfs](https://github.com/torvalds/linux/blob/v6.12/fs/btrfs/super.c).
Sysfs evidence is implementation-reviewed, not attributed to an absent v6.12 ABI
document. Preserve the [syscall interface attribution](../../THIRD_PARTY_NOTICES.md).

Synthetic tests cover the layout/flags/profiles, independent ioctl fields, identity/
seed/temporary/replacement failures, mount/subvolume domains, resource arithmetic,
drift/cancellation and admission/staging. Actual owned-directory enumeration tests
cover Go's short-read/EOF semantics. Native Btrfs acquisition, ABI accessibility,
positive backing/profile/target and complete real receive remain unqualified.
Public coordinator execution still admits no qualification; no SSH/install/source
transfer or completed Mac capture loop is added or repeated.
The separate [native destination fixture checkpoint](../plans/destination-native-qualification.md)
now has a prepared explicit-root harness; bundle availability is not a native result.

[Architecture index](index.md) · [Destination admission](handoff-destination.md) ·
[Coordinator](handoff-coordinator.md)
